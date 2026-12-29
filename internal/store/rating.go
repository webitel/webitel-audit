package store

//go:generate go tool mockgen -source=rating.go -destination=../../gen/mocks/rating_store_mock.go -package=mocks

import (
	"context"

	"github.com/webitel/webitel-audit/internal/model"
)

// AuthorFilter limits ratings to the caller's own or those the caller's roles may access; nil means no object-level check.
type AuthorFilter struct {
	UserID int64
	Roles  []int64
}

type RatingStore interface {
	// Create checks the read access of rbac to the scorecard of the rating.
	Create(ctx context.Context, domainID int64, in *model.Rating, rbac *RBAC) (*model.RatingView, error)
	Get(ctx context.Context, domainID, id int64, fields []string, author *AuthorFilter) (*model.RatingView, error)
	List(ctx context.Context, domainID int64, params *model.RatingSearch, author *AuthorFilter) ([]*model.RatingView, bool, error)
	Update(
		ctx context.Context, domainID, id int64, author *AuthorFilter, mutate func(r *model.Rating) error,
	) (*model.RatingView, error)
	Delete(ctx context.Context, domainID, id int64, author *AuthorFilter) (*model.RatingView, error)
}
