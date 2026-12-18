package grpc

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
)

func TestPlanRoundTrip(t *testing.T) {
	view := fullPlanView()

	pb, err := planToProto(view)
	require.NoError(t, err)

	assert.Equal(t, int64(4), pb.GetId())
	assert.Equal(t, int64(1_700_000_000_123), pb.GetCreatedAt())
	assert.Equal(t, int64(1_700_000_100_456), pb.GetUpdatedAt())
	assert.Equal(t, int64(1_700_000_050_789), pb.GetEnabledAt())
	assert.Equal(t, "Ann", pb.GetCreatedBy().GetName())
	assert.Equal(t, int64(3), pb.GetUpdatedBy().GetId())
	assert.Equal(t, &auditv1.Lookup{Id: 6, Name: "Quality"}, pb.GetScorecard())
	assert.Equal(t, &auditv1.DueIn{Value: 3, Unit: auditv1.DueUnit_DUE_UNIT_DAY}, pb.GetDueIn())
	assert.Equal(t, []*auditv1.Lookup{{Id: 7, Name: "Ann"}, {Id: 8, Name: "Bob"}}, pb.GetEvaluators().GetUsers())
	assert.Equal(t, []*auditv1.Lookup{{Id: 9, Name: "Support"}}, pb.GetEvaluators().GetTeams())
	assert.Equal(t, []auditv1.InteractionType{
		auditv1.InteractionType_INTERACTION_TYPE_CALL, auditv1.InteractionType_INTERACTION_TYPE_EMAIL,
	}, pb.GetTypes())
	require.Len(t, pb.GetConditions(), 2)
	assert.Equal(t, "csat", pb.GetConditions()[1].GetValue().GetStructValue().GetFields()["key"].GetStringValue())

	// The request side maps everything back to the same model.
	back, err := planFromProto(pb)
	require.NoError(t, err)

	want := view.Clone()
	want.ID, want.EnabledAt, want.CreatedAt, want.UpdatedAt = 0, nil, time.Time{}, time.Time{}

	back.Normalize()
	require.Len(t, back.Conditions, 2)

	for i := range want.Conditions {
		assert.JSONEq(t, string(want.Conditions[i].Value), string(back.Conditions[i].Value))
		back.Conditions[i].Value = want.Conditions[i].Value
	}

	assert.Equal(t, want, *back)
}

func TestPlanJSONNames(t *testing.T) {
	pb, err := planToProto(fullPlanView())
	require.NoError(t, err)

	b, err := protojson.Marshal(pb)
	require.NoError(t, err)

	var compact bytes.Buffer
	require.NoError(t, json.Compact(&compact, b))

	for _, name := range []string{
		`"enabledAt"`, `"dueIn"`, `"DUE_UNIT_DAY"`, `"allowOtherScorecard"`, `"evaluators"`, `"conditions"`,
		`"column"`, `"value":[1,2]`,
	} {
		assert.Contains(t, compact.String(), name)
	}
}

// A list without evaluators, conditions, due date or enabled_at leaves them out of the response.
func TestPlanToProtoOmitsUnloadedParts(t *testing.T) {
	v := &model.PlanView{Plan: model.Plan{ID: 4, Name: "Light"}}

	pb, err := planToProto(v)
	require.NoError(t, err)

	assert.Nil(t, pb.GetEvaluators())
	assert.Nil(t, pb.GetConditions())
	assert.Nil(t, pb.GetDueIn())
	assert.Zero(t, pb.GetEnabledAt())
	assert.Zero(t, pb.GetCreatedAt())
}

func TestPlanDueInHours(t *testing.T) {
	in, err := planFromProto(&auditv1.Plan{DueIn: &auditv1.DueIn{Value: 36, Unit: auditv1.DueUnit_DUE_UNIT_HOUR}})
	require.NoError(t, err)
	assert.Equal(t, 36*time.Hour, *in.DueIn)

	pb, err := planToProto(&model.PlanView{Plan: *in})
	require.NoError(t, err)
	assert.Equal(t, &auditv1.DueIn{Value: 36, Unit: auditv1.DueUnit_DUE_UNIT_HOUR}, pb.GetDueIn())

	days, err := planFromProto(&auditv1.Plan{DueIn: &auditv1.DueIn{Value: 48, Unit: auditv1.DueUnit_DUE_UNIT_HOUR}})
	require.NoError(t, err)

	pb, err = planToProto(&model.PlanView{Plan: *days})
	require.NoError(t, err)
	assert.Equal(t, &auditv1.DueIn{Value: 2, Unit: auditv1.DueUnit_DUE_UNIT_DAY}, pb.GetDueIn(), "whole days come back in days")
}

