//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/infra/pgw"
	"github.com/webitel/webitel-go-kit/infra/webitel/auth"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/service"
	"github.com/webitel/webitel-audit/internal/store"
	"github.com/webitel/webitel-audit/migrations"
)

// ownerAccess is every access bit: the owner of a new form gets it.
const ownerAccess = 255

// Stubs of the shared Webitel tables the audit migrations and queries read; only the columns used.
const bootstrapSQL = `
CREATE SCHEMA IF NOT EXISTS directory;
CREATE SCHEMA IF NOT EXISTS call_center;
CREATE TABLE IF NOT EXISTS directory.wbt_domain (dc bigint PRIMARY KEY, name text);
CREATE TABLE IF NOT EXISTS directory.wbt_auth (id bigint PRIMARY KEY, dc bigint NOT NULL, name text, can_login boolean NOT NULL DEFAULT false, UNIQUE (id, dc));
CREATE TABLE IF NOT EXISTS directory.wbt_user (id bigint PRIMARY KEY, dc bigint NOT NULL, name text, username text, deleted_at timestamptz);
CREATE TABLE IF NOT EXISTS directory.wbt_class (id bigint PRIMARY KEY, dc bigint NOT NULL, name text NOT NULL);
CREATE TABLE IF NOT EXISTS directory.wbt_default_acl (object bigint, grantor bigint, subject bigint, access smallint);
CREATE TABLE IF NOT EXISTS directory.wbt_auth_member (member_id bigint, role_id bigint);
CREATE TABLE IF NOT EXISTS call_center.cc_team (id bigint PRIMARY KEY, domain_id bigint NOT NULL, name varchar NOT NULL);
CREATE TABLE IF NOT EXISTS call_center.cc_agent (user_id bigint, team_id bigint, domain_id bigint);
`

var testPM *pgw.PoolManager

// TestMain uses POSTGRES_DSN (a disposable database: the tests create schemas and rows) or starts
// a testcontainers postgres.
func TestMain(m *testing.M) {
	os.Exit(runIntegration(m))
}

func runIntegration(m *testing.M) int {
	ctx := context.Background()

	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		container, err := tcpostgres.Run(ctx, "postgres:16-alpine", tcpostgres.BasicWaitStrategies())
		if err != nil {
			fmt.Fprintln(os.Stderr, "start postgres container:", err)

			return 1
		}

		defer func() { _ = testcontainers.TerminateContainer(container) }()

		dsn = container.MustConnectionString(ctx, "sslmode=disable")
	}

	if err := migrate(ctx, dsn); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)

		return 1
	}

	// The concurrency tests hold up to 6 connections at once; the pgx default is max(4, NumCPU).
	pm, err := pgw.NewPoolManager(ctx, pgw.WithPrimaryConfig(pgw.PrimaryConfig{DSN: dsn, MaxConns: 10}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "pool:", err)

		return 1
	}
	defer pm.Close()

	testPM = pm

	return m.Run()
}

func migrate(ctx context.Context, dsn string) error {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return err
	}

	db := stdlib.OpenDB(*cfg.ConnConfig)
	defer func() { _ = db.Close() }()

	if _, err := db.ExecContext(ctx, bootstrapSQL); err != nil {
		return err
	}

	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.EmbedMigrations,
		goose.WithTableName(migrations.VersionTable))
	if err != nil {
		return err
	}

	_, err = provider.Up(ctx)

	return err
}

// The tests share one database and isolate themselves by domain, and waitForLockWaiters counts lock waits of the
// whole database, so they must not call t.Parallel.
//
// fixture is a fresh domain: an owner user, another user (an agent of teamB), a role with the
// default read access to forms created by the owner, and two teams.
type fixture struct {
	dc, owner, other, role int64
	teamA, teamB           int64
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	ctx := t.Context()
	db, err := testPM.Primary()
	require.NoError(t, err)

	var dc int64
	require.NoError(t, db.QueryRow(ctx, `SELECT coalesce(max(dc), 0) + 1 FROM directory.wbt_domain`).Scan(&dc))

	base := dc * 1000
	f := fixture{dc: dc, owner: base + 1, other: base + 2, role: base + 3, teamA: base + 1, teamB: base + 2}

	// A multi-statement text takes no parameters, so the generated ids are inlined.
	_, err = db.Exec(ctx, fmt.Sprintf(`
		INSERT INTO directory.wbt_domain (dc, name) VALUES (%[1]d, 'd%[1]d');
		INSERT INTO directory.wbt_auth (id, dc, name) VALUES (%[2]d, %[1]d, 'owner'), (%[3]d, %[1]d, 'other'), (%[4]d, %[1]d, 'role');
		INSERT INTO directory.wbt_user (id, dc, name, username) VALUES (%[2]d, %[1]d, 'Owner', 'owner'), (%[3]d, %[1]d, NULL, 'other');
		INSERT INTO directory.wbt_class (id, dc, name) VALUES (%[2]d, %[1]d, 'cc_audit_form');
		INSERT INTO directory.wbt_default_acl (object, grantor, subject, access) VALUES (%[2]d, %[2]d, %[4]d, %[7]d);
		INSERT INTO call_center.cc_team (id, domain_id, name) VALUES (%[5]d, %[1]d, 'Alpha'), (%[6]d, %[1]d, 'Beta');
		INSERT INTO call_center.cc_agent (user_id, team_id, domain_id) VALUES (%[3]d, %[6]d, %[1]d);`,
		f.dc, f.owner, f.other, f.role, f.teamA, f.teamB, store.AccessRead))

	require.NoError(t, err)

	return f
}

func newStore() *ScorecardStore { return NewScorecardStore(testPM) }

