package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"

	authpb "buf.build/gen/go/webitel/webitel-go/protocolbuffers/go"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

func planCtx(t *testing.T, method string) context.Context {
	t.Helper()

	return scopesCtx(t, method, true,
		&authpb.Objclass{Class: "cc_audit_plan", Rbac: true}, &authpb.Objclass{Class: "cc_audit_form", Rbac: true})
}

func newPlanService(t *testing.T) (*PlanService, *mocks.MockPlanStore) {
	t.Helper()

	m := mocks.NewMockPlanStore(gomock.NewController(t))

	return NewPlanService(m), m
}

func validPlan() *model.Plan {
	due := 24 * time.Hour

	return &model.Plan{
		DomainID:         99, // must be ignored: the domain comes from the session
		Name:             "Quality plan",
		Types:            []model.InteractionType{model.InteractionTypeCall},
		Conditions:       []model.Condition{{Column: "queue", Value: json.RawMessage(`[1]`)}},
		VolumePercent:    50,
		DueIn:            &due,
		ScorecardID:      3,
		EvaluatorUserIDs: []int64{7},
	}
}

// storedPlan is the plan the store holds before an update.
func storedPlan() *model.PlanView {
	p := validPlan()
	p.ID = 4
	p.DomainID = testDomain
	p.Description = "old description"
	p.Priority = 2
	p.Enabled = true
	p.EvaluatorTeamIDs = []int64{9}
	p.CreatedBy = 5
	p.UpdatedBy = 5

	return &model.PlanView{Plan: *p}
}

// patchPlanOn makes the store mock run the service callback on was, as the store does under its row lock.
func patchPlanOn(m *mocks.MockPlanStore, ctx context.Context, was *model.PlanView, check func(*model.Plan)) {
	m.EXPECT().Patch(ctx, testDomain, was.ID, gomock.Nil(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _, _ int64, _ *store.RBAC, mutate func(*model.Plan) error) (*model.PlanView, error) {
			next := was.Clone()
			if err := mutate(&next); err != nil {
				return nil, err
			}

			if check != nil {
				check(&next)
			}

			return &model.PlanView{Plan: next}, nil
		},
	)
}

func TestPlanCreate(t *testing.T) {
	svc, m := newPlanService(t)
	ctx := planCtx(t, auditv1.PlanService_CreatePlan_FullMethodName)

	in := validPlan()
	in.Enabled = true

	m.EXPECT().Create(ctx, testDomain, gomock.Any(), gomock.Nil()).DoAndReturn(
		func(_ context.Context, _ int64, in *model.Plan, _ *store.RBAC) (*model.PlanView, error) {
			assert.Equal(t, testUser, in.CreatedBy)
			assert.Equal(t, testUser, in.UpdatedBy)
			assert.True(t, in.Enabled, "enabled is taken as sent")

			return &model.PlanView{Plan: *in}, nil
		},
	)

	_, err := svc.Create(ctx, in)
	require.NoError(t, err)
}

func TestInvalidPlanNeverReachesStore(t *testing.T) {
	for name, mutate := range map[string]func(*model.Plan){
		"short name":    func(p *model.Plan) { p.Name = "ab" },
		"zero volume":   func(p *model.Plan) { p.VolumePercent = 0 },
		"no evaluators": func(p *model.Plan) { p.EvaluatorUserIDs = nil },
		"no scorecard":  func(p *model.Plan) { p.ScorecardID = 0 },
		"no conditions": func(p *model.Plan) { p.Conditions = nil },
	} {
		t.Run(name, func(t *testing.T) {
			// The mock has no expectations: any store call fails the test.
			svc, _ := newPlanService(t)

			in := validPlan()
			mutate(in)

			_, err := svc.Create(planCtx(t, auditv1.PlanService_CreatePlan_FullMethodName), in)
			assert.Equal(t, codes.InvalidArgument, errors.Code(err))
		})
	}
}

func TestPlanNoSessionNeverReachesStore(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no session":           context.Background(),
		"session without user": auth.ContextWithSession(context.Background(), &auth.Session{DomainID: testDomain}),
	} {
		t.Run(name, func(t *testing.T) {
			// The mock has no expectations: any store call fails the test.
			svc, _ := newPlanService(t)

			_, err := svc.Create(ctx, validPlan())
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "create")

			_, err = svc.Get(ctx, 1, nil)
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "get")

			_, _, err = svc.List(ctx, &model.PlanSearch{})
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "list")

			_, err = svc.Update(ctx, &model.Plan{ID: 1, Name: "Renamed"}, []string{model.PlanMaskName})
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "update")

			_, err = svc.SetEnabled(ctx, 1, false, false)
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "set enabled")

			err = svc.Delete(ctx, 1)
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "delete")
		})
	}
}