func TestPlanFromProtoRefusals(t *testing.T) {
	for name, tt := range map[string]struct {
		in *auditv1.Plan
		id string
	}{
		"unspecified due unit": {&auditv1.Plan{DueIn: &auditv1.DueIn{Value: 1}}, "audit.plan.due_in.unit"},
		"zero due value":       {&auditv1.Plan{DueIn: &auditv1.DueIn{Unit: auditv1.DueUnit_DUE_UNIT_DAY}}, "audit.plan.due_in"},
		"due overflow": {
			&auditv1.Plan{DueIn: &auditv1.DueIn{Value: math.MaxInt64, Unit: auditv1.DueUnit_DUE_UNIT_DAY}}, "audit.plan.due_in",
		},
		"scorecard above int": {&auditv1.Plan{Scorecard: &auditv1.Lookup{Id: 1 << 40}}, "audit.plan.scorecard_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := planFromProto(tt.in)
			assert.Equal(t, codes.InvalidArgument, errors.Code(err))
			assert.Equal(t, tt.id, errors.ID(err))
		})
	}

	// A missing condition value maps to an empty one, which model validation refuses.
	got, err := planFromProto(&auditv1.Plan{Conditions: []*auditv1.Condition{{Column: "queue"}}})
	require.NoError(t, err)
	assert.Empty(t, got.Conditions[0].Value)
	assert.False(t, json.Valid(got.Conditions[0].Value))

	// A negative scorecard id is left to model validation (scorecard is required).
	got, err = planFromProto(&auditv1.Plan{Scorecard: &auditv1.Lookup{Id: -3}})
	require.NoError(t, err)
	assert.Zero(t, got.ScorecardID)
}

func TestPlanEnumNumbersDoNotWrapAround(t *testing.T) {
	got, err := planFromProto(&auditv1.Plan{Types: []auditv1.InteractionType{65537}})
	require.NoError(t, err)
	assert.Equal(t, []model.InteractionType{math.MaxInt16}, got.Types)

	_, err = planFromProto(&auditv1.Plan{DueIn: &auditv1.DueIn{Value: 1, Unit: 65537}})
	assert.Equal(t, "audit.plan.due_in.unit", errors.ID(err))

	got, err = planFromProto(&auditv1.Plan{Volume: 65636})
	require.NoError(t, err)
	assert.Equal(t, int16(math.MaxInt16), got.Volume, "clamped, so validation refuses it")
}

func TestPlanToProtoBadStoredCondition(t *testing.T) {
	_, err := planToProto(&model.PlanView{Plan: model.Plan{Conditions: []model.Condition{{Column: "q", Value: json.RawMessage(`{`)}}}})
	assert.Equal(t, codes.Internal, errors.Code(err))
}

func TestPlanID(t *testing.T) {
	got, err := planID(math.MaxInt32)
	require.NoError(t, err)
	assert.Equal(t, int32(math.MaxInt32), got)

	for _, id := range []int64{0, -1, math.MaxInt32 + 1, 1 << 40} {
		_, err := planID(id)
		assert.Equal(t, codes.NotFound, errors.Code(err), id)
		assert.Equal(t, "audit.plan.not_found", errors.ID(err), id)
	}
}

// An id above the int column must not be truncated into another plan's id: it never reaches the store.
func TestPlanIDOutOfInt32RangeNeverReachesStore(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	srv, _ := newPlanServer(t)
	ctx := planSessionCtx()
	id := int64(1)<<32 + 4 // int32(id) would be 4

	_, err := srv.ReadPlan(ctx, &auditv1.ReadPlanRequest{Id: id})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	_, err = srv.UpdatePlan(ctx, &auditv1.UpdatePlanRequest{
		Id: id, Plan: &auditv1.Plan{}, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"name"}},
	})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	_, err = srv.DeletePlan(ctx, &auditv1.DeletePlanRequest{Id: id})
	assert.Equal(t, codes.NotFound, errors.Code(err))
}

