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

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	"github.com/webitel/webitel-audit/gen/mocks"
	"github.com/webitel/webitel-audit/internal/model"
)

func planCtx(t *testing.T, method string) context.Context {
	t.Helper()

	return classCtx(t, "cc_audit_plan", method, true)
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
	m.EXPECT().Patch(ctx, testDomain, was.ID, gomock.Any()).DoAndReturn(
		func(_ context.Context, _, _ int64, mutate func(*model.Plan) error) (*model.PlanView, error) {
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
	in.Name = "  Quality plan "
	in.Enabled = true
	in.EvaluatorUserIDs = []int64{8, 7, 8}

	m.EXPECT().Create(ctx, testDomain, gomock.Any()).DoAndReturn(
		func(_ context.Context, _ int64, in *model.Plan) (*model.PlanView, error) {
			assert.Equal(t, testUser, in.CreatedBy)
			assert.Equal(t, testUser, in.UpdatedBy)
			assert.Equal(t, "Quality plan", in.Name, "normalized before the store")
			assert.Equal(t, []int64{7, 8}, in.EvaluatorUserIDs, "normalized before the store")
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

			err = svc.Delete(ctx, 1)
			assert.Equal(t, codes.Unauthenticated, errors.Code(err), "delete")
		})
	}
}

func TestPlanGetListDeleteUseSessionDomain(t *testing.T) {
	svc, m := newPlanService(t)
	params := &model.PlanSearch{Q: "x"}
	fields := []string{"name"}

	m.EXPECT().Get(gomock.Any(), testDomain, int64(3), fields).Return(&model.PlanView{}, nil)
	m.EXPECT().List(gomock.Any(), testDomain, params).Return(nil, false, nil)
	m.EXPECT().Delete(gomock.Any(), testDomain, int64(3)).Return(nil)

	_, err := svc.Get(planCtx(t, auditv1.PlanService_GetPlan_FullMethodName), 3, fields)
	require.NoError(t, err)

	_, _, err = svc.List(planCtx(t, auditv1.PlanService_ListPlans_FullMethodName), params)
	require.NoError(t, err)

	err = svc.Delete(planCtx(t, auditv1.PlanService_DeletePlan_FullMethodName), 3)
	require.NoError(t, err)
}

func TestPlanUpdateAppliesOnlyMaskedFields(t *testing.T) {
	svc, m := newPlanService(t)
	ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)
	was := storedPlan()

	// The request carries other values everywhere; only name and enabled are in the mask.
	in := &model.Plan{ID: 4, Name: "  New name ", Description: "ignored", VolumePercent: 0, EvaluatorTeamIDs: []int64{1}}

	patchPlanOn(m, ctx, was, func(got *model.Plan) {
		assert.Equal(t, "New name", got.Name, "masked and normalized")
		assert.False(t, got.Enabled, "masked")
		assert.Equal(t, "old description", got.Description)
		assert.Equal(t, int16(50), got.VolumePercent)
		assert.Equal(t, []int64{9}, got.EvaluatorTeamIDs)
		assert.Equal(t, was.Conditions, got.Conditions)
		assert.Equal(t, int64(5), got.CreatedBy)
		assert.Equal(t, testUser, got.UpdatedBy)
	})

	_, err := svc.Update(ctx, in, []string{model.PlanMaskName, model.PlanMaskEnabled})
	require.NoError(t, err)
}

func TestPlanUpdateAllFields(t *testing.T) {
	svc, m := newPlanService(t)
	ctx := planCtx(t, auditv1.PlanService_UpdatePlan_FullMethodName)

	in := &model.Plan{
		ID: 4, Name: "All", Description: "d", Priority: 7, VolumePercent: 100, ScorecardID: 6,
		Types:               []model.InteractionType{model.InteractionTypeEmail, model.InteractionTypeChat},
		Conditions:          []model.Condition{{Column: " agent ", Value: json.RawMessage(`"x"`)}},
		AllowOtherScorecard: true, Transcribe: true,
		EvaluatorTeamIDs: []int64{3, 2},
	}

	patchPlanOn(m, ctx, storedPlan(), func(got *model.Plan) {
		assert.Equal(t, "All", got.Name)
		assert.Equal(t, "d", got.Description)
		assert.False(t, got.Enabled)
		assert.Equal(t, int32(7), got.Priority)
		assert.Equal(t, int16(100), got.VolumePercent)
		assert.Nil(t, got.DueIn, "an omitted value in the mask clears the field")
		assert.Equal(t, int32(6), got.ScorecardID)
		assert.Equal(t, []model.InteractionType{model.InteractionTypeChat, model.InteractionTypeEmail}, got.Types)
		assert.Equal(t, "agent", got.Conditions[0].Column)
		assert.True(t, got.AllowOtherScorecard)
		assert.True(t, got.Transcribe)
		assert.Nil(t, got.EvaluatorUserIDs, "evaluators are replaced as a whole")
		assert.Equal(t, []int64{2, 3}, got.EvaluatorTeamIDs)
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
