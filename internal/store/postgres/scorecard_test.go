package postgres

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
	"github.com/webitel/webitel-audit/internal/store/util"
)

func TestBuildSearchDefaults(t *testing.T) {
	sql, args, err := buildSearch(7, &model.ScorecardSearch{}, nil, util.NewPaging(10, 2))
	require.NoError(t, err)

	assert.Contains(t, sql, "WHERE s.domain_id = $1")
	assert.Contains(t, sql, "ORDER BY s.created_at DESC, s.id")
	assert.Contains(t, sql, "LIMIT 11 OFFSET 10")
	assert.NotContains(t, sql, "scorecard_acl")
	assert.Equal(t, []any{int64(7)}, args)
}

func TestBuildSearchFilters(t *testing.T) {
	yes := true
	sql, args, err := buildSearch(1, &model.ScorecardSearch{
		Q: "50%_off*", IDs: []int64{3}, TeamIDs: []int64{4}, Enabled: &yes, Editable: &yes,
		Types: []model.InteractionType{model.InteractionTypeChat}, Sort: "+name",
	}, &store.RBAC{Roles: []int64{9}}, util.NewPaging(5, 1))
	require.NoError(t, err)

	for _, part := range []string{
		"a.subject = ANY($2::bigint[]) AND a.access & $3::int = $4::int",
		"(s.name ILIKE $5 OR EXISTS (SELECT 1 FROM audit.scorecard_criterion c",
		"c.text ILIKE $6))",
		"s.id = ANY($7::bigint[])",
		"st.team_id = ANY($8::bigint[])",
		"s.enabled = $9", "s.editable = $10",
		"s.types && $11::smallint[]",
		"ORDER BY s.name ASC, s.id",
	} {
		assert.Contains(t, sql, part)
	}

	assert.Equal(t, store.AccessRead, args[2], "search checks the read bit")
	// Only `*` is a wildcard and nothing is added around the text.
	assert.Equal(t, `50\%\_off%`, args[4])
	assert.Equal(t, args[4], args[5], "q matches the criterion text the same way")
	assert.NotContains(t, sql, "description ILIKE", "q does not search the description")
}

func TestBuildSearchAgentFilter(t *testing.T) {
	sql, args, err := buildSearch(1, &model.ScorecardSearch{UserID: 42}, nil, util.NewPaging(5, 1))
	require.NoError(t, err)

	assert.Contains(t, sql, "(NOT EXISTS (SELECT 1 FROM audit.scorecard_team st")
	assert.NotContains(t, sql, "cc_team", "the team FK keeps only existing teams, no join needed")
	assert.Contains(t, sql, "ORDER BY CASE WHEN EXISTS")
	assert.Contains(t, sql, "THEN 0 ELSE 1 END, s.name, s.id")
	assert.Equal(t, []any{int64(1), int64(42), int64(42)}, args)

	sql, _, err = buildSearch(1, &model.ScorecardSearch{UserID: 42, Sort: "-id"}, nil, util.NewPaging(5, 1))
	require.NoError(t, err)
	assert.Contains(t, sql, "ORDER BY s.id DESC, s.id")
	assert.Contains(t, sql, "NOT EXISTS")
}

func TestBuildSearchUnknownSort(t *testing.T) {
	_, _, err := buildSearch(1, &model.ScorecardSearch{Sort: "questions"}, nil, util.NewPaging(5, 1))
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
}

func TestParseScorecardErrorTeamFK(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23503", ConstraintName: scorecardTeamFKConstraint}

	got := parseScorecardError(pgErr)
	assert.Equal(t, codes.InvalidArgument, errors.Code(got))
	assert.Equal(t, "audit.scorecard.team_unknown", errors.ID(got))
	assert.ErrorIs(t, got, pgErr)

	other := parseScorecardError(&pgconn.PgError{Code: "23503", ConstraintName: "scorecard_acl_object_fk"})
	assert.Equal(t, "store.pg.foreign_key", errors.ID(other))
}

func TestParseScorecardErrorPlanFK(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23503", ConstraintName: planScorecardFKConstraint}

	got := parseScorecardError(pgErr)
	assert.Equal(t, codes.FailedPrecondition, errors.Code(got))
	assert.Equal(t, "audit.scorecard.used_by_plan", errors.ID(got))
	assert.ErrorIs(t, got, pgErr)
}

func TestSameIDs(t *testing.T) {
	assert.True(t, sameIDs(nil, []int64{}))
	assert.True(t, sameIDs([]int64{3, 1}, []int64{1, 3}), "order does not matter")
	assert.True(t, sameIDs([]int64{1, 1}, []int64{1}), "duplicates do not matter")
	assert.False(t, sameIDs([]int64{1}, []int64{1, 2}))
	assert.False(t, sameIDs([]int64{1}, nil))
}
