package grpc

import (
	"math"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

// fullView sets every field the API carries, each to a non-zero value: a group with a Score criterion between a
// loose Option and a loose Yes criterion.
func fullView() *model.ScorecardView {
	threshold := int16(2)

	return &model.ScorecardView{
		Scorecard: model.Scorecard{
			ID: 4, Name: "Quality", Description: "desc", Enabled: true, Editable: true,
			Types:   []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeEmail},
			TeamIDs: []int64{7},
			Items: []model.Item{
				{Criterion: &model.Criterion{
					ID: uuid.New(), Type: model.CriterionTypeChoice, Text: "Tone", Required: true, Weight: 3,
					Options: []model.Option{
						{ID: uuid.New(), Name: "Good", Score: 1.5, CommentRequired: false},
						{ID: uuid.New(), Name: "Bad", Score: -1, CommentRequired: true},
					},
				}},
				{Group: &model.Group{ID: uuid.New(), Name: "Opening", Criteria: []model.Criterion{{
					ID: uuid.New(), Type: model.CriterionTypeScore, Text: "Greeting",
					Description: "say hi", Required: true, AllowNA: true, Min: -2, Max: 5,
					Weight: 2.5, CommentRequired: true, CommentThreshold: &threshold,
				}}}},
				{Criterion: &model.Criterion{
					ID: uuid.New(), Type: model.CriterionTypeYes, Text: "Polite", Weight: 1,
					Critical: true, CommentRequired: true,
				}},
			},
			CreatedAt: time.UnixMilli(1_700_000_000_123),
			UpdatedAt: time.UnixMilli(1_700_000_100_456),
		},
		Creator: &model.Lookup{ID: 2, Name: "Ann"},
		Updater: &model.Lookup{ID: 3, Name: "Bob"},
		Teams:   []model.Lookup{{ID: 7, Name: "Support"}},
	}
}

func TestScorecardRoundTrip(t *testing.T) {
	view := fullView()

	pb := scorecardToProto(view)

	assert.Equal(t, int64(4), pb.GetId())
	assert.Equal(t, int64(1_700_000_000_123), pb.GetCreatedAt())
	assert.Equal(t, int64(1_700_000_100_456), pb.GetUpdatedAt())
	assert.Equal(t, "Ann", pb.GetCreatedBy().GetName())
	assert.Equal(t, int64(3), pb.GetUpdatedBy().GetId())
	assert.True(t, pb.GetEditable())
	assert.Equal(t, []*auditv1.Lookup{{Id: 7, Name: "Support"}}, pb.GetTeams())
	assert.Equal(t, []auditv1.InteractionType{
		auditv1.InteractionType_INTERACTION_TYPE_CALL, auditv1.InteractionType_INTERACTION_TYPE_EMAIL,
	}, pb.GetTypes())

	// Items keep the display order: loose criterion, group, loose criterion.
	require.Len(t, pb.GetItems(), 3)
	choice := pb.GetItems()[0].GetCriterion().GetChoice()
	assert.True(t, choice.GetRequired())
	assert.InDelta(t, 3, choice.GetWeight(), 0)
	options := choice.GetOptions()
	require.Len(t, options, 2)
	assert.True(t, options[1].GetCommentRequired())

	group := pb.GetItems()[1].GetGroup()
	require.NotNil(t, group)
	assert.Equal(t, "Opening", group.GetName())
	score := group.GetCriteria()[0].GetScore()
	assert.Equal(t, &auditv1.ScoreRange{First: -2, Last: 5}, score.GetScale())
	assert.Equal(t, int32(2), score.GetCommentThreshold())
	assert.True(t, score.GetRequired())
	assert.InDelta(t, 2.5, score.GetWeight(), 0)

	yes := pb.GetItems()[2].GetCriterion().GetYes()
	assert.True(t, yes.GetCritical())
	assert.True(t, yes.GetCommentRequired())

	// The request side maps everything back to the same model.
	back, err := scorecardFromProto(pb)
	require.NoError(t, err)

	want := view.Scorecard
	want.ID, want.Editable, want.CreatedAt, want.UpdatedAt = 0, false, time.Time{}, time.Time{}

	back.Normalize()
	assert.Equal(t, want, *back)
}

