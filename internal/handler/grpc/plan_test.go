package grpc

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
	"github.com/webitel/webitel-audit/internal/store"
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
	assert.Equal(t, int32(3*24*3600), pb.GetDueInSec())
	assert.Equal(t, int32(30), pb.GetVolumePercent())
	assert.Equal(t, []*auditv1.Lookup{{Id: 7, Name: "Ann"}, {Id: 8, Name: "Bob"}}, pb.GetEvaluators().GetUsers())
	assert.Equal(t, []*auditv1.Lookup{{Id: 9, Name: "Support"}}, pb.GetEvaluators().GetTeams())
	assert.Equal(t, []auditv1.InteractionType{
		auditv1.InteractionType_INTERACTION_TYPE_CALL, auditv1.InteractionType_INTERACTION_TYPE_EMAIL,
	}, pb.GetTypes())
	assert.Equal(t, []int32{4, 1, 3, 2},
		[]int32{pb.GetPendingCount(), pb.GetOverdueCount(), pb.GetCompletedCount(), pb.GetSkippedCount()})
	require.Len(t, pb.GetConditions(), 2)
	assert.Equal(t, "csat", pb.GetConditions()[1].GetValue().GetStructValue().GetFields()["key"].GetStringValue())

	// The request side maps everything back to the same model.
	back, err := planFromProto(pb)
	require.NoError(t, err)

	want := view.Clone()
	want.ID, want.EnabledAt, want.CreatedAt, want.UpdatedAt = 0, nil, time.Time{}, time.Time{}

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
		`"enabledAt"`, `"dueInSec":259200`, `"volumePercent":30`, `"allowOtherScorecard"`, `"evaluators"`, `"conditions"`,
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
	assert.Zero(t, pb.GetDueInSec())
	assert.Zero(t, pb.GetEnabledAt())
	assert.Zero(t, pb.GetCreatedAt())
}

func TestPlanDueInSec(t *testing.T) {
	in, err := planFromProto(&auditv1.Plan{DueInSec: 48 * 3600})
	require.NoError(t, err)
	assert.Equal(t, 48*time.Hour, *in.DueIn)

	pb, err := planToProto(&model.PlanView{Plan: *in})
	require.NoError(t, err)
	assert.Equal(t, int32(48*3600), pb.GetDueInSec(), "comes back as sent")

	in, err = planFromProto(&auditv1.Plan{})
	require.NoError(t, err)
	assert.Nil(t, in.DueIn, "0 is no due date")
}

func TestPlanFromProtoRefusals(t *testing.T) {
	_, err := planFromProto(&auditv1.Plan{Scorecard: &auditv1.Lookup{Id: 1 << 40}})
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	assert.Equal(t, "audit.plan.scorecard_unknown", errors.ID(err))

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

	got, err = planFromProto(&auditv1.Plan{VolumePercent: 65636})
	require.NoError(t, err)
	assert.Equal(t, int16(math.MaxInt16), got.VolumePercent, "clamped, so validation refuses it")
}

func TestPlanToProtoBadStoredCondition(t *testing.T) {
	_, err := planToProto(&model.PlanView{Plan: model.Plan{Conditions: []model.Condition{{Column: "q", Value: json.RawMessage(`{`)}}}})
	assert.Equal(t, codes.Internal, errors.Code(err))
}

