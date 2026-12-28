package service

import (
	"context"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

// scorecardClass is the object class of ScorecardService; ratings and plans check its read right too.
const scorecardClass = "cc_audit_form"

var errNoSession = errors.Unauthenticated("no session in the request", errors.WithID("audit.session.missing"))

// ScorecardService applies the scorecard rules; the caller's domain and user always come from the session.
type ScorecardService struct {
	store store.ScorecardStore
}

func NewScorecardService(s store.ScorecardStore) *ScorecardService {
	return &ScorecardService{store: s}
}

func (s *ScorecardService) Create(ctx context.Context, in *model.Scorecard) (*model.ScorecardView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	in.CreatedBy = sess.UserID
	in.UpdatedBy = sess.UserID

	if err := normalize(in); err != nil {
		return nil, err
	}

	return s.store.Create(ctx, sess.DomainID, in)
}

func (s *ScorecardService) Read(ctx context.Context, id int32) (*model.ScorecardView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Read(ctx, sess.DomainID, id, rbac(ctx, sess))
}

func (s *ScorecardService) Search(ctx context.Context, params *model.ScorecardSearch) ([]*model.ScorecardView, bool, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, false, err
	}

	return s.store.Search(ctx, sess.DomainID, params, rbac(ctx, sess))
}

// Update applies the mask fields of in to the current scorecard in.ID under one row lock.
func (s *ScorecardService) Update(ctx context.Context, in *model.Scorecard, mask []string) (*model.ScorecardView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Patch(ctx, sess.DomainID, in.ID, rbac(ctx, sess), func(next *model.Scorecard, editable bool) error {
		base := next.Clone()
		base.Normalize()

		next.Merge(in, mask)
		next.UpdatedBy = sess.UserID

		if err := normalize(next); err != nil {
			return err
		}

		if !editable && !base.StructureEqual(next) {
			return model.ErrNotEditable
		}

		return nil
	})
}

func (s *ScorecardService) Delete(ctx context.Context, id int32) error {
	sess, err := session(ctx)
	if err != nil {
		return err
	}

	return s.store.Delete(ctx, sess.DomainID, id, rbac(ctx, sess))
}

func normalize(in *model.Scorecard) error {
	in.Normalize()

	return in.Validate()
}

func session(ctx context.Context) (*auth.Session, error) {
	// A session without a user cannot be recorded as created_by/updated_by.
	sess, ok := auth.SessionFromContext(ctx)
	if !ok || sess.UserID == 0 {
		return nil, errNoSession
	}

	return sess, nil
}

// rbac limits the call to the caller's ACL roles unless the session holds the class-wide permission.
func rbac(ctx context.Context, sess *auth.Session) *store.RBAC {
	if !auth.RequiresRBAC(ctx) {
		return nil
	}

	return &store.RBAC{Roles: sess.ACLRoles()}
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
