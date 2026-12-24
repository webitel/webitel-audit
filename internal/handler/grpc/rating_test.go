package grpc

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
	"github.com/webitel/webitel-audit/internal/store"
)

const callID = "0b6d3f5e-7c1a-4a39-9d52-8f1c6a2e4b70"

func fullRatingView() *model.RatingView {
	crit, group, option, score := uuid.New(), uuid.New(), uuid.New(), float32(2.5)
	required, optional := 75.0, 12.5

	return &model.RatingView{
		Rating: model.Rating{
			ID: 9, ScorecardID: 4, InteractionID: callID, RatedUserID: 7, Comment: "ok",
			ScoreResult: model.ScoreResult{
				ScoreRequired: &required, ScoreRequiredUnit: model.ScoreUnitPercent,
				ScoreOptional: &optional, ScoreOptionalUnit: model.ScoreUnitPoints, SelectYesCount: 2, CriticalCount: 1,
			},
			Answers: []model.Answer{
				{CriterionID: crit, Score: &score, Comment: "c", UpdatedAt: time.UnixMilli(1_700_000_100_000), UpdatedBy: 3},
				{CriterionID: uuid.New(), NA: true},
				{CriterionID: uuid.New(), OptionID: option},
				{CriterionID: uuid.New(), Yes: new(false)},
			},
			CreatedAt: time.UnixMilli(1_700_000_000_123), UpdatedAt: time.UnixMilli(1_700_000_100_456),
		},
		Scorecard: model.Lookup{ID: 4, Name: "Quality"}, Creator: &model.Lookup{ID: 2, Name: "Ann"},
		Updater: &model.Lookup{ID: 3, Name: "Bob"}, RatedUser: &model.Lookup{ID: 7, Name: "Agent"},
		AnswerUpdaters: map[int64]*model.Lookup{3: {ID: 3, Name: "Bob"}},
		Snapshot: &model.Scorecard{Items: []model.Item{{Group: &model.Group{ID: group, Name: "Opening", Criteria: []model.Criterion{
			{ID: crit, Type: model.CriterionTypeScore, Text: "Greeting", Min: 0, Max: 5, Weight: 1},
		}}}}},
	}
}

func TestRatingToProto(t *testing.T) {
	v := fullRatingView()
	got := ratingToProto(v)

	assert.Equal(t, int64(9), got.GetId())
	assert.Equal(t, callID, got.GetInteractionId())
	assert.Equal(t, float32(75), got.GetScoreRequired())
	assert.Equal(t, auditv1.ScoreUnit_SCORE_UNIT_PERCENT, got.GetScoreRequiredUnit())
	assert.Equal(t, float32(12.5), got.GetScoreOptional())
	assert.Equal(t, auditv1.ScoreUnit_SCORE_UNIT_POINTS, got.GetScoreOptionalUnit())
	assert.Equal(t, int64(2), got.GetSelectYesCount())
	assert.Equal(t, int64(1), got.GetCriticalCount())
	assert.Equal(t, "Quality", got.GetScorecard().GetName())
	assert.Equal(t, "Agent", got.GetRatedUser().GetName())

	require.Len(t, got.GetAnswers(), 4)
	assert.Equal(t, &auditv1.Answer_Score{Score: 2.5}, got.GetAnswers()[0].GetValue())
	assert.Equal(t, "Bob", got.GetAnswers()[0].GetUpdatedBy().GetName())
	assert.Equal(t, int64(1_700_000_100_000), got.GetAnswers()[0].GetUpdatedAt())
	// N/A, never edited, has no stamp.
	assert.Equal(t, &auditv1.Answer_Na{Na: true}, got.GetAnswers()[1].GetValue())
	assert.Zero(t, got.GetAnswers()[1].GetUpdatedAt())
	assert.Nil(t, got.GetAnswers()[1].GetUpdatedBy())
	assert.Equal(t, &auditv1.Answer_OptionId{OptionId: v.Answers[2].OptionID.String()}, got.GetAnswers()[2].GetValue())
	assert.Equal(t, &auditv1.Answer_Yes{Yes: false}, got.GetAnswers()[3].GetValue())

	require.Len(t, got.GetItems(), 1)
	require.Len(t, got.GetItems()[0].GetGroup().GetCriteria(), 1)
	assert.Equal(t, "Greeting", got.GetItems()[0].GetGroup().GetCriteria()[0].GetText())

	// A new rating names no agent, and a kind with no counted criterion has no score and no unit.
	out := ratingToProto(&model.RatingView{Rating: model.Rating{InteractionID: callID}})
	assert.Nil(t, out.GetRatedUser())
	assert.Nil(t, out.ScoreRequired)
	assert.Nil(t, out.ScoreOptional)
	assert.Equal(t, auditv1.ScoreUnit_SCORE_UNIT_UNSPECIFIED, out.GetScoreRequiredUnit())
	assert.Equal(t, auditv1.ScoreUnit_SCORE_UNIT_UNSPECIFIED, out.GetScoreOptionalUnit())
	assert.Empty(t, out.GetItems())
}