func TestPlanUpdateMask(t *testing.T) {
	tests := []struct {
		name   string
		paths  []string
		want   []string
		wantID string
	}{
		{
			name: "every_field_once",
			paths: []string{
				"name", "description", "types", "priority", "conditions", "volume_percent", "dueInSec",
				"scorecard", "allow_other_scorecard", "transcribe", "evaluators", "name",
			},
			want: []string{
				model.PlanMaskName, model.PlanMaskDescription, model.PlanMaskTypes, model.PlanMaskPriority,
				model.PlanMaskConditions, model.PlanMaskVolumePercent, model.PlanMaskDueInSec, model.PlanMaskScorecard,
				model.PlanMaskAllowOtherScorecard, model.PlanMaskTranscribe, model.PlanMaskEvaluators,
			},
		},
		{name: "all", paths: []string{"*"}, want: model.PlanMaskAll},
		{
			name:  "root_of_path",
			paths: []string{"evaluators.users.[0].id", "evaluators.teams", "conditions.[0].column", "scorecard.id"},
			want:  []string{model.PlanMaskEvaluators, model.PlanMaskConditions, model.PlanMaskScorecard},
		},
		{name: "output_only_ignored", paths: []string{"id", "enabled_at", "createdAt", "name"}, want: []string{model.PlanMaskName}},
		{name: "empty", wantID: "audit.plan.mask_required"},
		{name: "blank", paths: []string{""}, wantID: "audit.plan.mask_unknown"},
		{name: "unknown", paths: []string{"name", "teams"}, wantID: "audit.plan.mask_unknown"},
		{name: "old_names", paths: []string{"volume"}, wantID: "audit.plan.mask_unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := planUpdateMaskFromProto(tt.paths)
			if tt.wantID != "" {
				assert.Equal(t, codes.InvalidArgument, errors.Code(err))
				assert.Equal(t, tt.wantID, errors.ID(err))

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// The service does not check the mask: the handler must refuse an unknown or empty one before the store.
func TestUpdatePlanBadMaskNeverReachesStore(t *testing.T) {
	// The mock has no expectations: any store call fails the test.
	srv, _ := newPlanServer(t)

	for _, mask := range [][]string{nil, {}, {"nope"}} {
		_, err := srv.UpdatePlan(planSessionCtx(), &auditv1.UpdatePlanRequest{Id: 1, Plan: &auditv1.Plan{}, XJsonMask: mask})
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), mask)
	}
}

func TestUpdatePlanPassesIDAndMask(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()
	was := fullPlanView()

	m.EXPECT().Patch(ctx, int64(1), int64(4), gomock.Nil(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _, _ int64, _ *store.RBAC, mutate func(*model.Plan) error) (*model.PlanView, error) {
			next := was.Clone()
			if err := mutate(&next); err != nil {
				return nil, err
			}

			return &model.PlanView{Plan: next, Scorecard: was.Scorecard}, nil
		},
	)

	got, err := srv.UpdatePlan(ctx, &auditv1.UpdatePlanRequest{
		Id:        4,
		Plan:      &auditv1.Plan{Name: "Renamed", Priority: 8, VolumePercent: 0},
		XJsonMask: []string{"name", "priority"},
	})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.GetPlan().GetName())
	assert.Equal(t, int32(8), got.GetPlan().GetPriority())
	assert.True(t, got.GetPlan().GetEnabled())
	assert.Equal(t, int32(30), got.GetPlan().GetVolumePercent(), "volume_percent is not in the mask")
}

func TestSetPlanEnabledPassesRequest(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().SetEnabled(ctx, int64(1), int64(4), int64(2), false, true).Return(fullPlanView(), nil)
	m.EXPECT().SetEnabled(ctx, int64(1), int64(4), int64(2), true, false).Return(fullPlanView(), nil)

	_, err := srv.SetPlanEnabled(ctx, &auditv1.SetPlanEnabledRequest{Id: 4, Enabled: new(false), RemovePending: true})
	require.NoError(t, err)

	got, err := srv.SetPlanEnabled(ctx, &auditv1.SetPlanEnabledRequest{Id: 4, Enabled: new(true)})
	require.NoError(t, err)
	assert.Equal(t, "Quality plan", got.GetPlan().GetName())
}

func TestCreatePlanMapsRequest(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().Create(ctx, int64(1), gomock.Any(), gomock.Nil()).DoAndReturn(
		func(_ context.Context, _ int64, in *model.Plan, _ *store.RBAC) (*model.PlanView, error) {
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

func TestGetPlanPassesFields(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().Get(ctx, int64(1), int64(4), []string{"name", "due_in_sec"}).Return(fullPlanView(), nil)
	m.EXPECT().Get(ctx, int64(1), int64(4), nil).Return(fullPlanView(), nil)

	got, err := srv.GetPlan(ctx, &auditv1.GetPlanRequest{Id: 4, Fields: []string{"name,dueInSec"}})
	require.NoError(t, err)
	assert.Equal(t, "Quality plan", got.GetPlan().GetName())

	_, err = srv.GetPlan(ctx, &auditv1.GetPlanRequest{Id: 4})
	require.NoError(t, err)

	_, err = srv.GetPlan(ctx, &auditv1.GetPlanRequest{Id: 4, Fields: []string{"nope"}})
	assert.Equal(t, "audit.plan.field_unknown", errors.ID(err))
}

func TestDeletePlanReturnsEmptyResponse(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().Delete(ctx, int64(1), int64(4)).Return(nil)

	got, err := srv.DeletePlan(ctx, &auditv1.DeletePlanRequest{Id: 4})
	require.NoError(t, err)
	assert.True(t, proto.Equal(&auditv1.DeletePlanResponse{}, got))
}

func TestPlanSearchFromProto(t *testing.T) {
	no := false
	got, err := planSearchFromProto(&auditv1.ListPlansRequest{
		Page: 2, Size: 30, Q: "q", Sort: "-scorecard", Fields: []string{"id,dueInSec", "evaluators conditions"},
		Ids: []int64{1, 1 << 40}, ScorecardIds: []int64{5}, Enabled: &no,
		Types: []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CHAT},
	})
	require.NoError(t, err)

	assert.Equal(t, &model.PlanSearch{
		Page: 2, Size: 30, Q: "q", Sort: "-scorecard", Fields: []string{"id", "due_in_sec", "evaluators", "conditions"},
		IDs: []int64{1, 1 << 40}, ScorecardIDs: []int64{5}, Enabled: &no,
		Types: []model.InteractionType{model.InteractionTypeChat},
	}, got, "an explicit false filters")

	empty, err := planSearchFromProto(&auditv1.ListPlansRequest{})
	require.NoError(t, err)
	assert.Nil(t, empty.Fields, "the store default")
	assert.Nil(t, empty.Enabled, "unset does not filter")

	for _, name := range []string{"items", "teams", "users", "CreatedAt", "nope"} {
		_, err := planSearchFromProto(&auditv1.ListPlansRequest{Fields: []string{"id," + name}})
		assert.Equal(t, codes.InvalidArgument, errors.Code(err), name)
		assert.Equal(t, "audit.plan.field_unknown", errors.ID(err), name)
	}
}

func TestListPlansMapsItems(t *testing.T) {
	srv, m := newPlanServer(t)
	ctx := planSessionCtx()

	m.EXPECT().List(ctx, int64(1), &model.PlanSearch{Page: 1, Size: 10}).
		Return([]*model.PlanView{fullPlanView(), {Plan: model.Plan{ID: 5, Name: "Light"}}}, true, nil)

	got, err := srv.ListPlans(ctx, &auditv1.ListPlansRequest{Page: 1, Size: 10})
	require.NoError(t, err)
	assert.True(t, got.GetNext())
	require.Len(t, got.GetItems(), 2)
	assert.Equal(t, "Quality plan", got.GetItems()[0].GetName())
	assert.Nil(t, got.GetItems()[1].GetEvaluators())
}

// Only the rules of our own proto CEL; the standard field rules are protovalidate's.
func TestPlanRequestRules(t *testing.T) {
	v, err := protovalidate.New()
	require.NoError(t, err)

	create := func(modify func(p *auditv1.Plan)) proto.Message {
		r := validPlanCreate()
		modify(r.GetPlan())

		return r
	}

	tests := []struct {
		name    string
		req     proto.Message
		wantErr string
	}{
		{name: "create", req: validPlanCreate()},
		{name: "create_without_name", req: create(func(p *auditv1.Plan) { p.Name = "" }), wantErr: "audit.plan.name_required"},
		{name: "create_without_types", req: create(func(p *auditv1.Plan) { p.Types = nil }), wantErr: "audit.plan.types_required"},
		{
			name: "create_without_conditions", req: create(func(p *auditv1.Plan) { p.Conditions = nil }),
			wantErr: "audit.plan.conditions_required",
		},
		{
			name: "create_without_evaluators", req: create(func(p *auditv1.Plan) { p.Evaluators = nil }),
			wantErr: "audit.plan.evaluators_required",
		},
		{
			name: "create_with_empty_evaluators", req: create(func(p *auditv1.Plan) { p.Evaluators = &auditv1.Evaluators{} }),
			wantErr: "audit.plan.evaluators_required",
		},
		{name: "create_with_team_only", req: create(func(p *auditv1.Plan) {
			p.Evaluators = &auditv1.Evaluators{Teams: []*auditv1.Lookup{{Id: 9}}}
		})},
		{
			name: "create_without_volume", req: create(func(p *auditv1.Plan) { p.VolumePercent = 0 }),
			wantErr: "audit.plan.volume_percent_required",
		},
		{
			name: "create_without_scorecard", req: create(func(p *auditv1.Plan) { p.Scorecard = nil }),
			wantErr: "audit.plan.scorecard_required",
		},
		{name: "create_without_due_date", req: create(func(p *auditv1.Plan) { p.DueInSec = 0 })},
		{
			name: "create_due_not_whole_hours", req: create(func(p *auditv1.Plan) { p.DueInSec = 5400 }),
			wantErr: "audit.plan.due_in_whole_hours",
		},
		{
			name: "update_one_field",
			req:  &auditv1.UpdatePlanRequest{Id: 1, Plan: &auditv1.Plan{Priority: 2}, XJsonMask: []string{"priority"}},
		},
		{
			name:    "update_enabled",
			req:     &auditv1.UpdatePlanRequest{Id: 1, Plan: &auditv1.Plan{Enabled: true}, XJsonMask: []string{"name", "enabled"}},
			wantErr: "audit.plan.enabled_not_updatable",
		},
		{name: "enable", req: &auditv1.SetPlanEnabledRequest{Id: 1, Enabled: new(true)}},
		{name: "disable", req: &auditv1.SetPlanEnabledRequest{Id: 1, Enabled: new(false)}},
		{name: "disable_remove_pending", req: &auditv1.SetPlanEnabledRequest{Id: 1, Enabled: new(false), RemovePending: true}},
		{
			name: "enable_remove_pending", req: &auditv1.SetPlanEnabledRequest{Id: 1, Enabled: new(true), RemovePending: true},
			wantErr: "audit.plan.remove_pending_enabled",
		},
		{
			name: "remove_pending_without_enabled", req: &auditv1.SetPlanEnabledRequest{Id: 1, RemovePending: true},
			wantErr: "required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := v.Validate(tt.req)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			assert.Equal(t, []string{tt.wantErr}, ruleIDs(err))
		})
	}
}

func newPlanServer(t *testing.T) (*PlanServer, *mocks.MockPlanStore) {
	t.Helper()

	m := mocks.NewMockPlanStore(gomock.NewController(t))

	return NewPlanServer(service.NewPlanService(m)), m
}

func planSessionCtx() context.Context {
	return auth.ContextWithSession(context.Background(), &auth.Session{
		DomainID: 1, UserID: 2, Scopes: map[string]auth.Scope{"cc_audit_form": {}},
	})
}

func validPlanCreate() *auditv1.CreatePlanRequest {
	return &auditv1.CreatePlanRequest{Plan: &auditv1.Plan{
		Name:          "Quality plan",
		Types:         []auditv1.InteractionType{auditv1.InteractionType_INTERACTION_TYPE_CALL},
		Conditions:    []*auditv1.Condition{{Column: "queue", Value: structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewNumberValue(1), structpb.NewNumberValue(2)}})}},
		Evaluators:    &auditv1.Evaluators{Users: []*auditv1.Lookup{{Id: 7}}},
		VolumePercent: 50,
		DueInSec:      2 * 3600,
		Scorecard:     &auditv1.Lookup{Id: 6},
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
			VolumePercent: 30, DueIn: &due, ScorecardID: 6, AllowOtherScorecard: true, Transcribe: true,
			EvaluatorUserIDs: []int64{7, 8}, EvaluatorTeamIDs: []int64{9},
			CreatedAt: time.UnixMilli(1_700_000_000_123),
			UpdatedAt: time.UnixMilli(1_700_000_100_456),
		},
		Scorecard:      &model.Lookup{ID: 6, Name: "Quality"},
		EvaluatorUsers: []model.Lookup{{ID: 7, Name: "Ann"}, {ID: 8, Name: "Bob"}},
		EvaluatorTeams: []model.Lookup{{ID: 9, Name: "Support"}},
		Creator:        &model.Lookup{ID: 2, Name: "Ann"},
		Updater:        &model.Lookup{ID: 3, Name: "Bob"},
		PendingCount:   4, OverdueCount: 1, CompletedCount: 3, SkippedCount: 2,
	}
}