func TestJSONNames(t *testing.T) {
	b, err := protojson.Marshal(scorecardToProto(fullView()))
	require.NoError(t, err)

	for _, name := range []string{
		`"INTERACTION_TYPE_CALL"`, `"INTERACTION_TYPE_EMAIL"`, `"types"`, `"items"`, `"group"`,
		`"criterion"`, `"score"`, `"scale"`, `"choice"`, `"yes"`, `"commentRequired"`,
	} {
		assert.Contains(t, string(b), name)
	}
}

// The kind oneof decides the database type and which flat fields the model carries.
func TestCriterionKindMapping(t *testing.T) {
	score, err := criterionFromProto(&auditv1.Criterion{Kind: &auditv1.Criterion_Score{Score: &auditv1.Score{
		Scale: &auditv1.ScoreRange{First: -3, Last: 7}, Required: true, Weight: 2.5,
	}}})
	require.NoError(t, err)
	assert.Equal(t, model.CriterionTypeScore, score.Type)
	assert.Equal(t, int16(-3), score.Min)
	assert.Equal(t, int16(7), score.Max)
	assert.True(t, score.Required)
	assert.InDelta(t, 2.5, score.Weight, 0)
	assert.False(t, score.CommentRequired, "no threshold: the comment is optional")
	assert.Nil(t, score.CommentThreshold)

	zero, err := criterionFromProto(&auditv1.Criterion{Kind: &auditv1.Criterion_Score{Score: &auditv1.Score{
		Scale: &auditv1.ScoreRange{First: 0, Last: 5}, CommentThreshold: new(int32(0)),
	}}})
	require.NoError(t, err)
	assert.True(t, zero.CommentRequired, "a threshold requires the comment")
	assert.Equal(t, new(int16(0)), zero.CommentThreshold, "0 is a real threshold")

	choice, err := criterionFromProto(&auditv1.Criterion{Kind: &auditv1.Criterion_Choice{Choice: &auditv1.Choice{
		Options: []*auditv1.Option{{Name: "A", Score: 2, CommentRequired: true}}, Required: true, Weight: 4,
	}}})
	require.NoError(t, err)
	assert.Equal(t, model.CriterionTypeChoice, choice.Type)
	assert.Equal(t, []model.Option{{Name: "A", Score: 2, CommentRequired: true}}, choice.Options)
	assert.True(t, choice.Required)
	assert.InDelta(t, 4, choice.Weight, 0)

	yes, err := criterionFromProto(&auditv1.Criterion{Kind: &auditv1.Criterion_Yes{Yes: &auditv1.Yes{Critical: true}}})
	require.NoError(t, err)
	assert.Equal(t, model.CriterionTypeYes, yes.Type)
	assert.True(t, yes.Critical)
	assert.False(t, yes.CommentRequired, "passed as sent: Validate refuses a critical criterion without comment")
	assert.False(t, yes.Required)
	assert.InDelta(t, 1, yes.Weight, 0, "a Yes criterion has no weight in the API")

	_, err = criterionFromProto(&auditv1.Criterion{Text: "no kind"})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))

	_, err = scorecardFromProto(&auditv1.Scorecard{Items: []*auditv1.Item{{}}})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err), "an item without a kind")
}

// Empty ids are new rows: they stay uuid.Nil until Normalize issues the uuids; a sent uuid is kept.
func TestScorecardFromProtoEmptyIDs(t *testing.T) {
	existing := uuid.New()
	yes := &auditv1.Criterion_Yes{Yes: &auditv1.Yes{}}

	got, err := scorecardFromProto(&auditv1.Scorecard{Items: []*auditv1.Item{
		{Kind: &auditv1.Item_Group{Group: &auditv1.Group{Name: "New", Criteria: []*auditv1.Criterion{{Kind: yes}}}}},
		{Kind: &auditv1.Item_Criterion{Criterion: &auditv1.Criterion{Id: existing.String(), Kind: &auditv1.Criterion_Choice{
			Choice: &auditv1.Choice{Options: []*auditv1.Option{{Name: "o"}}},
		}}}},
	}})
	require.NoError(t, err)

	g, c := got.Items[0].Group, got.Items[1].Criterion
	assert.Equal(t, uuid.Nil, g.ID)
	assert.Equal(t, uuid.Nil, g.Criteria[0].ID)
	assert.Equal(t, existing, c.ID)
	assert.Equal(t, uuid.Nil, c.Options[0].ID)

	got.Normalize()
	assert.NotEqual(t, uuid.Nil, g.ID)
	assert.NotEqual(t, uuid.Nil, g.Criteria[0].ID)
	assert.Equal(t, existing, c.ID)
	assert.NotEqual(t, uuid.Nil, c.Options[0].ID)
}