func TestPlanCallsUseSessionDomain(t *testing.T) {
	svc, m := newPlanService(t)
	params := &model.PlanSearch{Q: "x"}
	fields := []string{"name"}

	m.EXPECT().Get(gomock.Any(), testDomain, int64(3), fields).Return(&model.PlanView{}, nil)
	m.EXPECT().List(gomock.Any(), testDomain, params).Return(nil, false, nil)
	m.EXPECT().SetEnabled(gomock.Any(), testDomain, int64(3), testUser, false, true).Return(&model.PlanView{}, nil)
	m.EXPECT().Delete(gomock.Any(), testDomain, int64(3)).Return(nil)

	_, err := svc.Get(planCtx(t, auditv1.PlanService_GetPlan_FullMethodName), 3, fields)
	require.NoError(t, err)

	_, _, err = svc.List(planCtx(t, auditv1.PlanService_ListPlans_FullMethodName), params)
	require.NoError(t, err)

	_, err = svc.SetEnabled(planCtx(t, auditv1.PlanService_SetPlanEnabled_FullMethodName), 3, false, true)
	require.NoError(t, err)

	err = svc.Delete(planCtx(t, auditv1.PlanService_DeletePlan_FullMethodName), 3)
	require.NoError(t, err)
}

func TestPlanUpdateAppliesOnlyMaskedFields(t *testing.T) {
	svc, m := newPlanService(t)
	ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)
	was := storedPlan()

	// The request carries other values everywhere; only name and priority are in the mask.
	in := &model.Plan{ID: 4, Name: "New name", Description: "ignored", VolumePercent: 0, EvaluatorTeamIDs: []int64{1}}

	patchPlanOn(m, ctx, was, func(got *model.Plan) {
		assert.Equal(t, "New name", got.Name, "masked")
		assert.Zero(t, got.Priority, "masked")
		assert.True(t, got.Enabled)
		assert.Equal(t, "old description", got.Description)
		assert.Equal(t, int16(50), got.VolumePercent)
		assert.Equal(t, []int64{9}, got.EvaluatorTeamIDs)
		assert.Equal(t, was.Conditions, got.Conditions)
		assert.Equal(t, int64(5), got.CreatedBy)
		assert.Equal(t, testUser, got.UpdatedBy)
	})

	_, err := svc.Update(ctx, in, []string{model.PlanMaskName, model.PlanMaskPriority})
	require.NoError(t, err)
}

func TestPlanUpdateAllFields(t *testing.T) {
	svc, m := newPlanService(t)
	ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)

	in := &model.Plan{
		ID: 4, Name: "All", Description: "d", Priority: 7, VolumePercent: 100, ScorecardID: 6,
		Types:               []model.InteractionType{model.InteractionTypeEmail, model.InteractionTypeChat},
		Conditions:          []model.Condition{{Column: "agent", Value: json.RawMessage(`"x"`)}},
		AllowOtherScorecard: true, Transcribe: true,
		EvaluatorTeamIDs: []int64{3, 2},
	}

	patchPlanOn(m, ctx, storedPlan(), func(got *model.Plan) {
		assert.Equal(t, "All", got.Name)
		assert.Equal(t, "d", got.Description)
		assert.True(t, got.Enabled, "an update never switches the plan")
		assert.Equal(t, int32(7), got.Priority)
		assert.Equal(t, int16(100), got.VolumePercent)
		assert.Nil(t, got.DueIn, "an omitted value in the mask clears the field")
		assert.Equal(t, int32(6), got.ScorecardID)
		assert.Equal(t, []model.InteractionType{model.InteractionTypeEmail, model.InteractionTypeChat}, got.Types)
		assert.Equal(t, "agent", got.Conditions[0].Column)
		assert.True(t, got.AllowOtherScorecard)
		assert.True(t, got.Transcribe)
		assert.Nil(t, got.EvaluatorUserIDs, "evaluators are replaced as a whole")
		assert.Equal(t, []int64{3, 2}, got.EvaluatorTeamIDs)
	})

	_, err := svc.Update(ctx, in, model.PlanMaskAll)
	require.NoError(t, err)
}

