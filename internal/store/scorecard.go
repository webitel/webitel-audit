package store

//go:generate go tool mockgen -source=scorecard.go -destination=../../gen/mocks/scorecard_store_mock.go -package=mocks

import (
	"context"

	"github.com/webitel/webitel-audit/internal/model"
)

// Object access bits of an ACL row; the same values as engine auth_manager.PermissionAccess.
const (
	AccessDelete = 1
	AccessUpdate = 2
	AccessRead   = 4
	AccessCreate = 8
)

// RBAC limits a call to scorecards on which the caller's roles hold the method's own access bit (scorecard_acl); nil means no object-level check.
type RBAC struct {
	Roles []int64
}

type ScorecardStore interface {
	Create(ctx context.Context, domainID int64, in *model.Scorecard) (*model.ScorecardView, error)
	Read(ctx context.Context, domainID int64, id int32, rbac *RBAC) (*model.ScorecardView, error)
	Search(ctx context.Context, domainID int64, params *model.ScorecardSearch, rbac *RBAC) ([]*model.ScorecardView, bool, error)
	Patch(
		ctx context.Context, domainID int64, id int32, rbac *RBAC, mutate func(sc *model.Scorecard, editable bool) error,
	) (*model.ScorecardView, error)
	Delete(ctx context.Context, domainID int64, id int32, rbac *RBAC) error
}