// uuid.Parse also reads 32 hex digits, braces and urn: forms; only the canonical text is an id. Temporary keys
// such as "g1" are refused, and so is the zero uuid (it would read as a new row).
func TestParseID(t *testing.T) {
	id := uuid.New()

	got, err := parseID("f", id.String())
	require.NoError(t, err)
	assert.Equal(t, id, got)

	got, err = parseID("f", "")
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, got)

	for _, bad := range []string{
		strings.ReplaceAll(id.String(), "-", ""), "{" + id.String() + "}", "urn:uuid:" + id.String(), "g1",
		uuid.Nil.String(),
	} {
		_, err := parseID("f", bad)
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), bad)
	}
}

func TestToInt16Clamps(t *testing.T) {
	assert.Equal(t, int16(math.MaxInt16), toInt16(70_000))
	assert.Equal(t, int16(math.MinInt16), toInt16(-70_000))
	assert.Equal(t, int16(-15), toInt16(-15))
}

func TestScorecardID(t *testing.T) {
	got, err := scorecardID(math.MaxInt32)
	require.NoError(t, err)
	assert.Equal(t, int32(math.MaxInt32), got)

	for _, id := range []int64{0, -1, math.MaxInt32 + 1, 1 << 40} {
		_, err := scorecardID(id)
		assert.Equal(t, codes.NotFound, errors.Code(err), id)
	}
}

// An id above the int column must not be truncated into another scorecard's id: it never reaches the store.
func TestIDOutOfInt32RangeNeverReachesStore(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	srv := NewScorecardServer(service.NewScorecardService(mocks.NewMockScorecardStore(gomock.NewController(t))))
	ctx := auth.ContextWithSession(t.Context(), &auth.Session{DomainID: 1, UserID: 2})
	id := int64(1)<<32 + 4 // int32(id) would be 4

	_, err := srv.ReadScorecard(ctx, &auditv1.ReadScorecardRequest{Id: id})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	_, err = srv.UpdateScorecard(ctx, &auditv1.UpdateScorecardRequest{
		Id: id, Scorecard: &auditv1.Scorecard{}, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"name"}},
	})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	_, err = srv.DeleteScorecard(ctx, &auditv1.DeleteScorecardRequest{Id: id})
	assert.Equal(t, codes.NotFound, errors.Code(err))
}

func TestDeleteScorecardReturnsEmptyResponse(t *testing.T) {
	m := mocks.NewMockScorecardStore(gomock.NewController(t))
	srv := NewScorecardServer(service.NewScorecardService(m))
	ctx := auth.ContextWithSession(t.Context(), &auth.Session{DomainID: 1, UserID: 2})

	m.EXPECT().Delete(ctx, int64(1), int32(4), gomock.Any()).Return(nil)

	got, err := srv.DeleteScorecard(ctx, &auditv1.DeleteScorecardRequest{Id: 4})
	require.NoError(t, err)
	assert.True(t, proto.Equal(&auditv1.DeleteScorecardResponse{}, got))
}

func TestSearchFromProto(t *testing.T) {
	no := false
	got, err := searchFromProto(&auditv1.SearchScorecardsRequest{
		Page: 2, Size: 30, Q: "q", Sort: "-name", Fields: []string{"id", "items"}, Ids: []int64{1, 1 << 40},
		TeamIds: []int64{5}, Enabled: &no, Editable: &no, UserId: 9,
		Types: []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CHAT},
	})
	require.NoError(t, err)

	assert.Equal(t, &model.ScorecardSearch{
		Page: 2, Size: 30, Q: "q", Sort: "-name", Fields: []string{"id", "items"}, IDs: []int64{1, 1 << 40},
		TeamIDs: []int64{5}, Enabled: &no, Editable: &no,
		UserID: 9, // the user of the request, not the caller
		Types:  []model.InteractionType{model.InteractionTypeChat},
	}, got, "an explicit false filters")

	// No fields: the store default, the light list without items.
	empty, err := searchFromProto(&auditv1.SearchScorecardsRequest{})
	require.NoError(t, err)
	assert.Nil(t, empty.Fields)
	assert.Nil(t, empty.Enabled, "unset does not filter")
	assert.Nil(t, empty.Editable)
	assert.Zero(t, empty.UserID)
}