// sample is a valid form: one group with a Score criterion, then a loose Choice criterion.
func sample(f fixture, name string) *model.Scorecard {
	threshold := int16(2)
	s := &model.Scorecard{
		Name: name, Description: "desc", Enabled: true,
		Types:     []model.InteractionType{model.InteractionTypeCall},
		TeamIDs:   []int64{f.teamA},
		CreatedBy: f.owner, UpdatedBy: f.owner,
		Items: []model.Item{
			{Group: &model.Group{Name: "Greeting", Criteria: []model.Criterion{{
				Type: model.CriterionTypeScore, Text: "Said hello", Required: true, Min: 0, Max: 5, Weight: 1.5,
				CommentRequired: true, CommentThreshold: &threshold, Description: "how",
			}}}},
			{Criterion: &model.Criterion{Type: model.CriterionTypeChoice, Text: "Tone", Weight: 1, Options: []model.Option{
				{Name: "Good", Score: 2}, {Name: "Bad", Score: -1, CommentRequired: true},
			}}},
		},
	}
	s.Normalize()

	return s
}

// crit is the i-th criterion of s in display order.
func crit(s interface{ Criteria() []*model.Criterion }, i int) *model.Criterion {
	return s.Criteria()[i]
}

// groupOf is the group of the first item of s (sample puts it there).
func groupOf(s *model.Scorecard) *model.Group { return s.Items[0].Group }

func countRows(t *testing.T, table string, scorecardID int32) int {
	t.Helper()

	db, err := testPM.Primary()
	require.NoError(t, err)

	var n int
	require.NoError(t, db.QueryRow(t.Context(),
		`SELECT count(*) FROM `+table+` WHERE scorecard_id = $1`, scorecardID).Scan(&n))

	return n
}

func create(t *testing.T, f fixture, name string) *model.ScorecardView {
	t.Helper()

	in := sample(f, name)
	require.NoError(t, in.Validate())

	out, err := newStore().Create(t.Context(), f.dc, in)
	require.NoError(t, err)

	return out
}

// update replaces the whole form as UpdateScorecard does: a Patch whose mutate swaps in the payload.
func update(ctx context.Context, s *ScorecardStore, dc int64, in *model.Scorecard, rbac *store.RBAC) (*model.ScorecardView, error) {
	return s.Patch(ctx, dc, in.ID, rbac, func(sc *model.Scorecard, _ bool) error {
		*sc = *in

		return nil
	})
}

// asOwner is the context of a call by the form owner of f, as the auth interceptor leaves it.
func asOwner(f fixture) context.Context {
	return auth.ContextWithSession(context.Background(), &auth.Session{DomainID: f.dc, UserID: f.owner})
}

// searchNames returns the names Search finds, in its order.
func searchNames(t *testing.T, s *ScorecardStore, dc int64, p model.ScorecardSearch) []string {
	t.Helper()

	items, _, err := s.Search(t.Context(), dc, &p, nil)
	require.NoError(t, err)

	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Name)
	}

	return out
}

func TestScorecardCreateReadRoundTrip(t *testing.T) {
	f := newFixture(t)
	in := sample(f, "Round trip")

	out, err := newStore().Create(t.Context(), f.dc, in)
	require.NoError(t, err)

	got, err := newStore().Read(t.Context(), f.dc, out.ID, nil)
	require.NoError(t, err)

	assert.Equal(t, "Round trip", got.Name)
	assert.True(t, got.Editable)
	assert.Equal(t, &model.Lookup{ID: f.owner, Name: "Owner"}, got.Creator)
	assert.Equal(t, []model.Lookup{{ID: f.teamA, Name: "Alpha"}}, got.Teams)
	assert.Equal(t, []int64{f.teamA}, got.TeamIDs)
	assert.Equal(t, in.Items, got.Items)
	assert.True(t, in.StructureEqual(&got.Scorecard))
}

func TestScorecardCreateACL(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "ACL")

	db, err := testPM.Primary()
	require.NoError(t, err)

	rows, err := db.Query(t.Context(),
		`SELECT subject, access FROM audit.scorecard_acl WHERE object = $1 ORDER BY subject`, out.ID)
	require.NoError(t, err)

	got := map[int64]int16{}

	for rows.Next() {
		var (
			subject int64
			access  int16
		)

		require.NoError(t, rows.Scan(&subject, &access))
		got[subject] = access
	}

	require.NoError(t, rows.Err())
	// Owner gets full access; the role gets its default read access of the cc_audit_form class.
	assert.Equal(t, map[int64]int16{f.owner: ownerAccess, f.role: store.AccessRead}, got)
}

func TestScorecardCreateUnknownTeam(t *testing.T) {
	f := newFixture(t)
	g := newFixture(t)
	in := sample(f, "Foreign team")
	in.TeamIDs = []int64{g.teamA}

	_, err := newStore().Create(t.Context(), f.dc, in)
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	assert.Equal(t, "audit.scorecard.team_unknown", errors.ID(err))
}

func TestScorecardDuplicateName(t *testing.T) {
	f := newFixture(t)
	create(t, f, "Twice")

	_, err := newStore().Create(t.Context(), f.dc, sample(f, "Twice"))
	assert.Equal(t, codes.AlreadyExists, errors.Code(err))
	assert.Equal(t, "audit.scorecard.name_exists", errors.ID(err))
}

