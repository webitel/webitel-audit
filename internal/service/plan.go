package service

import (
	"context"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

// PlanService applies the plan rules; the caller's domain and user always come from the session.
// Plans have no record ACL: the auth interceptor checks the cc_audit_plan operation permission. Putting a scorecard
// on a plan also needs read access to that scorecard.
type PlanService struct {
	store store.PlanStore
}

func NewPlanService(s store.PlanStore) *PlanService {
	return &PlanService{store: s}
}

func (s *PlanService) Create(ctx context.Context, in *model.Plan) (*model.PlanView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	rbac, err := scorecardReadAccess(sess)
	if err != nil {
		return nil, err
	}

	in.CreatedBy = sess.UserID
	in.UpdatedBy = sess.UserID

	if err := in.Validate(); err != nil {
		return nil, err
	}

	if err := in.CheckEvaluators(); err != nil {
		return nil, err
	}

	return s.store.Create(ctx, sess.DomainID, in, rbac)
}

func (s *PlanService) Get(ctx context.Context, id int64, fields []string) (*model.PlanView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Get(ctx, sess.DomainID, id, fields)
}

func (s *PlanService) List(ctx context.Context, params *model.PlanSearch) ([]*model.PlanView, bool, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, false, err
	}

	return s.store.List(ctx, sess.DomainID, params)
}

// Update applies the mask fields of in to the current plan in.ID under one row lock. It refuses to clear the
// evaluators, but a plan that lost them all because they were deleted can still be edited.
func (s *PlanService) Update(ctx context.Context, in *model.Plan, mask []string) (*model.PlanView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	rbac, accessErr := scorecardReadAccess(sess)

	return s.store.Patch(ctx, sess.DomainID, in.ID, rbac, func(next *model.Plan) error {
		hadEvaluators := next.CheckEvaluators() == nil
		scorecardID := next.ScorecardID

		next.Merge(in, mask)
		next.UpdatedBy = sess.UserID

		if err := next.Validate(); err != nil {
			return err
		}

		if hadEvaluators {
			if err := next.CheckEvaluators(); err != nil {
				return err
			}
		}

		if next.ScorecardID != scorecardID {
			return accessErr
		}

		return nil
	})
}

// SetEnabled is the only way to enable or disable an existing plan. removePending also deletes its pending evaluations.
func (s *PlanService) SetEnabled(ctx context.Context, id int64, enabled, removePending bool) (*model.PlanView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.SetEnabled(ctx, sess.DomainID, id, sess.UserID, enabled, removePending)
}

func (s *PlanService) Delete(ctx context.Context, id int64) error {
	sess, err := session(ctx)
	if err != nil {
		return err
	}

	return s.store.Delete(ctx, sess.DomainID, id)
}

// scorecardReadAccess checks the read right on the scorecard class and returns the record filter to read one with, nil
// when the session may read them all.
func scorecardReadAccess(sess *auth.Session) (*store.RBAC, error) {
	if !sess.CanAccess(scorecardClass, auth.ActionRead) {
		return nil, errors.Wrap(auth.ErrPermission, errors.WithValue(auth.ValueClass, scorecardClass))
	}

	var rbac *store.RBAC
	if sess.RequiresRBAC(scorecardClass, auth.ActionRead) {
		rbac = &store.RBAC{Roles: sess.ACLRoles()}
	}

	return rbac, nil
}