func TestAnswersFromProto(t *testing.T) {
	crit, option := uuid.NewString(), uuid.New()

	tests := []struct {
		name   string
		in     *auditv1.Answer
		want   model.Answer
		wantID string
	}{
		{
			name: "zero_score_is_an_answer", in: &auditv1.Answer{CriterionId: crit, Value: &auditv1.Answer_Score{}, Comment: "c"},
			want: model.Answer{Score: new(float32(0)), Comment: "c"},
		},
		{
			name: "option", in: &auditv1.Answer{CriterionId: crit, Value: &auditv1.Answer_OptionId{OptionId: option.String()}},
			want: model.Answer{OptionID: option},
		},
		{name: "yes", in: &auditv1.Answer{CriterionId: crit, Value: &auditv1.Answer_Yes{}}, want: model.Answer{Yes: new(false)}},
		{name: "na", in: &auditv1.Answer{CriterionId: crit, Value: &auditv1.Answer_Na{Na: true}}, want: model.Answer{NA: true}},
		{name: "nothing", in: &auditv1.Answer{CriterionId: crit}, want: model.Answer{}},
		{name: "nil_criterion", in: &auditv1.Answer{CriterionId: uuid.Nil.String()}, wantID: "audit.rating.id_invalid"},
		{
			name: "nil_option", in: &auditv1.Answer{CriterionId: crit, Value: &auditv1.Answer_OptionId{OptionId: uuid.Nil.String()}},
			wantID: "audit.rating.id_invalid",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := answersFromProto([]*auditv1.Answer{tt.in})
			if tt.wantID != "" {
				assert.Equal(t, tt.wantID, errors.ID(err))

				return
			}

			require.NoError(t, err)
			require.Len(t, got, 1)

			tt.want.CriterionID = uuid.MustParse(crit)
			assert.Equal(t, tt.want, got[0])
		})
	}
}