func TestScorecardDomainIsolation(t *testing.T) {
	f := newFixture(t)
	g := newFixture(t)
	out := create(t, f, "Isolated")
	s := newStore()
	ctx := t.Context()

	_, err := s.Read(ctx, g.dc, out.ID, nil)
	assert.Equal(t, codes.NotFound, errors.Code(err))

	upd := sample(g, "Hijack")
	upd.ID = out.ID
	upd.TeamIDs = nil
	_, err = update(ctx, s, g.dc, upd, nil)
	assert.Equal(t, codes.NotFound, errors.Code(err))

	err = s.Delete(ctx, g.dc, out.ID, nil)
	assert.Equal(t, codes.NotFound, errors.Code(err))

	items, _, err := s.Search(ctx, g.dc, &model.ScorecardSearch{}, nil)
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestScorecardRBAC(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "RBAC")
	s := newStore()
	ctx := t.Context()

	_, err := s.Read(ctx, f.dc, out.ID, &store.RBAC{Roles: []int64{f.role}})
	require.NoError(t, err)

	_, err = s.Read(ctx, f.dc, out.ID, &store.RBAC{Roles: []int64{f.other}})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	// The role has read only: update and delete are hidden.
	upd := sample(f, "RBAC")
	upd.ID = out.ID
	_, err = update(ctx, s, f.dc, upd, &store.RBAC{Roles: []int64{f.role}})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	err = s.Delete(ctx, f.dc, out.ID, &store.RBAC{Roles: []int64{f.role}})
	assert.Equal(t, codes.NotFound, errors.Code(err))

	items, _, err := s.Search(ctx, f.dc, &model.ScorecardSearch{}, &store.RBAC{Roles: []int64{f.other}})
	require.NoError(t, err)
	assert.Empty(t, items)

	items, _, err = s.Search(ctx, f.dc, &model.ScorecardSearch{}, &store.RBAC{Roles: []int64{f.owner}})
	require.NoError(t, err)
	assert.Len(t, items, 1)
}

func TestScorecardSearch(t *testing.T) {
	f := newFixture(t)
	s := newStore()
	ctx := t.Context()

	a := sample(f, "Alpha form")
	a.TeamIDs = []int64{f.teamA}
	a.Types = []model.InteractionType{model.InteractionTypeCall}
	b := sample(f, "Beta form")
	b.Description = "100% off"
	crit(b, 0).Text = "100% polite"
	b.TeamIDs = []int64{f.teamB}
	b.Types = []model.InteractionType{model.InteractionTypeChat, model.InteractionTypeEmail}
	b.Enabled = false
	crit(b, 1).Text = "Farewell"
	c := sample(f, "Common form")
	c.TeamIDs = nil

	ids := map[string]int32{}

	for _, in := range []*model.Scorecard{a, b, c} {
		out, err := s.Create(ctx, f.dc, in)
		require.NoError(t, err)

		ids[in.Name] = out.ID
	}

	db, err := testPM.Primary()
	require.NoError(t, err)

	_, err = db.Exec(ctx, `UPDATE audit.scorecard SET editable = false WHERE id = $1`, ids["Common form"])
	require.NoError(t, err)

	no := false

	// Default order: newest first.
	filters := []struct {
		name   string
		search model.ScorecardSearch
		want   []string
	}{
		{"default order", model.ScorecardSearch{}, []string{"Common form", "Beta form", "Alpha form"}},
		{"q with literal percent", model.ScorecardSearch{Q: "100%*"}, []string{"Beta form"}},
		{"ids", model.ScorecardSearch{IDs: []int64{int64(ids["Common form"])}}, []string{"Common form"}},
		{"id above the int range", model.ScorecardSearch{IDs: []int64{1 << 40}}, []string{}},
		{"team", model.ScorecardSearch{TeamIDs: []int64{f.teamB}}, []string{"Beta form"}},
		{"disabled", model.ScorecardSearch{Enabled: &no}, []string{"Beta form"}},
		{"not editable", model.ScorecardSearch{Editable: &no}, []string{"Common form"}},
		// q matches the form name or the criterion text.
		{"q matches criterion text", model.ScorecardSearch{Q: "farew*"}, []string{"Beta form"}},
		{"q skips the description", model.ScorecardSearch{Q: "desc"}, []string{}},
		{"sort by name", model.ScorecardSearch{Sort: "+name"}, []string{"Alpha form", "Beta form", "Common form"}},
		// The interaction type filter matches any of the chosen types.
		{"any interaction type", model.ScorecardSearch{
			Types: []model.InteractionType{model.InteractionTypeCall, model.InteractionTypeEmail},
		}, []string{"Common form", "Beta form", "Alpha form"}},
		{"one interaction type", model.ScorecardSearch{
			Types: []model.InteractionType{model.InteractionTypeChat},
		}, []string{"Beta form"}},
		// Forms of the agent's teams first, then forms without teams; other teams' forms are hidden.
		{"agent filter", model.ScorecardSearch{UserID: f.other}, []string{"Beta form", "Common form"}},
		{"agent filter of a user without teams", model.ScorecardSearch{UserID: f.owner}, []string{"Common form"}},
	}

	for _, tc := range filters {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, searchNames(t, s, f.dc, tc.search))
		})
	}

	t.Run("pagination", func(t *testing.T) {
		page, next, err := s.Search(ctx, f.dc, &model.ScorecardSearch{Size: 2, Page: 1}, nil)
		require.NoError(t, err)
		assert.Len(t, page, 2)
		assert.True(t, next)

		page, next, err = s.Search(ctx, f.dc, &model.ScorecardSearch{Size: 2, Page: 2}, nil)
		require.NoError(t, err)
		assert.Len(t, page, 1)
		assert.False(t, next)
	})

	t.Run("fields", func(t *testing.T) {
		// Default fields leave the children out; asking for them loads them.
		page, _, err := s.Search(ctx, f.dc, &model.ScorecardSearch{IDs: []int64{int64(ids["Alpha form"])}}, nil)
		require.NoError(t, err)
		require.Len(t, page, 1)
		assert.Empty(t, page[0].Items)
		assert.Len(t, page[0].Teams, 1)

		page, _, err = s.Search(ctx, f.dc, &model.ScorecardSearch{IDs: []int64{int64(ids["Alpha form"])}, Fields: []string{"items"}}, nil)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Len(t, page[0].Items, 2)
		assert.Len(t, page[0].Criteria(), 2)
		assert.Len(t, crit(page[0], 1).Options, 2)
		assert.NotNil(t, page[0].Items[0].Group)
		assert.Empty(t, page[0].Teams)

		for _, old := range []string{"criteria", "groups", "archive", "interaction_type"} {
			_, _, err = s.Search(ctx, f.dc, &model.ScorecardSearch{Fields: []string{old}}, nil)
			assert.Equal(t, codes.InvalidArgument, errors.Code(err), old)
		}

		_, _, err = s.Search(ctx, f.dc, &model.ScorecardSearch{Fields: []string{"bogus"}}, nil)
		assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	})
}