func TestPlanUpdateMask(t *testing.T) {
	got, err := planUpdateMaskFromProto([]string{
		"name", "description", "enabled", "types", "priority", "conditions", "volume", "dueIn",
		"scorecard", "allow_other_scorecard", "transcribe", "evaluators", "name",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		model.PlanMaskName, model.PlanMaskDescription, model.PlanMaskEnabled, model.PlanMaskTypes, model.PlanMaskPriority,
		model.PlanMaskConditions, model.PlanMaskVolume, model.PlanMaskDueIn, model.PlanMaskScorecard, model.PlanMaskAllowOtherScorecard,
		model.PlanMaskTranscribe, model.PlanMaskEvaluators,
	}, got, "proto and JSON names, duplicates dropped")

	all, err := planUpdateMaskFromProto([]string{"*"})
	require.NoError(t, err)
	assert.ElementsMatch(t, model.PlanMaskAll, all)

	for _, bad := range [][]string{
		nil, {""}, {"id"}, {"enabled_at"}, {"created_at"}, {"name", "updated_by"}, {"evaluators.users"},
		{"due_in.value"}, {"items"}, {"teams"},
	} {
		_, err := planUpdateMaskFromProto(bad)
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), bad)
	}
}

// The service does not check the mask: the handler must refuse an unknown or empty one before the store.
func TestUpdatePlanBadMaskNeverReachesStore(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	srv, _ := newPlanServer(t)

	for _, mask := range []*fieldmaskpb.FieldMask{nil, {}, {Paths: []string{"createdBy"}}} {
		_, err := srv.UpdatePlan(planSessionCtx(), &auditv1.UpdatePlanRequest{Id: 1, Plan: &auditv1.Plan{}, UpdateMask: mask})
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), mask)
	}
}

func TestUpdatePlanPassesIDAndMask(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()
	was := fullPlanView()

	m.EXPECT().Patch(ctx, int64(1), int32(4), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ int64, _ int32, mutate func(*model.Plan) error) (*model.PlanView, error) {
			next := was.Clone()
			if err := mutate(&next); err != nil {
				return nil, err
			}

			return &model.PlanView{Plan: next, Scorecard: was.Scorecard}, nil
		},
	)

	got, err := srv.UpdatePlan(ctx, &auditv1.UpdatePlanRequest{
		Id:         4,
		Plan:       &auditv1.Plan{Name: "Renamed", Enabled: false, Volume: 0},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"name", "enabled"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.GetPlan().GetName())
	assert.False(t, got.GetPlan().GetEnabled())
	assert.Equal(t, int32(30), got.GetPlan().GetVolume(), "volume is not in the mask")
}

func TestCreatePlanMapsRequest(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().Create(ctx, int64(1), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ int64, in *model.Plan) (*model.PlanView, error) {
			assert.Equal(t, int32(6), in.ScorecardID)
			assert.Equal(t, []int64{7}, in.EvaluatorUserIDs)
			assert.Equal(t, 2*time.Hour, *in.DueIn)
			assert.JSONEq(t, `[1,2]`, string(in.Conditions[0].Value))
			assert.Equal(t, int64(2), in.CreatedBy)

			in.ID = 10

			return &model.PlanView{Plan: *in, Scorecard: &model.Lookup{ID: 6, Name: "Quality"}}, nil
		},
	)

	got, err := srv.CreatePlan(ctx, validPlanCreate())
	require.NoError(t, err)
	assert.Equal(t, int64(10), got.GetPlan().GetId())
	assert.Equal(t, "Quality", got.GetPlan().GetScorecard().GetName())
}

func TestDeletePlanReturnsEmptyResponse(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().Delete(ctx, int64(1), int32(4)).Return(nil)

	got, err := srv.DeletePlan(ctx, &auditv1.DeletePlanRequest{Id: 4})
	require.NoError(t, err)
	assert.True(t, proto.Equal(&auditv1.DeletePlanResponse{}, got))
}

