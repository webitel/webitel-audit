package store

//go:generate go tool mockgen -source=plan.go -destination=../../gen/mocks/plan_store_mock.go -package=mocks

import (
	"context"

	"github.com/webitel/webitel-audit/internal/model"
)

type PlanStore interface {
	Create(ctx context.Context, domainID int64, in *model.Plan) (*model.PlanView, error)
	Read(ctx context.Context, domainID int64, id int32) (*model.PlanView, error)
	Search(ctx context.Context, domainID int64, params *model.PlanSearch) ([]*model.PlanView, bool, error)
	Patch(ctx context.Context, domainID int64, id int32, mutate func(p *model.Plan) error) (*model.PlanView, error)
	Delete(ctx context.Context, domainID int64, id int32) error
}