// `*` is the only wildcard, ILIKE, no implicit %…%.
func TestScorecardSearchWildcard(t *testing.T) {
	f := newFixture(t)
	s := newStore()
	ctx := t.Context()

	for _, name := range []string{"test", "Testing form", "Latest", "Other", "te%st", "te_st"} {
		in := sample(f, name)
		in.Description = ""
		crit(in, 0).Text = "Q " + name
		_, err := s.Create(ctx, f.dc, in)
		require.NoError(t, err)
	}

	// Sorted here, not by the database collation.
	names := func(p model.ScorecardSearch) []string {
		return slices.Sorted(slices.Values(searchNames(t, s, f.dc, p)))
	}

	assert.Equal(t, []string{"Testing form", "te%st", "te_st", "test"}, names(model.ScorecardSearch{Q: "te*"}),
		"prefix, case-insensitive")
	assert.Equal(t, []string{"Latest", "Testing form", "te%st", "te_st", "test"}, names(model.ScorecardSearch{Q: "*st*"}),
		"contains")
	assert.Equal(t, []string{"test"}, names(model.ScorecardSearch{Q: "TEST"}), "no wildcard: the whole name")
	assert.Equal(t, []string{"te%st"}, names(model.ScorecardSearch{Q: "te%st"}), "a typed % is literal")
	assert.Equal(t, []string{"te_st"}, names(model.ScorecardSearch{Q: "te_*"}), "a typed _ is literal")
	assert.Len(t, names(model.ScorecardSearch{}), 6, "empty q does not filter")
	assert.Equal(t, []string{"Latest"}, names(model.ScorecardSearch{Q: "q *latest"}), "the criterion text takes the same pattern")
	assert.Empty(t, names(model.ScorecardSearch{Q: "atest"}), "no wildcard: neither name nor text is a substring match")
}

// The frontend list call: duplicated id, no teams or criteria, an empty sort.
func TestScorecardSearchFrontendFields(t *testing.T) {
	f := newFixture(t)
	s := newStore()
	ctx := t.Context()

	older := create(t, f, "Older")
	newer := create(t, f, "Newer")

	items, next, err := s.Search(ctx, f.dc, &model.ScorecardSearch{
		Page: 1, Size: 10, Sort: "",
		Fields: []string{
			"id", "editable", "id", "name", "description", "created_at", "created_by", "updated_at", "updated_by", "enabled",
		},
	}, nil)
	require.NoError(t, err)
	assert.False(t, next)
	require.Len(t, items, 2)
	assert.Equal(t, []int32{newer.ID, older.ID}, []int32{items[0].ID, items[1].ID}, "default order: newest first")

	for _, it := range items {
		assert.NotEmpty(t, it.Name)
		assert.True(t, it.Editable)
		assert.Equal(t, f.owner, it.CreatedBy)
		assert.Empty(t, it.Teams, "teams not asked")
		assert.Empty(t, it.TeamIDs)
		assert.Empty(t, it.Items)
	}
}

func TestScorecardUpdateReplacesChildren(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Update")
	s := newStore()
	ctx := t.Context()

	upd := out.Scorecard
	upd.Name = "Updated"
	upd.UpdatedBy = f.other
	upd.TeamIDs = []int64{f.teamB}
	// Deleting a group keeps its criteria in the form without a group: the client moves them out of the group it
	// drops.
	moved := *crit(out, 0)
	upd.Items = []model.Item{{Criterion: &moved}, {Criterion: &model.Criterion{Type: model.CriterionTypeYes, Text: "New"}}}
	upd.Normalize()
	require.NoError(t, upd.Validate())

	got, err := update(ctx, s, f.dc, &upd, nil)
	require.NoError(t, err)

	assert.Equal(t, "Updated", got.Name)
	assert.Equal(t, &model.Lookup{ID: f.other, Name: "other"}, got.Updater)
	assert.Equal(t, []int64{f.teamB}, got.TeamIDs)
	require.Len(t, got.Items, 2)
	require.NotNil(t, got.Items[0].Criterion, "out of the group")
	assert.Equal(t, crit(out, 0).ID, got.Items[0].Criterion.ID)
	assert.Equal(t, "New", got.Items[1].Criterion.Text)
	assert.Equal(t, 0, countRows(t, "audit.scorecard_group", out.ID), "the dropped group is deleted")
}

// A group left out of items is deleted with the criteria still in it.
func TestScorecardDroppedGroupDeletesItsCriteria(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Drop group")
	s := newStore()

	upd := out.Clone()
	upd.Items = upd.Items[1:]

	got, err := update(t.Context(), s, f.dc, &upd, nil)
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	assert.Equal(t, "Tone", got.Items[0].Criterion.Text)
	assert.Equal(t, 0, countRows(t, "audit.scorecard_group", out.ID))
	assert.Equal(t, 1, countRows(t, "audit.scorecard_criterion", out.ID))
}