func TestSearchItemsPageSize(t *testing.T) {
	for _, tt := range []struct {
		name   string
		fields []string
		size   int32
		ok     bool
	}{
		{"items above the cap", []string{"items"}, 51, false},
		{"items among other fields", []string{"id,items"}, 51, false},
		{"items by space", []string{"name items"}, 1000, false},
		{"items at the cap", []string{"items"}, 50, true},
		{"items with the default size", []string{"items"}, 0, true},
		{"no items", []string{"id,name,teams"}, 1000, true},
		{"empty fields leave items out", nil, 1000, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := searchFromProto(&auditv1.SearchScorecardsRequest{Fields: tt.fields, Size: tt.size})
			if tt.ok {
				assert.NoError(t, err)

				return
			}

			assert.Equal(t, codes.InvalidArgument, errors.Code(err))
			assert.Equal(t, "audit.scorecard.items_page_size", errors.ID(err))
		})
	}
}

func TestSearchFieldsTakeProtoAndJSONNames(t *testing.T) {
	got, err := searchFromProto(&auditv1.SearchScorecardsRequest{Fields: []string{
		"id,name,items", "createdAt,created_by", "updatedBy,updated_at", "types",
	}})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"id", "name", "items", "created_at", "created_by", "updated_by", "updated_at", "types",
	}, got.Fields)

	// Old names and other cases are not Scorecard fields.
	for _, name := range []string{"groups", "criteria", "archive", "archived", "interaction_type", "CreatedAt", "nope"} {
		_, err := searchFromProto(&auditv1.SearchScorecardsRequest{Fields: []string{"id," + name}})
		require.Error(t, err, name)
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), name)
	}
}

