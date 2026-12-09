package grpc

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/changelog"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

func fullRatingView() *model.RatingView {
	crit, group, score := uuid.New(), uuid.New(), float32(2.5)

	return &model.RatingView{
		Rating: model.Rating{
			ID: 9, ScorecardID: 4, InteractionType: model.InteractionTypeCall, InteractionID: uuid.New(),
			InteractionCreatedAt: time.UnixMilli(1_700_000_000_000),
			RatedUserID:          7, Comment: "ok", ScoreResult: model.ScoreResult{ScoreRequired: 75, ScoreOptional: 12.5, SelectYesCount: 2, CriticalCount: 1},
			Answers: []model.Answer{
				{CriterionID: crit, Score: &score, Comment: "c", UpdatedAt: time.UnixMilli(1_700_000_100_000), UpdatedBy: 3},
				{CriterionID: uuid.New(), NA: true},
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
	assert.Equal(t, auditv1.InteractionType_INTERACTION_TYPE_CALL, got.GetInteraction().GetType())
	assert.Equal(t, v.InteractionID.String(), got.GetInteraction().GetId())
	assert.Equal(t, int64(1_700_000_000_000), got.GetInteractionCreatedAt())
	assert.Equal(t, float32(75), got.GetScoreRequired().GetValue())
	assert.Equal(t, float32(12.5), got.GetScoreOptional().GetValue())
	assert.Equal(t, int64(2), got.GetSelectYesCount())
	assert.Equal(t, int64(1), got.GetCriticalCount())
	assert.Equal(t, "Quality", got.GetScorecard().GetName())
	assert.Equal(t, "Agent", got.GetRatedUser().GetName())

	require.Len(t, got.GetAnswers(), 2)
	assert.Equal(t, float32(2.5), got.GetAnswers()[0].GetScore().GetValue())
	assert.Equal(t, "Bob", got.GetAnswers()[0].GetUpdatedBy().GetName())
	assert.Equal(t, int64(1_700_000_100_000), got.GetAnswers()[0].GetUpdatedAt())
	// N/A has no score and, never edited, no stamp.
	assert.Nil(t, got.GetAnswers()[1].GetScore())
	assert.True(t, got.GetAnswers()[1].GetNa())
	assert.Zero(t, got.GetAnswers()[1].GetUpdatedAt())
	assert.Nil(t, got.GetAnswers()[1].GetUpdatedBy())

	require.Len(t, got.GetItems(), 1)
	require.Len(t, got.GetItems()[0].GetGroup().GetCriteria(), 1)
	assert.Equal(t, "Greeting", got.GetItems()[0].GetGroup().GetCriteria()[0].GetText())

	// A rating of a chat, read without the optional parts.
	chat := &model.RatingView{Rating: model.Rating{InteractionType: model.InteractionTypeChat, InteractionID: uuid.New()}}
	out := ratingToProto(chat)
	assert.Equal(t, auditv1.InteractionType_INTERACTION_TYPE_CHAT, out.GetInteraction().GetType())
	assert.Equal(t, chat.InteractionID.String(), out.GetInteraction().GetId())
	assert.Empty(t, out.GetItems())
	assert.Zero(t, out.GetInteractionCreatedAt())
	// Wrappers keep a 0 score in JSON.
	assert.NotNil(t, out.GetScoreRequired())
}

func TestAnswersFromProto(t *testing.T) {
	id := uuid.New()

	got, err := answersFromProto([]*auditv1.Answer{
		{CriterionId: id.String(), Score: wrapperspb.Float(0), Comment: "c"},
		{CriterionId: uuid.NewString(), Na: true},
	})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.NotNil(t, got[0].Score, "an explicit 0 is an answer, not 'not answered'")
	assert.Zero(t, *got[0].Score)
	assert.Nil(t, got[1].Score)
	assert.True(t, got[1].NA)

	for _, bad := range []string{"", "x", uuid.Nil.String()} {
		_, err = answersFromProto([]*auditv1.Answer{{CriterionId: bad}})
		require.Error(t, err, bad)
		assert.Equal(t, "audit.rating.id_invalid", errors.ID(err))
	}
}

func TestRatingSearchFromProto(t *testing.T) {
	call := uuid.New()

	got, err := ratingSearchFromProto(&auditv1.SearchRatingsRequest{
		Page: 1, Size: 10, Q: "x", Ids: []int64{1}, InteractionIds: []string{call.String()}, ScorecardIds: []int64{4},
		Types: []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CALL}, RatedUserIds: []int64{7},
		CreatedAtFrom: 1_700_000_000_000, Fields: []string{"id,answers", "items", "interactionCreatedAt"},
	})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{call}, got.InteractionIDs)
	assert.Equal(t, []model.InteractionType{model.InteractionTypeCall}, got.Types)
	assert.Equal(t, []int64{4}, got.ScorecardIDs)
	assert.Equal(t, time.UnixMilli(1_700_000_000_000), got.CreatedAtFrom)
	assert.True(t, got.CreatedAtTo.IsZero())
	assert.Equal(t, []string{"id", "answers", "items", "interaction_created_at"}, got.Fields)

	_, err = ratingSearchFromProto(&auditv1.SearchRatingsRequest{Fields: []string{"nope"}})
	assert.Equal(t, "audit.rating.field_unknown", errors.ID(err))

	_, err = ratingSearchFromProto(&auditv1.SearchRatingsRequest{InteractionIds: []string{uuid.Nil.String()}})
	assert.Equal(t, "audit.rating.id_invalid", errors.ID(err))
}

// Answers and items cap the page at model.MaxItemsPageSize.
func TestRatingSearchItemsPageSize(t *testing.T) {
	for _, f := range []string{"answers", "items", "id items"} {
		_, err := ratingSearchFromProto(&auditv1.SearchRatingsRequest{Size: 51, Fields: []string{f}})
		require.Error(t, err, f)
		assert.Equal(t, "audit.rating.items_page_size", errors.ID(err), f)

		_, err = ratingSearchFromProto(&auditv1.SearchRatingsRequest{Size: 50, Fields: []string{f}})
		require.NoError(t, err, f)
	}

	_, err := ratingSearchFromProto(&auditv1.SearchRatingsRequest{Size: 1000})
	require.NoError(t, err, "without answers and items the general cap applies")
}

func TestRatingUpdateMask(t *testing.T) {
	fields := (&auditv1.Rating{}).ProtoReflect().Descriptor().Fields()
	parse := func(paths ...string) ([]string, error) {
		return maskFromProto(paths, fields, ratingUpdateMask, model.MaskRatingAll, "rating")
	}

	got, err := parse("*")
	require.NoError(t, err)
	assert.Equal(t, model.MaskRatingAll, got)

	got, err = parse("comment", "comment")
	require.NoError(t, err)
	assert.Equal(t, []string{model.MaskRatingComment}, got)

	_, err = parse()
	assert.Equal(t, "audit.rating.mask_required", errors.ID(err))

	for _, bad := range []string{"interaction", "score_required", "answers.score", "nope"} {
		_, err = parse(bad)
		assert.Equal(t, "audit.rating.mask_unknown", errors.ID(err), bad)
	}
}

// The proto rules refuse a malformed interaction or filter before the handler runs (the server runs protovalidate).
func TestRatingRequestRules(t *testing.T) {
	v, err := protovalidate.New()
	require.NoError(t, err)

	sc := &auditv1.Lookup{Id: 1}
	create := func(r *auditv1.Rating) error { return v.Validate(&auditv1.CreateRatingRequest{Rating: r}) }

	key := func(t auditv1.InteractionType, id string) *auditv1.InteractionKey {
		return &auditv1.InteractionKey{Type: t, Id: id}
	}
	call := key(auditv1.InteractionType_INTERACTION_TYPE_CALL, uuid.NewString())

	require.NoError(t, create(&auditv1.Rating{Scorecard: sc, Interaction: call}))
	require.NoError(t, create(&auditv1.Rating{Scorecard: sc, Interaction: key(auditv1.InteractionType_INTERACTION_TYPE_CHAT, uuid.NewString())}))
	require.Error(t, create(&auditv1.Rating{Interaction: call}), "no scorecard")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc}), "no interaction")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: key(auditv1.InteractionType_INTERACTION_TYPE_CALL, "")}), "no id")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: key(auditv1.InteractionType_INTERACTION_TYPE_CHAT, "x")}), "not a uuid")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: key(0, uuid.NewString())}), "no type")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: key(9, uuid.NewString())}), "unknown type")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: call, Answers: []*auditv1.Answer{{CriterionId: "x"}}}))
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: call, Answers: []*auditv1.Answer{
		{CriterionId: uuid.NewString(), Na: true, Score: wrapperspb.Float(1)},
	}}), "N/A with a score")
	require.Error(t, create(&auditv1.Rating{Scorecard: sc, Interaction: call, Answers: []*auditv1.Answer{
		{CriterionId: uuid.NewString(), Score: wrapperspb.Float(15.5)},
	}}), "score above 15")
	require.NoError(t, create(&auditv1.Rating{Scorecard: sc, Interaction: call, Answers: []*auditv1.Answer{
		{CriterionId: uuid.NewString(), Score: wrapperspb.Float(-15)},
	}}))
	require.Error(t, v.Validate(&auditv1.CreateRatingRequest{}), "no rating")
	require.Error(t, v.Validate(&auditv1.UpdateRatingRequest{Id: 1, Rating: &auditv1.Rating{}}), "no update_mask")
	require.Error(t, v.Validate(&auditv1.SearchRatingsRequest{Types: []auditv1.InteractionType{9}}))
	require.Error(t, v.Validate(&auditv1.SearchRatingsRequest{Size: 1001}))
	require.NoError(t, v.Validate(&auditv1.SearchRatingsRequest{Ids: make([]int64, 100)}))
	require.Error(t, v.Validate(&auditv1.SearchRatingsRequest{Ids: make([]int64, 101)}))
	require.Error(t, v.Validate(&auditv1.SearchRatingsRequest{InteractionIds: []string{""}}))
	require.Error(t, v.Validate(&auditv1.SearchRatingsRequest{InteractionIds: []string{"x"}}))
	require.NoError(t, v.Validate(&auditv1.SearchRatingsRequest{InteractionIds: []string{uuid.NewString()}}))
	require.Error(t, v.Validate(&auditv1.SearchRatingsRequest{CreatedAtFrom: -1}))
	require.Error(t, v.Validate(&auditv1.ReadRatingRequest{}))
}