// Groups and loose criteria share one display order; criteria keep their order inside a group.
func TestScorecardItemsOrderInterleaved(t *testing.T) {
	f := newFixture(t)
	s := newStore()
	ctx := t.Context()

	yes := func(q string) model.Criterion { return model.Criterion{Type: model.CriterionTypeYes, Text: q} }
	loose := func(q string) model.Item {
		c := yes(q)

		return model.Item{Criterion: &c}
	}
	group := func(name string, qs ...string) model.Item {
		g := &model.Group{Name: name}
		for _, q := range qs {
			g.Criteria = append(g.Criteria, yes(q))
		}

		return model.Item{Group: g}
	}

	in := sample(f, "Order")
	in.Enabled = false
	in.Items = []model.Item{loose("a"), group("G1", "b", "c"), loose("d"), group("G2"), group("G3", "e"), loose("f")}
	in.Normalize()
	require.NoError(t, in.Validate())

	out, err := s.Create(ctx, f.dc, in)
	require.NoError(t, err)

	shape := func(v *model.ScorecardView) []string {
		var got []string

		for _, it := range v.Items {
			if it.Criterion != nil {
				got = append(got, it.Criterion.Text)

				continue
			}

			parts := []string{it.Group.Name}
			for _, c := range it.Group.Criteria {
				parts = append(parts, c.Text)
			}

			got = append(got, fmt.Sprint(parts))
		}

		return got
	}

	assert.Equal(t, []string{"a", "[G1 b c]", "d", "[G2]", "[G3 e]", "f"}, shape(out))

	// Reorder: a group to the front, a loose criterion moved into another group, two criteria swapped in a group.
	upd := out.Clone()
	g1, g3 := upd.Items[1].Group, upd.Items[4].Group
	g3.Criteria = append(g3.Criteria, *upd.Items[0].Criterion)
	g1.Criteria[0], g1.Criteria[1] = g1.Criteria[1], g1.Criteria[0]
	upd.Items = []model.Item{upd.Items[4], upd.Items[5], upd.Items[1], upd.Items[3], upd.Items[2]}

	got, err := update(ctx, s, f.dc, &upd, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"[G3 e a]", "f", "[G1 c b]", "[G2]", "d"}, shape(got))
	assert.Equal(t, crit(out, 0).ID, got.Items[0].Group.Criteria[1].ID, "moved with its id")

	read, err := s.Read(ctx, f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, got.Items, read.Items)
}

func TestScorecardUpdateRejectsForeignIDs(t *testing.T) {
	f := newFixture(t)
	victim := create(t, f, "Victim")
	out := create(t, f, "Attacker")
	s := newStore()
	ctx := t.Context()

	for name, mutate := range map[string]func(*model.Scorecard){
		"criterion": func(u *model.Scorecard) { crit(u, 0).ID = crit(victim, 0).ID },
		"group":     func(u *model.Scorecard) { groupOf(u).ID = groupOf(&victim.Scorecard).ID },
		"option":    func(u *model.Scorecard) { crit(u, 1).Options[0].ID = crit(victim, 1).Options[0].ID },
	} {
		t.Run(name, func(t *testing.T) {
			upd := out.Clone()
			mutate(&upd)

			_, err := update(ctx, s, f.dc, &upd, nil)
			assert.Equal(t, codes.InvalidArgument, errors.Code(err))
			assert.Equal(t, "audit.scorecard.foreign_id", errors.ID(err))
		})
	}

	got, err := s.Read(ctx, f.dc, victim.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, victim.Items, got.Items, "the victim form is untouched")
}

// childXmins maps every child row of the scorecard (kind:id) to its xmin: a row whose xmin did not change was not
// rewritten.
func childXmins(t *testing.T, id int32) map[string]string {
	t.Helper()

	db, err := testPM.Primary()
	require.NoError(t, err)

	rows, err := db.Query(t.Context(), `
		SELECT 'group:' || id, xmin::text FROM audit.scorecard_group WHERE scorecard_id = $1
		UNION ALL
		SELECT 'criterion:' || id, xmin::text FROM audit.scorecard_criterion WHERE scorecard_id = $1
		UNION ALL
		SELECT 'option:' || o.id, o.xmin::text FROM audit.scorecard_criterion_option o
			JOIN audit.scorecard_criterion c ON c.id = o.criterion_id WHERE c.scorecard_id = $1
		UNION ALL
		SELECT 'team:' || team_id, xmin::text FROM audit.scorecard_team WHERE scorecard_id = $1`, id)
	require.NoError(t, err)

	out := make(map[string]string)

	var key, xmin string

	_, err = pgx.ForEachRow(rows, []any{&key, &xmin}, func() error {
		out[key] = xmin

		return nil
	})
	require.NoError(t, err)

	return out
}

// A change of the scorecard row alone (name, description, enabled, types) leaves every child row as it was.
func TestScorecardScalarPatchKeepsChildRows(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Scalar only")
	svc := service.NewScorecardService(newStore())
	ctx := asOwner(f)
	before := childXmins(t, out.ID)
	require.Len(t, before, 6, "a group, two criteria, two options, a team")

	got, err := svc.Update(ctx, &model.Scorecard{ID: out.ID, Name: "Renamed"}, []string{model.ScorecardMaskName})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Name)
	assert.Equal(t, before, childXmins(t, out.ID))

	got, err = svc.Update(ctx, &model.Scorecard{
		ID: out.ID, Description: "new", Types: []model.InteractionType{model.InteractionTypeChat},
	}, []string{model.ScorecardMaskDescription, model.ScorecardMaskEnabled, model.ScorecardMaskTypes})
	require.NoError(t, err)
	assert.False(t, got.Enabled)
	assert.Equal(t, before, childXmins(t, out.ID))
	assert.Equal(t, out.Items, got.Items)
}

