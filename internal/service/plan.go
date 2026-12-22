package service

import (
	"context"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

// PlanService applies the plan rules; the caller's domain and user always come from the session.
// Plans have no record ACL: the auth interceptor checks the cc_audit_plan operation permission.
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

	in.CreatedBy = sess.UserID
	in.UpdatedBy = sess.UserID

	if err := normalizePlan(in); err != nil {
		return nil, err
	}

	return s.store.Create(ctx, sess.DomainID, in)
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

// Update applies the mask fields of in to the current plan in.ID under one row lock.
func (s *PlanService) Update(ctx context.Context, in *model.Plan, mask []string) (*model.PlanView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Patch(ctx, sess.DomainID, in.ID, func(next *model.Plan) error {
		next.Merge(in, mask)
		next.UpdatedBy = sess.UserID

		return normalizePlan(next)
	})
}

func (s *PlanService) Delete(ctx context.Context, id int64) error {
	sess, err := session(ctx)
	if err != nil {
		return err
	}

	return s.store.Delete(ctx, sess.DomainID, id)
}

func normalizePlan(in *model.Plan) error {
	in.Normalize()

	return in.Validate()
}