func TestPlanSearchFromProto(t *testing.T) {
	no := false
	got, err := planSearchFromProto(&auditv1.SearchPlansRequest{
		Page: 2, Size: 30, Q: "q", Sort: "-scorecard", Fields: []string{"id,dueIn", "evaluators conditions"},
		Ids: []int64{1, 1 << 40}, ScorecardIds: []int64{5}, Enabled: &no,
		Types: []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CHAT},
	})
	require.NoError(t, err)

	assert.Equal(t, &model.PlanSearch{
		Page: 2, Size: 30, Q: "q", Sort: "-scorecard", Fields: []string{"id", "due_in", "evaluators", "conditions"},
		IDs: []int64{1, 1 << 40}, ScorecardIDs: []int64{5}, Enabled: &no,
		Types: []model.InteractionType{model.InteractionTypeChat},
	}, got, "an explicit false filters")

	empty, err := planSearchFromProto(&auditv1.SearchPlansRequest{})
	require.NoError(t, err)
	assert.Nil(t, empty.Fields, "the store default")
	assert.Nil(t, empty.Enabled, "unset does not filter")

	for _, name := range []string{"items", "teams", "users", "CreatedAt", "nope"} {
		_, err := planSearchFromProto(&auditv1.SearchPlansRequest{Fields: []string{"id," + name}})
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), name)
		assert.Equal(t, "audit.plan.field_unknown", errors.ID(err), name)
	}
}

func TestSearchPlansMapsItems(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().Search(ctx, int64(1), &model.PlanSearch{Page: 1, Size: 10}).
		Return([]*model.PlanView{fullPlanView(), {Plan: model.Plan{ID: 5, Name: "Light"}}}, true, nil)

	got, err := srv.SearchPlans(ctx, &auditv1.SearchPlansRequest{Page: 1, Size: 10})
	require.NoError(t, err)
	assert.True(t, got.GetNext())
	require.Len(t, got.GetItems(), 2)
	assert.Equal(t, "Quality plan", got.GetItems()[0].GetName())
	assert.Nil(t, got.GetItems()[1].GetEvaluators())
}

// The static limits of the model live in the proto rules too (the server runs protovalidate before the handler).
func TestPlanProtoValidation(t *testing.T) {
	v, err := protovalidate.New()
	require.NoError(t, err)

	require.NoError(t, v.Validate(validPlanCreate()))

	for _, tt := range []struct {
		name   string
		modify func(p *auditv1.Plan)
		valid  bool
	}{
		// Empty name and volume are left to the model (an update mask may leave them out).
		{"empty name", func(p *auditv1.Plan) { p.Name = "" }, true},
		{"short name", func(p *auditv1.Plan) { p.Name = "ab" }, false},
		{"long name", func(p *auditv1.Plan) { p.Name = strings.Repeat("n", 257) }, false},
		{"long description", func(p *auditv1.Plan) { p.Description = strings.Repeat("d", 517) }, false},
		{"unspecified type", func(p *auditv1.Plan) { p.Types = append(p.Types, 0) }, false},
		{"duplicate type", func(p *auditv1.Plan) { p.Types = append(p.Types, 1) }, false},
		{"negative priority", func(p *auditv1.Plan) { p.Priority = -1 }, false},
		{"zero volume", func(p *auditv1.Plan) { p.Volume = 0 }, true},
		{"volume 100", func(p *auditv1.Plan) { p.Volume = 100 }, true},
		{"volume 101", func(p *auditv1.Plan) { p.Volume = 101 }, false},
		{"negative volume", func(p *auditv1.Plan) { p.Volume = -1 }, false},
		{"no due date", func(p *auditv1.Plan) { p.DueIn = nil }, true},
		{"due value 0", func(p *auditv1.Plan) { p.DueIn.Value = 0 }, false},
		{"due unit unspecified", func(p *auditv1.Plan) { p.DueIn.Unit = 0 }, false},
		{"condition without column", func(p *auditv1.Plan) { p.Conditions[0].Column = "" }, false},
		{"condition without value", func(p *auditv1.Plan) { p.Conditions[0].Value = nil }, false},
		{"condition null value", func(p *auditv1.Plan) { p.Conditions[0].Value = structpb.NewNullValue() }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := validPlanCreate()
			tt.modify(r.GetPlan())

			if tt.valid {
				require.NoError(t, v.Validate(r))
			} else {
				require.Error(t, v.Validate(r))
			}
		})
	}

	mask := &fieldmaskpb.FieldMask{Paths: []string{"name"}}

	for name, msg := range map[string]proto.Message{
		"create without plan":     &auditv1.CreatePlanRequest{},
		"update without plan":     &auditv1.UpdatePlanRequest{Id: 1, UpdateMask: mask},
		"update id 0":             &auditv1.UpdatePlanRequest{Plan: &auditv1.Plan{}, UpdateMask: mask},
		"update without mask":     &auditv1.UpdatePlanRequest{Id: 1, Plan: &auditv1.Plan{}},
		"read id 0":               &auditv1.ReadPlanRequest{},
		"delete id 0":             &auditv1.DeletePlanRequest{},
		"search unspecified type": &auditv1.SearchPlansRequest{Types: []auditv1.InteractionType{0}},
		"search size 1001":        &auditv1.SearchPlansRequest{Size: 1001},
		"search negative page":    &auditv1.SearchPlansRequest{Page: -1},
		"search 101 ids":          &auditv1.SearchPlansRequest{Ids: make([]int64, 101)},
	} {
		require.Error(t, v.Validate(msg), name)
	}
}