// Changing one option rewrites that option only; removing one deletes just that row.
func TestScorecardOptionUpsert(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Options")
	s := newStore()
	ctx := t.Context()
	good, bad := crit(out, 1).Options[0].ID, crit(out, 1).Options[1].ID

	before := childXmins(t, out.ID)

	upd := out.Clone()
	crit(&upd, 1).Options[1].Score = -2

	got, err := update(ctx, s, f.dc, &upd, nil)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{good, bad}, []uuid.UUID{crit(got, 1).Options[0].ID, crit(got, 1).Options[1].ID})
	assert.InDelta(t, -2, crit(got, 1).Options[1].Score, 0)

	after := childXmins(t, out.ID)
	assert.NotEqual(t, before["option:"+bad.String()], after["option:"+bad.String()], "the changed option is rewritten")

	delete(before, "option:"+bad.String())
	delete(after, "option:"+bad.String())
	assert.Equal(t, before, after, "nothing else is rewritten")

	upd = got.Clone()
	crit(&upd, 1).Options = crit(&upd, 1).Options[:1]

	got, err = update(ctx, s, f.dc, &upd, nil)
	require.NoError(t, err)
	assert.Equal(t, []model.Option{crit(out, 1).Options[0]}, crit(got, 1).Options)

	removed := childXmins(t, out.ID)
	assert.NotContains(t, removed, "option:"+bad.String())
	assert.Equal(t, before, removed, "the other rows are untouched")
}

// An option keeps its id when it moves to another criterion of the same scorecard.
func TestScorecardOptionMovesBetweenCriteria(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Move option")
	s := newStore()

	upd := out.Clone()
	moved := crit(&upd, 1).Options[1]
	crit(&upd, 1).Options = crit(&upd, 1).Options[:1]
	upd.Items = append(upd.Items, model.Item{Criterion: &model.Criterion{
		ID: uuid.New(), Type: model.CriterionTypeChoice, Text: "Pace", Weight: 1,
		Options: []model.Option{{ID: uuid.New(), Name: "Fine", Score: 1}, moved},
	}})

	got, err := update(t.Context(), s, f.dc, &upd, nil)
	require.NoError(t, err)
	require.Len(t, crit(got, 2).Options, 2)
	assert.Equal(t, moved, crit(got, 2).Options[1])
	assert.Len(t, crit(got, 1).Options, 1)
}

// The frozen-structure rule lives in the service: these go through it, on the real store.
// The steps run in order and share the form.
func TestScorecardNotEditable(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Frozen")
	s := newStore()
	svc := service.NewScorecardService(s)
	ctx := asOwner(f)

	db, err := testPM.Primary()
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE audit.scorecard SET editable = false WHERE id = $1`, out.ID)
	require.NoError(t, err)

	// A form with evaluations keeps its structure...
	t.Run("structural update is refused", func(t *testing.T) {
		structural := out.Clone()
		crit(&structural, 0).Weight = 2

		_, err := svc.Update(ctx, &structural, model.ScorecardMaskAll)
		assert.Equal(t, codes.FailedPrecondition, errors.Code(err))
		assert.Equal(t, "audit.scorecard.not_editable", errors.ID(err))
	})

	// Interaction type is a structural field too.
	t.Run("interaction type is structural", func(t *testing.T) {
		otherType := out.Clone()
		otherType.Types = []model.InteractionType{model.InteractionTypeChat}

		_, err := svc.Update(ctx, &otherType, model.ScorecardMaskAll)
		assert.Equal(t, "audit.scorecard.not_editable", errors.ID(err))
	})

	// Name, description, teams, criterion descriptions and group names stay editable.
	var got *model.ScorecardView

	t.Run("descriptive update is allowed", func(t *testing.T) {
		descriptive := out.Clone()
		descriptive.Name = "Frozen renamed"
		descriptive.TeamIDs = []int64{f.teamB}
		groupOf(&descriptive).Name = "Opening"
		crit(&descriptive, 0).Description = "new hint"

		var err error

		got, err = svc.Update(ctx, &descriptive, model.ScorecardMaskAll)
		require.NoError(t, err)
		assert.Equal(t, "Frozen renamed", got.Name)
		assert.Equal(t, "Opening", groupOf(&got.Scorecard).Name)
		assert.Equal(t, "new hint", crit(got, 0).Description)
		assert.False(t, got.Editable)
	})

	t.Run("structural items update is refused", func(t *testing.T) {
		require.NotNil(t, got)

		heavier := got.Clone()
		crit(&heavier, 0).Weight = 3

		_, err := svc.Update(ctx, &heavier, []string{model.ScorecardMaskItems})
		assert.Equal(t, "audit.scorecard.not_editable", errors.ID(err))
	})

	t.Run("descriptive masked update is allowed", func(t *testing.T) {
		require.NotNil(t, got)

		renamed := got.Clone()
		renamed.Description = "patched"
		groupOf(&renamed).Name = "Start"

		patched, err := svc.Update(ctx, &renamed, []string{model.ScorecardMaskDescription, model.ScorecardMaskItems})
		require.NoError(t, err)
		assert.Equal(t, "patched", patched.Description)
		assert.Equal(t, "Start", groupOf(&patched.Scorecard).Name)
	})

	// A scorecard with evaluations cannot be deleted.
	t.Run("delete is refused", func(t *testing.T) {
		err := s.Delete(ctx, f.dc, out.ID, nil)
		assert.Equal(t, codes.FailedPrecondition, errors.Code(err))
		assert.Equal(t, "audit.scorecard.not_editable", errors.ID(err))
	})
}

// A form copied from the engine as is (Yes required and critical, critical on Score and Option). Renaming it, used,
// is not a structural change: Normalize clears Required of Yes. The stray critical of Score and Option stays.
func TestScorecardLegacyNotEditableDescriptiveChange(t *testing.T) {
	f := newFixture(t)
	s := newStore()
	svc := service.NewScorecardService(s)
	ctx := asOwner(f)

	db, err := testPM.Primary()
	require.NoError(t, err)

	var id int32
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO audit.scorecard (domain_id, name, enabled, editable, types, created_by)
		VALUES ($1, 'Legacy', true, false, ARRAY[$2::smallint], $3) RETURNING id`,
		f.dc, model.InteractionTypeCall, f.owner).Scan(&id))

	_, err = db.Exec(ctx, fmt.Sprintf(`WITH c AS (
			INSERT INTO audit.scorecard_criterion (scorecard_id, position, type, text, required, critical,
				comment_required, min_score, max_score)
			VALUES ($1, 0, %[1]d, 'Score', true, true, false, 0, 5),
				($1, 1, %[2]d, 'Option', false, true, false, NULL, NULL),
				($1, 2, %[3]d, 'Yes', true, true, true, NULL, NULL)
			RETURNING id, type)
		INSERT INTO audit.scorecard_criterion_option (criterion_id, position, name, score)
		SELECT id, 0, 'Good', 1 FROM c WHERE type = %[2]d`,
		model.CriterionTypeScore, model.CriterionTypeChoice, model.CriterionTypeYes), id)
	require.NoError(t, err)

	got, err := svc.Update(ctx, &model.Scorecard{ID: id, Name: "Legacy renamed"}, []string{model.ScorecardMaskName})
	require.NoError(t, err)
	assert.Equal(t, "Legacy renamed", got.Name)
	assert.False(t, crit(got, 2).Required, "stored normalized")
	assert.True(t, crit(got, 2).CommentRequired)

	// A structural change is still refused.
	changed := got.Clone()
	crit(&changed, 0).Max = 4

	_, err = svc.Update(ctx, &changed, []string{model.ScorecardMaskItems})
	assert.Equal(t, "audit.scorecard.not_editable", errors.ID(err))
}

