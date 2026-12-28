package store

//go:generate go tool mockgen -source=plan.go -destination=../../gen/mocks/plan_store_mock.go -package=mocks

import (
	"context"

	"github.com/webitel/webitel-audit/internal/model"
)

type PlanStore interface {
	Create(ctx context.Context, domainID int64, in *model.Plan, rbac *RBAC) (*model.PlanView, error)
	Get(ctx context.Context, domainID, id int64, fields []string) (*model.PlanView, error)
	List(ctx context.Context, domainID int64, params *model.PlanSearch) ([]*model.PlanView, bool, error)
	Patch(ctx context.Context, domainID, id int64, rbac *RBAC, mutate func(p *model.Plan) error) (*model.PlanView, error)
	SetEnabled(ctx context.Context, domainID, id, userID int64, enabled, removePending bool) (*model.PlanView, error)
	Delete(ctx context.Context, domainID, id int64) error
}