func TestRatingSearchFromProto(t *testing.T) {
	from, to := int64(1_700_000_000_000), int64(1_700_000_100_000)

	got, err := ratingSearchFromProto(&auditv1.ListRatingsRequest{
		Page: 1, Size: 10, Q: "x", Ids: []int64{1}, InteractionIds: []string{callID}, ScorecardIds: []int64{4},
		RatedUserIds: []int64{7}, CreatedAt: &auditv1.Range{From: &from},
		Fields: []string{"id,answers", "items", "interactionId", "score_required_unit"},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{callID}, got.InteractionIDs)
	assert.Equal(t, []int64{4}, got.ScorecardIDs)
	assert.Equal(t, time.UnixMilli(from), got.CreatedAtFrom)
	assert.True(t, got.CreatedAtTo.IsZero(), "an unset bound is open")
	assert.Equal(t, []string{"id", "answers", "items", "interaction_id", "score_required_unit"}, got.Fields)

	zero := int64(0)
	got, err = ratingSearchFromProto(&auditv1.ListRatingsRequest{CreatedAt: &auditv1.Range{From: &zero, To: &to}})
	require.NoError(t, err)
	assert.Equal(t, time.UnixMilli(0), got.CreatedAtFrom, "an explicit 0 is a bound")
	assert.Equal(t, time.UnixMilli(to), got.CreatedAtTo)

	_, err = ratingSearchFromProto(&auditv1.ListRatingsRequest{Fields: []string{"nope"}})
	assert.Equal(t, "audit.rating.field_unknown", errors.ID(err))
}

// Answers and items cap the page at model.MaxItemsPageSize.
func TestRatingSearchItemsPageSize(t *testing.T) {
	for _, f := range []string{"answers", "items", "id items"} {
		_, err := ratingSearchFromProto(&auditv1.ListRatingsRequest{Size: 51, Fields: []string{f}})
		require.Error(t, err, f)
		assert.Equal(t, "audit.rating.items_page_size", errors.ID(err), f)

		_, err = ratingSearchFromProto(&auditv1.ListRatingsRequest{Size: 50, Fields: []string{f}})
		require.NoError(t, err, f)
	}

	_, err := ratingSearchFromProto(&auditv1.ListRatingsRequest{Size: 1000})
	require.NoError(t, err, "without answers and items the general cap applies")
}

func TestRatingUpdateMask(t *testing.T) {
	fields := (&auditv1.Rating{}).ProtoReflect().Descriptor().Fields()

	tests := []struct {
		name   string
		paths  []string
		want   []string
		wantID string
	}{
		{name: "all", paths: []string{"*"}, want: model.MaskRatingAll},
		{name: "repeated", paths: []string{"comment", "comment"}, want: []string{model.MaskRatingComment}},
		{name: "root_of_path", paths: []string{"answers.[0].score", "answers.[1].comment"}, want: []string{model.MaskRatingAnswers}},
		{name: "output_only_ignored", paths: []string{"score_required", "createdAt", "comment"}, want: []string{model.MaskRatingComment}},
		{name: "empty", wantID: "audit.rating.mask_required"},
		{name: "only_output_only", paths: []string{"id", "score_required"}, wantID: "audit.rating.mask_required"},
		{name: "all_then_unknown", paths: []string{"*", "nope"}, wantID: "audit.rating.mask_unknown"},
		{name: "unknown_then_all", paths: []string{"nope", "*"}, wantID: "audit.rating.mask_unknown"},
		{name: "unknown", paths: []string{"comment", "nope"}, wantID: "audit.rating.mask_unknown"},
		{name: "unknown_root", paths: []string{"interaction.id"}, wantID: "audit.rating.mask_unknown"},
		{
			name: "immutable", paths: []string{"interactionId", "scorecard.id", "comment"},
			want: []string{model.MaskRatingInteraction, model.MaskRatingScorecard, model.MaskRatingComment},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := maskFromProto(tt.paths, fields, ratingUpdateMask, model.MaskRatingAll, "rating")
			if tt.wantID != "" {
				assert.Equal(t, tt.wantID, errors.ID(err))
				assert.Equal(t, codes.InvalidArgument, errors.Code(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func ruleIDs(err error) []string {
	var verr *protovalidate.ValidationError
	if !stderrors.As(err, &verr) {
		return nil
	}

	var out []string
	for _, v := range verr.Violations {
		out = append(out, v.Proto.GetRuleId())
	}

	return out
}

// Only the rules of our own proto CEL; the standard field rules are protovalidate's.
func TestRatingRequestRules(t *testing.T) {
	v, err := protovalidate.New()
	require.NoError(t, err)

	sc := &auditv1.Lookup{Id: 1}
	from, to := int64(10), int64(20)
	negative := int64(-1)

	tests := []struct {
		name    string
		req     proto.Message
		wantErr string
	}{
		{name: "create", req: &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{Scorecard: sc, InteractionId: callID}}},
		{
			name: "create_without_scorecard", req: &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{InteractionId: callID}},
			wantErr: "audit.rating.scorecard_required",
		},
		{
			name: "create_without_interaction", req: &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{Scorecard: sc}},
			wantErr: "audit.rating.interaction_required",
		},
		{name: "list_range", req: &auditv1.ListRatingsRequest{CreatedAt: &auditv1.Range{From: &from, To: &to}}},
		{name: "list_open_range", req: &auditv1.ListRatingsRequest{CreatedAt: &auditv1.Range{To: &to}}},
		{
			name: "list_negative_bound", req: &auditv1.ListRatingsRequest{CreatedAt: &auditv1.Range{From: &negative}},
			wantErr: "audit.rating.created_at_negative",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.Validate(tt.req)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			assert.Contains(t, ruleIDs(err), tt.wantErr)
		})
	}
}

// raterSession may read every scorecard.
func raterSession() *auth.Session {
	return &auth.Session{DomainID: 1, UserID: 2, Scopes: map[string]auth.Scope{"cc_audit_form": {}}}
}

func TestRatingServerCreate(t *testing.T) {
	m := mocks.NewMockRatingStore(gomock.NewController(t))
	srv := NewRatingServer(RatingServerParams{Service: service.NewRatingService(m)})
	ctx := auth.ContextWithSession(t.Context(), raterSession())
	crit := uuid.New()

	m.EXPECT().Create(gomock.Any(), int64(1), gomock.Any(), nil).
		DoAndReturn(func(_ context.Context, _ int64, in *model.Rating, _ *store.RBAC) (*model.RatingView, error) {
			require.Len(t, in.Answers, 1)
			assert.Equal(t, crit, in.Answers[0].CriterionID)
			assert.Equal(t, callID, in.InteractionID)
			assert.Zero(t, in.RatedUserID)

			return &model.RatingView{Rating: *in}, nil
		})

	_, err := srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
		Scorecard: &auditv1.Lookup{Id: 4}, InteractionId: callID,
		Answers: []*auditv1.Answer{{CriterionId: crit.String(), Value: &auditv1.Answer_Score{Score: 1}}},
	}})
	require.NoError(t, err)

	// A scorecard id outside the int column is not found, never truncated.
	_, err = srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
		Scorecard: &auditv1.Lookup{Id: 1 << 40}, InteractionId: callID,
	}})
	assert.Equal(t, "audit.scorecard.not_found", errors.ID(err))
}