func TestPlanUpdateInvalidAfterMerge(t *testing.T) {
	for name, mask := range map[string]string{
		"zero volume":   model.PlanMaskVolumePercent,
		"no evaluators": model.PlanMaskEvaluators,
		"no scorecard":  model.PlanMaskScorecard,
		"no types":      model.PlanMaskTypes,
	} {
		t.Run(name, func(t *testing.T) {
			svc, m := newPlanService(t)
			ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)

			// A nil check: if the merged plan passed, the store would return no error and the assert below fails.
			patchPlanOn(m, ctx, storedPlan(), nil)

			_, err := svc.Update(ctx, &model.Plan{ID: 4}, []string{mask})
			assert.Equal(t, codes.InvalidArgument, errors.Code(err))
		})
	}
}

func TestPlanUpdateRefusesToClearEvaluators(t *testing.T) {
	svc, m := newPlanService(t)
	ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)

	patchPlanOn(m, ctx, storedPlan(), nil)

	_, err := svc.Update(ctx, &model.Plan{ID: 4}, []string{model.PlanMaskEvaluators})
	assert.Equal(t, "audit.plan.evaluators_required", errors.ID(err))
}

func TestPlanUpdateWithoutStoredEvaluators(t *testing.T) {
	for name, tt := range map[string]struct {
		in   *model.Plan
		mask []string
	}{
		"edit with empty evaluators": {&model.Plan{ID: 4}, []string{model.PlanMaskPriority, model.PlanMaskEvaluators}},
		"edit":                       {&model.Plan{ID: 4, Name: "Renamed"}, []string{model.PlanMaskName}},
		"assign evaluators":          {&model.Plan{ID: 4, EvaluatorUserIDs: []int64{7}}, []string{model.PlanMaskEvaluators}},
	} {
		t.Run(name, func(t *testing.T) {
			svc, m := newPlanService(t)
			ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)

			was := storedPlan()
			was.EvaluatorUserIDs, was.EvaluatorTeamIDs = nil, nil

			patchPlanOn(m, ctx, was, nil)

			_, err := svc.Update(ctx, tt.in, tt.mask)
			require.NoError(t, err)
		})
	}
}

// Create and a change of the scorecard need the class right on scorecards and pass its record filter to the store.
func TestPlanScorecardAccess(t *testing.T) {
	tests := []struct {
		name      string
		super     bool
		scorecard *authpb.Objclass
		wantRBAC  *store.RBAC
		denied    bool
	}{
		{
			name: "scorecard acl", scorecard: &authpb.Objclass{Class: "cc_audit_form", Rbac: true},
			wantRBAC: &store.RBAC{Roles: []int64{testUser, testRole}},
		},
		{name: "class wide", super: true, scorecard: &authpb.Objclass{Class: "cc_audit_form", Rbac: true}},
		{name: "no acl on scorecards", scorecard: &authpb.Objclass{Class: "cc_audit_form"}},
		{name: "no scorecard class", denied: true},
		{name: "no read right", scorecard: &authpb.Objclass{Class: "cc_audit_form", Obac: true, Access: "w"}, denied: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, m := newPlanService(t)

			scopes := []*authpb.Objclass{{Class: "cc_audit_plan"}}
			if tt.scorecard != nil {
				scopes = append(scopes, tt.scorecard)
			}

			check := func(err error) {
				t.Helper()

				if tt.denied {
					assert.Equal(t, codes.PermissionDenied, errors.Code(err))
				} else {
					require.NoError(t, err)
				}
			}

			if !tt.denied {
				m.EXPECT().Create(gomock.Any(), testDomain, gomock.Any(), tt.wantRBAC).Return(&model.PlanView{}, nil)
			}

			_, err := svc.Create(scopesCtx(t, auditv1.PlanService_CreatePlan_FullMethodName, tt.super, scopes...), validPlan())
			check(err)

			m.EXPECT().Patch(gomock.Any(), testDomain, int64(4), tt.wantRBAC, gomock.Any()).DoAndReturn(
				func(_ context.Context, _, _ int64, _ *store.RBAC, mutate func(*model.Plan) error) (*model.PlanView, error) {
					next := storedPlan().Clone()

					return &model.PlanView{Plan: next}, mutate(&next)
				},
			).Times(2)

			ctx := scopesCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName, tt.super, scopes...)

			_, err = svc.Update(ctx, &model.Plan{ID: 4, ScorecardID: 6}, []string{model.PlanMaskScorecard})
			check(err)

			_, err = svc.Update(ctx, &model.Plan{ID: 4, ScorecardID: storedPlan().ScorecardID, Name: "Renamed"},
				[]string{model.PlanMaskScorecard, model.PlanMaskName})
			require.NoError(t, err, "the same scorecard needs no access")
		})
	}
}
