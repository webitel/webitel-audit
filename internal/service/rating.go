package service

import (
	"context"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
)

var errOwnInteraction = errors.New("you cannot rate an interaction you handled",
	errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.rating.own_interaction"))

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

	var owner model.InteractionOwner

	//exhaustive:ignore
	switch in.InteractionType {
	case model.InteractionTypeCall:
		owner, err = s.store.CallOwner(ctx, sess.DomainID, in.InteractionID)
	case model.InteractionTypeChat:
		owner, err = s.store.ChatOwner(ctx, sess.DomainID, in.InteractionID)
	default:
		err = model.ErrInteractionType
	}

	if err != nil {
		return nil, err
	}

	if owner.UserID == sess.UserID {
		return nil, errOwnInteraction
	}

	in.InteractionParentID = owner.ParentID
	in.InteractionCreatedAt = owner.CreatedAt
	in.RatedUserID = owner.UserID
	in.CreatedBy = sess.UserID
	in.UpdatedBy = sess.UserID

	return s.store.Create(ctx, sess.DomainID, in)
}

func (s *RatingService) Read(ctx context.Context, id int64) (*model.RatingView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Read(ctx, sess.DomainID, id, authorFilter(ctx, sess))
}

func (s *RatingService) Search(ctx context.Context, params *model.RatingSearch) ([]*model.RatingView, bool, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, false, err
	}

	return s.store.Search(ctx, sess.DomainID, params, authorFilter(ctx, sess))
}

func (s *RatingService) Update(ctx context.Context, id int64, in *model.Rating, mask []string) (*model.RatingView, error) {
	sess, err := session(ctx)
	if err != nil {
		return nil, err
	}

	return s.store.Update(ctx, sess.DomainID, id, authorFilter(ctx, sess), func(r *model.Rating) error {
		r.Merge(in, mask, sess.UserID, s.now())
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