func TestScorecardDelete(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Delete me")
	s := newStore()
	ctx := t.Context()

	require.NoError(t, s.Delete(ctx, f.dc, out.ID, nil))

	_, err := s.Read(ctx, f.dc, out.ID, nil)
	assert.Equal(t, codes.NotFound, errors.Code(err))
	assert.Equal(t, 0, countRows(t, "audit.scorecard_criterion", out.ID), "children go with the form")

	err = s.Delete(ctx, f.dc, out.ID, nil)
	assert.Equal(t, codes.NotFound, errors.Code(err))
	assert.Equal(t, "audit.scorecard.not_found", errors.ID(err))
}

// waitForLockWaiters reports whether n other backends wait on a lock while running a query that
// contains like; it gives up after 10s.
func waitForLockWaiters(t *testing.T, n int, like string) bool {
	t.Helper()

	db, err := testPM.Primary()
	require.NoError(t, err)

	return assert.Eventually(t, func() bool {
		var waiting int

		err := db.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid()
				AND wait_event_type = 'Lock' AND query LIKE '%' || $1 || '%'`, like).Scan(&waiting)

		return err == nil && waiting >= n
	}, 10*time.Second, 20*time.Millisecond, "%d backend(s) waiting on a lock in %q", n, like)
}

func TestScorecardConcurrentPatchesBothSurvive(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Concurrent")
	s := newStore()
	ctx := t.Context()

	addCriterion := func(sc *model.Scorecard, _ bool) error {
		sc.Items = append(sc.Items, model.Item{Criterion: &model.Criterion{Type: model.CriterionTypeYes, Text: "Added"}})
		sc.Normalize()

		return sc.Validate()
	}

	var (
		wg        sync.WaitGroup
		secondErr error
	)

	// The first patch holds the row lock until the second is seen waiting on it, so the second always
	// reads the form after the first commits. Without FOR UPDATE nothing waits and the rename is lost.
	rename := func(sc *model.Scorecard, _ bool) error {
		wg.Go(func() { _, secondErr = s.Patch(ctx, f.dc, out.ID, nil, addCriterion) })
		require.True(t, waitForLockWaiters(t, 1, "FOR UPDATE OF s"))

		sc.Name = "Concurrent renamed"

		return nil
	}

	_, err := s.Patch(ctx, f.dc, out.ID, nil, rename)
	require.NoError(t, err)
	wg.Wait()
	require.NoError(t, secondErr)

	got, err := s.Read(ctx, f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, "Concurrent renamed", got.Name)
	require.Len(t, got.Criteria(), 3)
	assert.Equal(t, "Added", crit(got, 2).Text)
}

// Patch needs only the update bit, not read.
func TestScorecardPatchRBAC(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Patch RBAC")
	s := newStore()
	ctx := t.Context()

	db, err := testPM.Primary()
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO audit.scorecard_acl (dc, object, subject, access) VALUES ($1, $2, $3, $4)`,
		f.dc, out.ID, f.other, store.AccessUpdate)
	require.NoError(t, err)

	rename := func(sc *model.Scorecard, _ bool) error {
		sc.Name = "Patched by updater"

		return nil
	}

	_, err = s.Patch(ctx, f.dc, out.ID, &store.RBAC{Roles: []int64{f.other}}, rename)
	require.NoError(t, err)

	_, err = s.Patch(ctx, f.dc, out.ID, &store.RBAC{Roles: []int64{f.role}}, rename)
	assert.Equal(t, codes.NotFound, errors.Code(err), "read-only role cannot patch")
}

func TestScorecardGroupNamesCaseSensitive(t *testing.T) {
	f := newFixture(t)
	in := sample(f, "Case")
	in.Items = append(in.Items, model.Item{Group: &model.Group{Name: "GREETING"}})
	in.Normalize()
	require.NoError(t, in.Validate())

	out, err := newStore().Create(t.Context(), f.dc, in)
	require.NoError(t, err)
	assert.Len(t, out.Items, 3)
}

func TestScorecardCreatedByRequired(t *testing.T) {
	f := newFixture(t)
	in := sample(f, "No creator")
	in.CreatedBy = 0

	// The store writes NULL for a zero creator, so the NOT NULL constraint is what rejects it.
	_, err := newStore().Create(t.Context(), f.dc, in)
	assert.Equal(t, codes.InvalidArgument, errors.Code(err))
	assert.Equal(t, "store.pg.not_null", errors.ID(err))
	assert.Equal(t, "created_by", errors.Value(err, "column"))
}

// Deleting a team in call_center cascades its links away (FK scorecard_team.team_id): the form then reads,
// filters and saves as a form without that team.
func TestScorecardDeletedTeamCascades(t *testing.T) {
	f := newFixture(t)
	out := create(t, f, "Only A")
	s := newStore()
	ctx := t.Context()

	db, err := testPM.Primary()
	require.NoError(t, err)
	_, err = db.Exec(ctx, `DELETE FROM call_center.cc_team WHERE id = $1`, f.teamA)
	require.NoError(t, err)
	assert.Equal(t, 0, countRows(t, "audit.scorecard_team", out.ID))

	got, err := s.Read(ctx, f.dc, out.ID, nil)
	require.NoError(t, err)
	assert.Empty(t, got.TeamIDs)

	assert.Empty(t, searchNames(t, s, f.dc, model.ScorecardSearch{TeamIDs: []int64{f.teamA}}), "by a deleted team")
	// f.other is an agent of teamB only: the form has no teams left, so it is visible to every agent.
	assert.Equal(t, []string{"Only A"}, searchNames(t, s, f.dc, model.ScorecardSearch{UserID: f.other}))

	renamed, err := s.Patch(ctx, f.dc, out.ID, nil, func(sc *model.Scorecard, _ bool) error {
		sc.Name = "Renamed"

		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", renamed.Name)
	assert.Empty(t, renamed.TeamIDs)
}

// Saving the teams must not touch the row of a kept team, and must not hold the row of a removed team while it waits for
// an added one: both deadlock with a delete of these teams.
func TestScorecardTeamsDoNotDeadlockDeletes(t *testing.T) {
	db, err := testPM.Primary()
	require.NoError(t, err)

	setTeams := func(f fixture, id int32, teamIDs ...int64) chan error {
		done := make(chan error, 1)

		go func() {
			_, err := newStore().Patch(t.Context(), f.dc, id, nil, func(s *model.Scorecard, _ bool) error {
				s.TeamIDs = teamIDs

				return nil
			})
			done <- err
		}()

		return done
	}

	t.Run("kept team", func(t *testing.T) {
		f := newFixture(t)
		ctx := t.Context()
		out := create(t, f, "Racing")

		tx, err := db.Begin(ctx)
		require.NoError(t, err)

		defer func() { _ = tx.Rollback(ctx) }()

		_, err = tx.Exec(ctx, `SELECT 1 FROM call_center.cc_team WHERE id = $1 FOR UPDATE`, f.teamA)
		require.NoError(t, err)

		select {
		case err := <-setTeams(f, out.ID, f.teamA, f.teamB):
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("the save waits for the delete of a kept team")
		}

		_, err = tx.Exec(ctx, `DELETE FROM call_center.cc_team WHERE id = $1`, f.teamA)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))

		got, err := newStore().Read(ctx, f.dc, out.ID, nil)
		require.NoError(t, err)
		assert.Equal(t, []int64{f.teamB}, got.TeamIDs)
	})

	t.Run("removed and added teams deleted together", func(t *testing.T) {
		f := newFixture(t)
		ctx := t.Context()
		out := create(t, f, "Racing")

		tx, err := db.Begin(ctx)
		require.NoError(t, err)

		defer func() { _ = tx.Rollback(ctx) }()

		both := []int64{f.teamA, f.teamB}
		_, err = tx.Exec(ctx, `SELECT 1 FROM call_center.cc_team WHERE id = ANY($1) FOR UPDATE`, both)
		require.NoError(t, err)

		done := setTeams(f, out.ID, f.teamB)
		require.True(t, waitForLockWaiters(t, 1, "INSERT INTO audit.scorecard_team"))

		_, err = tx.Exec(ctx, `DELETE FROM call_center.cc_team WHERE id = ANY($1)`, both)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))

		assert.Equal(t, codes.InvalidArgument, errors.Code(<-done))
	})
}