func TestRatingServerCreate(t *testing.T) {
	m := mocks.NewMockRatingStore(gomock.NewController(t))
	srv := NewRatingServer(service.NewRatingService(m), changelog.Nop{})
	ctx := auth.ContextWithSession(context.Background(), &auth.Session{DomainID: 1, UserID: 2})
	call, crit := uuid.New(), uuid.New()
	key := &auditv1.InteractionKey{Type: auditv1.InteractionType_INTERACTION_TYPE_CALL, Id: call.String()}

	m.EXPECT().CallOwner(gomock.Any(), int64(1), call).Return(model.InteractionOwner{UserID: 7}, nil)
	m.EXPECT().Create(gomock.Any(), int64(1), gomock.Any()).
		DoAndReturn(func(_ context.Context, _ int64, in *model.Rating) (*model.RatingView, error) {
			require.Len(t, in.Answers, 1)
			assert.Equal(t, crit, in.Answers[0].CriterionID)
			assert.Equal(t, model.InteractionTypeCall, in.InteractionType)
			assert.Equal(t, call, in.InteractionID)
			assert.Equal(t, int64(7), in.RatedUserID)

			return &model.RatingView{Rating: *in}, nil
		})

	_, err := srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
		Scorecard: &auditv1.Lookup{Id: 4}, Interaction: key,
		Answers: []*auditv1.Answer{{CriterionId: crit.String(), Score: wrapperspb.Float(1)}},
	}})
	require.NoError(t, err)

	// A scorecard id outside the int column is not found, never truncated.
	_, err = srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
		Scorecard: &auditv1.Lookup{Id: 1 << 40}, Interaction: key,
	}})
	assert.Equal(t, "audit.scorecard.not_found", errors.ID(err))

	// The proto rules accept the nil uuid; email is not rated.
	_, err = srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
		Scorecard: &auditv1.Lookup{Id: 4}, Interaction: &auditv1.InteractionKey{Type: auditv1.InteractionType_INTERACTION_TYPE_CHAT, Id: uuid.Nil.String()},
	}})
	assert.Equal(t, "audit.rating.id_invalid", errors.ID(err))
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))

	_, err = srv.CreateRating(ctx, &auditv1.CreateRatingRequest{Rating: &auditv1.Rating{
		Scorecard: &auditv1.Lookup{Id: 4}, Interaction: &auditv1.InteractionKey{Type: auditv1.InteractionType_INTERACTION_TYPE_EMAIL, Id: uuid.NewString()},
	}})
	assert.Equal(t, "audit.rating.interaction_type", errors.ID(err))
}