// scorecard and interaction_id are immutable: the stored value is ignored, another one is refused.
func TestRatingServerUpdateImmutable(t *testing.T) {
	tests := []struct {
		name      string
		rating    *auditv1.Rating
		mask      []string
		toStore   bool
		wantID    string
		wantSaved string
	}{
		{
			name: "same_values", rating: &auditv1.Rating{Scorecard: &auditv1.Lookup{Id: 4}, InteractionId: callID, Comment: "new"},
			mask: []string{"scorecard", "interaction_id", "comment"}, toStore: true, wantSaved: "new",
		},
		{
			name: "other_scorecard", rating: &auditv1.Rating{Scorecard: &auditv1.Lookup{Id: 5}, Comment: "new"},
			mask: []string{"scorecard", "comment"}, toStore: true, wantID: "audit.rating.mask_immutable",
		},
		{
			name: "scorecard_id_beyond_int32", rating: &auditv1.Rating{Scorecard: &auditv1.Lookup{Id: 1<<32 + 4}, Comment: "new"},
			mask: []string{"scorecard", "comment"}, toStore: true, wantID: "audit.rating.mask_immutable",
		},
		{
			name: "other_interaction", rating: &auditv1.Rating{InteractionId: "other", Comment: "new"},
			mask: []string{"interactionId", "comment"}, toStore: true, wantID: "audit.rating.mask_immutable",
		},
		{
			name: "only_immutable", rating: &auditv1.Rating{Scorecard: &auditv1.Lookup{Id: 4}, InteractionId: callID},
			mask: []string{"scorecard", "interaction_id"}, wantID: "audit.rating.mask_required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mocks.NewMockRatingStore(gomock.NewController(t))
			srv := NewRatingServer(RatingServerParams{Service: service.NewRatingService(m)})
			ctx := auth.ContextWithSession(t.Context(), raterSession())
			stored := &model.Rating{ID: 5, ScorecardID: 4, InteractionID: callID, Comment: "old"}

			if tt.toStore {
				m.EXPECT().Update(gomock.Any(), int64(1), int64(5), gomock.Any(), gomock.Any()).
					DoAndReturn(func(_ context.Context, _, _ int64, _ *store.AuthorFilter, mutate func(*model.Rating) error) (*model.RatingView, error) {
						if err := mutate(stored); err != nil {
							return nil, err
						}

						return &model.RatingView{Rating: *stored}, nil
					})
			}

			_, err := srv.UpdateRating(ctx, &auditv1.UpdateRatingRequest{Id: 5, Rating: tt.rating, XJsonMask: tt.mask})
			if tt.wantID != "" {
				assert.Equal(t, tt.wantID, errors.ID(err))
				assert.Equal(t, codes.InvalidArgument, errors.Code(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantSaved, stored.Comment)
		})
	}
}

type published struct {
	key  string
	body []byte
}

type recordingPublisher struct{ sent []published }

func (p *recordingPublisher) Publish(_ context.Context, _, key string, body []byte, _ amqp.Table) error {
	p.sent = append(p.sent, published{key: key, body: body})

	return nil
}

// Create, update and delete are logged under the rating object with the rating id as the record id.
func TestRatingServerChangeLog(t *testing.T) {
	required := 80.0
	view := &model.RatingView{Rating: model.Rating{
		ID: 5, InteractionID: callID, ScoreResult: model.ScoreResult{ScoreRequired: &required},
	}}

	tests := []struct {
		name       string
		call       func(ctx context.Context, srv *RatingServer, m *mocks.MockRatingStore) error
		wantAction string
		wantState  bool
	}{
		{
			name: "create", wantAction: "create", wantState: true,
			call: func(ctx context.Context, srv *RatingServer, m *mocks.MockRatingStore) error {
				m.EXPECT().Create(gomock.Any(), int64(1), gomock.Any(), gomock.Any()).Return(view, nil)

				_, err := srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
					Scorecard: &auditv1.Lookup{Id: 4}, InteractionId: callID,
				}})

				return err
			},
		},
		{
			name: "update", wantAction: "update", wantState: true,
			call: func(ctx context.Context, srv *RatingServer, m *mocks.MockRatingStore) error {
				m.EXPECT().Update(gomock.Any(), int64(1), int64(5), gomock.Any(), gomock.Any()).Return(view, nil)

				_, err := srv.UpdateRating(ctx, &auditv1.UpdateRatingRequest{
					Id: 5, Rating: &auditv1.Rating{Comment: "x"}, XJsonMask: []string{"comment"},
				})

				return err
			},
		},
		{
			name: "delete", wantAction: "delete",
			call: func(ctx context.Context, srv *RatingServer, m *mocks.MockRatingStore) error {
				m.EXPECT().Delete(gomock.Any(), int64(1), int64(5), gomock.Any()).Return(view, nil)

				resp, err := srv.DeleteRating(ctx, &auditv1.DeleteRatingRequest{Id: 5})
				assert.Equal(t, &auditv1.DeleteRatingResponse{}, resp, "an empty delete response")

				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mocks.NewMockRatingStore(gomock.NewController(t))
			pub := &recordingPublisher{}
			client, err := logger.New(pub)
			require.NoError(t, err)

			srv := NewRatingServer(RatingServerParams{Service: service.NewRatingService(m), Log: client})
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-forwarded-for", "10.0.0.1, 10.0.0.2"))
			ctx = auth.ContextWithSession(ctx, raterSession())

			require.NoError(t, tt.call(ctx, srv, m))
			require.Len(t, pub.sent, 1)
			assert.Equal(t, "logger.1.rating", pub.sent[0].key)

			var msg logger.Message
			require.NoError(t, json.Unmarshal(pub.sent[0].body, &msg))
			assert.Equal(t, tt.wantAction, msg.Action)
			assert.Equal(t, 2, msg.UserID)
			assert.Equal(t, "10.0.0.1", msg.UserIP)
			require.Len(t, msg.Records, 1)
			assert.Equal(t, "5", msg.Records[0].ID)

			if !tt.wantState {
				assert.Nil(t, msg.Records[0].NewState)

				return
			}

			// The logged state is the rating in the JSON of the API: proto names, int64 as a string.
			state, ok := msg.Records[0].NewState.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, "5", state["id"])
			assert.Equal(t, callID, state["interaction_id"])
			assert.InDelta(t, 80, state["score_required"], 1e-9)
		})
	}
}
