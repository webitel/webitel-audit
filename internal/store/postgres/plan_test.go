package postgres

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store/util"
)

func TestBuildPlanSearchDefaults(t *testing.T) {
	sql, args, err := buildPlanSearch(7, &model.PlanSearch{}, false, util.NewPaging(10, 2))
	require.NoError(t, err)

	assert.Contains(t, sql, "NULL::jsonb", "conditions are not read unless asked")
	assert.Contains(t, sql, "JOIN audit.scorecard sc ON sc.id = p.scorecard_id AND sc.domain_id = p.domain_id")
	assert.Contains(t, sql, "WHERE p.domain_id = $1")
	assert.Contains(t, sql, "ORDER BY p.created_at DESC, p.id")
	assert.Contains(t, sql, "LIMIT 11 OFFSET 10")
	assert.Equal(t, []any{int64(7)}, args)
}

func TestBuildPlanSearchFilters(t *testing.T) {
	yes := true
	sql, args, err := buildPlanSearch(1, &model.PlanSearch{
		Q: "50%_off*", IDs: []int64{3}, Types: []model.InteractionType{model.InteractionTypeChat},
		ScorecardIDs: []int64{4}, Enabled: &yes, Sort: "-scorecard,name",
	}, true, util.NewPaging(5, 1))
	require.NoError(t, err)

	for _, part := range []string{
		"p.conditions",
		"p.name ILIKE $2",
		"p.id = ANY($3::bigint[])",
		"p.types && $4::smallint[]",
		"p.scorecard_id = ANY($5::bigint[])",
		"p.enabled = $6",
		"ORDER BY sc.name DESC, p.name ASC, p.id",
	} {
		assert.Contains(t, sql, part)
	}

	assert.NotContains(t, sql, "NULL::jsonb")
	// Only `*` is a wildcard and nothing is added around the text.
	assert.Equal(t, `50\%\_off%`, args[1])
}

func TestBuildPlanSearchUnknownSort(t *testing.T) {
	_, _, err := buildPlanSearch(1, &model.PlanSearch{Sort: "evaluators"}, false, util.NewPaging(5, 1))
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
}

func TestParsePlanError(t *testing.T) {
	for constraint, id := range map[string]string{
		planScorecardFKConstraint: "audit.plan.scorecard_unknown",
		planUserFKConstraint:      "audit.plan.evaluator_unknown",
		planTeamFKConstraint:      "audit.plan.evaluator_unknown",
	} {
		pgErr := &pgconn.PgError{Code: "23503", ConstraintName: constraint}

		got := parsePlanError(pgErr)
		assert.Equal(t, codes.InvalidArgument, errors.Code(got), constraint)
		assert.Equal(t, id, errors.ID(got), constraint)
		assert.ErrorIs(t, got, pgErr, constraint)
	}

	dup := parsePlanError(&pgconn.PgError{Code: "23505", ConstraintName: planDuplicateNameConstraint})
	assert.Equal(t, codes.AlreadyExists, errors.Code(dup))
	assert.Equal(t, "audit.plan.name_exists", errors.ID(dup))

	other := parsePlanError(&pgconn.PgError{Code: "23503", ConstraintName: "plan_domain_id_fkey"})
	assert.Equal(t, "store.pg.foreign_key", errors.ID(other))
}

func TestIntervalDuration(t *testing.T) {
	assert.Nil(t, intervalDuration(pgtype.Interval{}), "NULL is no due date")

	got := intervalDuration(pgtype.Interval{Microseconds: (90 * time.Minute).Microseconds(), Valid: true})
	require.NotNil(t, got)
	assert.Equal(t, 90*time.Minute, *got)

	got = intervalDuration(pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Days: 2, Months: 1, Valid: true})
	require.NotNil(t, got)
	assert.Equal(t, (32*24+1)*time.Hour, *got, "a month counts 30 days")
}

func TestAddedIDs(t *testing.T) {
	assert.Empty(t, addedIDs([]int64{1, 2}, []int64{2, 1}))
	assert.Empty(t, addedIDs([]int64{1}, nil))
	assert.Equal(t, []int64{3, 4}, addedIDs([]int64{1, 2}, []int64{4, 1, 3, 4}))
	assert.Equal(t, []int64{5}, addedIDs(nil, []int64{5, 5}))
}