type recordedLog struct{ events []changelog.Event }

func (r *recordedLog) Record(_ context.Context, e changelog.Event) {
	r.events = append(r.events, e)
}

// The rating changes of a call are logged under the call; a rating of a chat is not logged.
func TestRatingServerChangeLog(t *testing.T) {
	m := mocks.NewMockRatingStore(gomock.NewController(t))
	rec := &recordedLog{}
	srv := NewRatingServer(service.NewRatingService(m), rec)
	ctx := auth.ContextWithSession(context.Background(), &auth.Session{DomainID: 1, UserID: 2})
	call := uuid.New()

	m.EXPECT().Delete(gomock.Any(), int64(1), int64(5), gomock.Any()).
		Return(&model.RatingView{Rating: model.Rating{
			ID: 5, InteractionType: model.InteractionTypeCall, InteractionID: call, ScoreResult: model.ScoreResult{ScoreRequired: 80},
		}}, nil)

	resp, err := srv.DeleteRating(ctx, &auditv1.DeleteRatingRequest{Id: 5})
	require.NoError(t, err)
	assert.Equal(t, &auditv1.DeleteRatingResponse{}, resp, "AIP: an empty delete response")

	require.Len(t, rec.events, 1)
	assert.Equal(t, changelog.Delete, rec.events[0].Action)
	assert.Equal(t, call, rec.events[0].CallID)
	assert.Equal(t, int64(1), rec.events[0].DomainID)
	assert.Equal(t, int64(2), rec.events[0].UserID)

	var logged map[string]any
	require.NoError(t, json.Unmarshal(mustJSON(t, rec.events[0].Record), &logged))
	// The logged record is the rating in the JSON of the API: proto names, int64 as a string, enums by name.
	assert.Equal(t, "5", logged["id"])
	assert.Equal(t, map[string]any{"type": "INTERACTION_TYPE_CALL", "id": call.String()}, logged["interaction"])
	assert.InDelta(t, 80, logged["score_required"], 1e-9)

	m.EXPECT().Delete(gomock.Any(), int64(1), int64(6), gomock.Any()).
		Return(&model.RatingView{Rating: model.Rating{ID: 6, InteractionType: model.InteractionTypeChat, InteractionID: uuid.New()}}, nil)

	_, err = srv.DeleteRating(ctx, &auditv1.DeleteRatingRequest{Id: 6})
	require.NoError(t, err)
	assert.Len(t, rec.events, 1, "a chat rating is not logged")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()

	b, err := json.Marshal(v)
	require.NoError(t, err)

	return b
}
