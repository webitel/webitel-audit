package service

import (
	"context"
	"time"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

// scorecardClass is the object class of ScorecardService, whose read right Create checks on the scorecard.
const scorecardClass = "cc_audit_form"

type RatingService struct {
	store store.RatingStore
	now   func() time.Time
}

func NewRatingService(s store.RatingStore) *RatingService {
	return &RatingService{store: s, now: time.Now}
}

func (s *RatingService) Create(ctx context.Context, in *model.Rating) (*model.RatingView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	if !sess.CanAccess(scorecardClass, auth.ActionRead) {
		return nil, errors.Wrap(auth.ErrPermission, errors.WithValue(auth.ValueClass, scorecardClass))
	}

	var rbac *store.RBAC
	if sess.RequiresRBAC(scorecardClass, auth.ActionRead) {
		rbac = &store.RBAC{Roles: sess.ACLRoles()}
	}

	in.CreatedBy = sess.UserID
	in.UpdatedBy = sess.UserID

	return s.store.Create(ctx, sess.DomainID, in, rbac)
}

func (s *RatingService) Get(ctx context.Context, id int64, fields []string) (*model.RatingView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Get(ctx, sess.DomainID, id, fields, authorFilter(ctx, sess))
}

func (s *RatingService) List(ctx context.Context, params *model.RatingSearch) ([]*model.RatingView, bool, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, false, err
	}

	return s.store.List(ctx, sess.DomainID, params, authorFilter(ctx, sess))
}

func (s *RatingService) Update(ctx context.Context, id int64, in *model.Rating, mask []string) (*model.RatingView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Update(ctx, sess.DomainID, id, authorFilter(ctx, sess), func(r *model.Rating) error {
		if err := r.Merge(in, mask, sess.UserID, s.now()); err != nil {
			return err
		}

		r.UpdatedBy = sess.UserID

		return nil
	})
}

func (s *RatingService) Delete(ctx context.Context, id int64) (*model.RatingView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Delete(ctx, sess.DomainID, id, authorFilter(ctx, sess))
}

func authorFilter(ctx context.Context, sess *auth.Session) *store.AuthorFilter {
	if !auth.RequiresRBAC(ctx) {
		return nil
	}

	return &store.AuthorFilter{UserID: sess.UserID, Roles: sess.ACLRoles()}
}
