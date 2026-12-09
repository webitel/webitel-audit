package store

//go:generate go tool mockgen -source=rating.go -destination=../../gen/mocks/rating_store_mock.go -package=mocks

import (
	"context"

	"github.com/google/uuid"

	"github.com/webitel/webitel-audit/internal/model"
)

// AuthorFilter limits ratings to the caller's own or those the caller's roles may access; nil means no object-level check.
type AuthorFilter struct {
	UserID int64
	Roles  []int64
}

type RatingStore interface {
	Create(ctx context.Context, domainID int64, in *model.Rating) (*model.RatingView, error)
	Read(ctx context.Context, domainID, id int64, author *AuthorFilter) (*model.RatingView, error)
	Search(ctx context.Context, domainID int64, params *model.RatingSearch, author *AuthorFilter) ([]*model.RatingView, bool, error)
	Update(
		ctx context.Context, domainID, id int64, author *AuthorFilter, mutate func(r *model.Rating) error,
	) (*model.RatingView, error)
	Delete(ctx context.Context, domainID, id int64, author *AuthorFilter) (*model.RatingView, error)
	CallOwner(ctx context.Context, domainID int64, callID uuid.UUID) (model.InteractionOwner, error)
	ChatOwner(ctx context.Context, domainID int64, periodID uuid.UUID) (model.InteractionOwner, error)
}