func newPlanServer(t *testing.T) (*PlanServer, *mocks.MockPlanStore) {
	t.Helper()

	m := mocks.NewMockPlanStore(gomock.NewController(t))

	return NewPlanServer(service.NewPlanService(m)), m
}

func planSessionCtx() context.Context {
	return auth.ContextWithSession(context.Background(), &auth.Session{DomainID: 1, UserID: 2})
}

func validPlanCreate() *auditv1.CreatePlanRequest {
	return &auditv1.CreatePlanRequest{Plan: &auditv1.Plan{
		Name:       "Quality plan",
		Types:      []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CALL},
		Conditions: []*auditv1.Condition{{Column: "queue", Value: structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewNumberValue(1), structpb.NewNumberValue(2)}})}},
		Evaluators: &auditv1.Evaluators{Users: []*auditv1.Lookup{{Id: 7}}},
		Volume:     50,
		DueIn:      &auditv1.DueIn{Value: 2, Unit: auditv1.DueUnit_DUE_UNIT_HOUR},
		Scorecard:  &auditv1.Lookup{Id: 6},
	}}
}

// fullPlanView sets every field the API carries, each to a non-zero value.
func fullPlanView() *model.PlanView {
	due := 3 * 24 * time.Hour
	enabledAt := time.UnixMilli(1_700_000_050_789)

	return &model.PlanView{
		Plan: model.Plan{
			ID: 4, Name: "Quality plan", Description: "desc", Enabled: true, EnabledAt: &enabledAt,
			Types:    []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeEmail},
			Priority: 5,
			Conditions: []model.Condition{
				{Column: "queue", Value: json.RawMessage(`[1,2]`)},
				{Column: "variable", Value: json.RawMessage(`{"key":"csat","value":"5"}`)},
			},
			Volume: 30, DueIn: &due, ScorecardID: 6, AllowOtherScorecard: true, Transcribe: true,
			EvaluatorUserIDs: []int64{7, 8}, EvaluatorTeamIDs: []int64{9},
			CreatedAt: time.UnixMilli(1_700_000_000_123),
			UpdatedAt: time.UnixMilli(1_700_000_100_456),
		},
		Scorecard:      &model.Lookup{ID: 6, Name: "Quality"},
		EvaluatorUsers: []model.Lookup{{ID: 7, Name: "Ann"}, {ID: 8, Name: "Bob"}},
		EvaluatorTeams: []model.Lookup{{ID: 9, Name: "Support"}},
		Creator:        &model.Lookup{ID: 2, Name: "Ann"},
		Updater:        &model.Lookup{ID: 3, Name: "Bob"},
	}
}