func TestUpdateMask(t *testing.T) {
	tests := []struct {
		name    string
		paths   []string
		want    []string
		wantErr bool
	}{
		{
			name:  "every_field_once",
			paths: []string{"name", "description", "enabled", "types", "teams", "items", "name"},
			want: []string{
				model.ScorecardMaskName, model.ScorecardMaskDescription, model.ScorecardMaskEnabled, model.ScorecardMaskTypes, model.ScorecardMaskTeams, model.ScorecardMaskItems,
			},
		},
		{name: "all", paths: []string{"*"}, want: model.ScorecardMaskAll},
		{name: "root_of_path", paths: []string{"items.[0].criterion.text", "name"}, want: []string{model.ScorecardMaskItems, model.ScorecardMaskName}},
		{name: "output_only_ignored", paths: []string{"id", "editable", "createdAt", "name", "updated_by"}, want: []string{model.ScorecardMaskName}},
		{name: "nil", wantErr: true},
		{name: "blank", paths: []string{""}, wantErr: true},
		{name: "unknown", paths: []string{"secret"}, wantErr: true},
		{name: "old_names", paths: []string{"archive", "archived", "criteria"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := updateMaskFromProto(tt.paths)
			if tt.wantErr {
				assert.Equal(t, codes.InvalidArgument, errors.Code(err))

				return
			}

			require.NoError(t, err)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

// The service does not check the mask: the handler must refuse an unknown or empty one before the store.
func TestUpdateScorecardBadMaskNeverReachesStore(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	srv := NewScorecardServer(service.NewScorecardService(mocks.NewMockScorecardStore(gomock.NewController(t))))
	ctx := auth.ContextWithSession(t.Context(), &auth.Session{DomainID: 1, UserID: 2})

	for _, mask := range []*fieldmaskpb.FieldMask{
		nil, {}, {Paths: []string{"nope"}}, {Paths: []string{"id"}}, {Paths: []string{"*", "nope"}}, {Paths: []string{"nope", "*"}},
	} {
		_, err := srv.UpdateScorecard(ctx, &auditv1.UpdateScorecardRequest{Id: 1, Scorecard: &auditv1.Scorecard{}, UpdateMask: mask})
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), mask)
	}
}

// The frontend list call: fields=id&fields=editable&fields=id&...&sort=&page=1&size=10
// (id twice, no teams or items).
func TestSearchScorecardsFrontendFields(t *testing.T) {
	m := mocks.NewMockScorecardStore(gomock.NewController(t))
	srv := NewScorecardServer(service.NewScorecardService(m))
	ctx := auth.ContextWithSession(t.Context(), &auth.Session{DomainID: 1, UserID: 2})

	fields := []string{
		"id", "editable", "id", "name", "description", "created_at", "created_by", "updated_at", "updated_by", "enabled",
	}

	m.EXPECT().Search(ctx, int64(1), &model.ScorecardSearch{Page: 1, Size: 10, Fields: fields}, gomock.Any()).
		Return([]*model.ScorecardView{{Scorecard: model.Scorecard{ID: 4, Name: "Quality", Editable: true}}}, false, nil)

	got, err := srv.SearchScorecards(ctx, &auditv1.SearchScorecardsRequest{Page: 1, Size: 10, Sort: "", Fields: fields})
	require.NoError(t, err)
	require.Len(t, got.GetItems(), 1)
	assert.Equal(t, "Quality", got.GetItems()[0].GetName())
	assert.Empty(t, got.GetItems()[0].GetItems())
}

func validCreate() *auditv1.CreateScorecardRequest {
	return &auditv1.CreateScorecardRequest{Scorecard: &auditv1.Scorecard{
		Name:  "Quality",
		Types: []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CALL},
		Items: []*auditv1.Item{
			{Kind: &auditv1.Item_Criterion{Criterion: &auditv1.Criterion{
				Text: "Greeting", Kind: &auditv1.Criterion_Score{Score: &auditv1.Score{
					Scale: &auditv1.ScoreRange{First: 0, Last: 5}, Required: true, Weight: 1,
				}},
			}}},
			{Kind: &auditv1.Item_Group{Group: &auditv1.Group{Name: "Tone", Criteria: []*auditv1.Criterion{{
				Text: "Polite", Kind: &auditv1.Criterion_Choice{Choice: &auditv1.Choice{
					Options: []*auditv1.Option{{Name: "Yes", Score: 1}, {Name: "No", Score: -1}}, Weight: 1,
				}},
			}}}}},
			{Kind: &auditv1.Item_Criterion{Criterion: &auditv1.Criterion{
				Text: "Closing", Kind: &auditv1.Criterion_Yes{Yes: &auditv1.Yes{}},
			}}},
		},
	}}
}

// The static limits of the model live in the proto rules too (the server runs protovalidate before the handler).
func TestProtoValidation(t *testing.T) {
	v, err := protovalidate.New()
	require.NoError(t, err)

	require.NoError(t, v.Validate(validCreate()))

	score := func(r *auditv1.CreateScorecardRequest) *auditv1.Criterion {
		return r.GetScorecard().GetItems()[0].GetCriterion()
	}
	choice := func(r *auditv1.CreateScorecardRequest) *auditv1.Choice {
		return r.GetScorecard().GetItems()[1].GetGroup().GetCriteria()[0].GetChoice()
	}
	yes := func(r *auditv1.CreateScorecardRequest) *auditv1.Yes {
		return r.GetScorecard().GetItems()[2].GetCriterion().GetYes()
	}

	for _, tt := range []struct {
		name   string
		modify func(r *auditv1.CreateScorecardRequest)
		valid  bool
	}{
		{"no scorecard", func(r *auditv1.CreateScorecardRequest) { r.Scorecard = nil }, false},
		// Empty is left to the model (an update mask may leave name out); a short one is refused here.
		{"empty name", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Name = "" }, true},
		{"short name", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Name = "ab" }, false},
		{"long description", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Description = strings.Repeat("d", 517) }, false},
		{"unknown type", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Types = append(r.Scorecard.Types, 65537) }, false},
		{"unspecified type", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Types = append(r.Scorecard.Types, 0) }, false},
		{"duplicate type", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Types = append(r.Scorecard.Types, 1) }, false},
		{"score weight 0.99", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Weight = 0.99 }, false},
		{"score weight 0", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Weight = 0 }, false},
		{"score weight 10", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Weight = 10 }, true},
		{"score weight 10.01", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Weight = 10.01 }, false},
		{"choice weight 0", func(r *auditv1.CreateScorecardRequest) { choice(r).Weight = 0 }, false},
		{"choice weight 10", func(r *auditv1.CreateScorecardRequest) { choice(r).Weight = 10 }, true},
		{"choice weight 10.01", func(r *auditv1.CreateScorecardRequest) { choice(r).Weight = 10.01 }, false},
		{"critical yes with comment", func(r *auditv1.CreateScorecardRequest) {
			yes(r).Critical, yes(r).CommentRequired = true, true
		}, true},
		{"critical yes without comment", func(r *auditv1.CreateScorecardRequest) { yes(r).Critical = true }, false},
		{"yes comment without critical", func(r *auditv1.CreateScorecardRequest) { yes(r).CommentRequired = true }, true},
		{"criterion uuid", func(r *auditv1.CreateScorecardRequest) { score(r).Id = uuid.NewString() }, true},
		{"criterion temporary key", func(r *auditv1.CreateScorecardRequest) { score(r).Id = "q1" }, false},
		{"group temporary key", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Items[1].GetGroup().Id = "g1" }, false},
		{"option temporary key", func(r *auditv1.CreateScorecardRequest) { choice(r).Options[0].Id = "o1" }, false},
		{"empty text", func(r *auditv1.CreateScorecardRequest) { score(r).Text = "" }, false},
		{"empty group name", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Items[1].GetGroup().Name = "" }, false},
		{"criterion without kind", func(r *auditv1.CreateScorecardRequest) { score(r).Kind = nil }, false},
		{"item without kind", func(r *auditv1.CreateScorecardRequest) { r.Scorecard.Items[0].Kind = nil }, false},
		{"score without scale", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Scale = nil }, false},
		{"scale first > last", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Scale.First = 6 }, false},
		{"scale first below -15", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Scale.First = -16 }, false},
		{"scale last negative", func(r *auditv1.CreateScorecardRequest) {
			score(r).GetScore().Scale = &auditv1.ScoreRange{First: -5, Last: -1}
		}, false},
		{"scale last above 15", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().Scale.Last = 16 }, false},
		{"threshold in scale", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().CommentThreshold = new(int32(5)) }, true},
		{"threshold above scale", func(r *auditv1.CreateScorecardRequest) { score(r).GetScore().CommentThreshold = new(int32(6)) }, false},
		{"no options", func(r *auditv1.CreateScorecardRequest) { choice(r).Options = nil }, false},
		{"51 options", func(r *auditv1.CreateScorecardRequest) {
			for range 49 {
				choice(r).Options = append(choice(r).Options, &auditv1.Option{Name: "o"})
			}
		}, false},
		{"all options negative", func(r *auditv1.CreateScorecardRequest) { choice(r).Options[0].Score = -0.5 }, false},
		{"option score above 15", func(r *auditv1.CreateScorecardRequest) { choice(r).Options[0].Score = 15.5 }, false},
		{"empty option name", func(r *auditv1.CreateScorecardRequest) { choice(r).Options[0].Name = "" }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := validCreate()
			tt.modify(r)

			if tt.valid {
				require.NoError(t, v.Validate(r))
			} else {
				require.Error(t, v.Validate(r))
			}
		})
	}

	mask := &fieldmaskpb.FieldMask{Paths: []string{"name"}}

	for name, msg := range map[string]proto.Message{
		"update without scorecard": &auditv1.UpdateScorecardRequest{Id: 1, UpdateMask: mask},
		"update id 0":              &auditv1.UpdateScorecardRequest{Scorecard: &auditv1.Scorecard{}, UpdateMask: mask},
		"update without mask":      &auditv1.UpdateScorecardRequest{Id: 1, Scorecard: &auditv1.Scorecard{}},
		"read id 0":                &auditv1.ReadScorecardRequest{},
		"delete id 0":              &auditv1.DeleteScorecardRequest{},
		// A search filter by UNSPECIFIED would silently match nothing.
		"search unspecified type": &auditv1.SearchScorecardsRequest{Types: []auditv1.InteractionType{0}},
		"search unknown type":     &auditv1.SearchScorecardsRequest{Types: []auditv1.InteractionType{9}},
		"search size 1001":        &auditv1.SearchScorecardsRequest{Size: 1001},
		"search negative page":    &auditv1.SearchScorecardsRequest{Page: -1},
	} {
		require.Error(t, v.Validate(msg), name)
	}

	require.NoError(t, v.Validate(&auditv1.SearchScorecardsRequest{Size: 1000, Types: []auditv1.InteractionType{2}}))
	// Output-only fields are not validated: the server ignores them.
	require.NoError(t, v.Validate(&auditv1.UpdateScorecardRequest{Id: 1, Scorecard: &auditv1.Scorecard{Id: -5, CreatedAt: -1}, UpdateMask: mask}))
}

// An enum number outside int16 must not wrap into a valid value (65537 would become 1, the call type): it is clamped
// and model validation refuses it.
func TestEnumNumbersDoNotWrapAround(t *testing.T) {
	got, err := scorecardFromProto(&auditv1.Scorecard{Types: []auditv1.InteractionType{65537}})
	require.NoError(t, err)

	assert.Equal(t, []model.InteractionType{math.MaxInt16}, got.Types)

	got.Normalize()
	require.Error(t, got.Validate())
}