// The group name is unique per form, checked at the commit: names may move between the groups of one save.
func TestScorecardGroupNamesMoveWithinOneSave(t *testing.T) {
	f := newFixture(t)
	s := newStore()
	ctx := t.Context()

	in := sample(f, "Names")
	in.Enabled = false // the required criterion of sample goes with its group
	in.Items = append(in.Items[1:], model.Item{Group: &model.Group{Name: "A"}}, model.Item{Group: &model.Group{Name: "B"}})
	in.Normalize()
	require.NoError(t, in.Validate())

	out, err := s.Create(ctx, f.dc, in)
	require.NoError(t, err)

	groupNames := func(v *model.ScorecardView) []string {
		var names []string

		for _, it := range v.Items {
			if it.Group != nil {
				names = append(names, it.Group.Name)
			}
		}

		return names
	}

	t.Run("swap", func(t *testing.T) {
		upd := out.Clone()
		upd.Items[1].Group.Name, upd.Items[2].Group.Name = "B", "A"

		got, err := update(ctx, s, f.dc, &upd, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"B", "A"}, groupNames(got))
		out = got
	})

	t.Run("rename and add a group with the old name", func(t *testing.T) {
		upd := out.Clone()
		upd.Items[1].Group.Name = "C"
		upd.Items = append(upd.Items, model.Item{Group: &model.Group{ID: uuid.New(), Name: "B"}})
		upd.Normalize()
		require.NoError(t, upd.Validate())

		got, err := update(ctx, s, f.dc, &upd, nil)
		require.NoError(t, err)
		assert.Equal(t, []string{"C", "A", "B"}, groupNames(got))
		out = got
	})

	t.Run("a duplicate name is still refused at the commit", func(t *testing.T) {
		upd := out.Clone()
		upd.Items[1].Group.Name = upd.Items[2].Group.Name

		_, err := update(ctx, s, f.dc, &upd, nil)
		assert.Equal(t, codes.AlreadyExists, errors.Code(err))
	})
}
