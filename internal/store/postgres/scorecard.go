package postgres

import (
	"context"
	stderrors "errors"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/infra/pgw"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
	"github.com/webitel/webitel-audit/internal/store/util"
)

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// txBeginner is what snapshotRead needs from a pool.
type txBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// snapshotRead runs fn in one read-only REPEATABLE READ transaction: Read and Search load a
// scorecard with several queries, and a concurrent save committing between them would give a torn form.
func snapshotRead[T any](ctx context.Context, db txBeginner, fn func(q querier) (T, error)) (T, error) {
	var out T

	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error

		out, err = fn(tx)

		return err
	})

	return out, ParseError(err)
}

// formTeam opens a subquery over the teams of a form; the caller appends `AND ...)` or `)`.
const formTeam = `SELECT 1 FROM audit.scorecard_team st WHERE st.scorecard_id = s.id `

var psql = squirrel.StatementBuilder.PlaceholderFormat(squirrel.Dollar)

const (
	scorecardDuplicateNameConstraint = "scorecard_domain_name_key"
	scorecardTeamFKConstraint        = "scorecard_team_team_id_fkey"
	defaultScorecardSort             = "-created_at"
)

var (
	errScorecardNotFound    = errors.NotFound("scorecard not found", errors.WithID("audit.scorecard.not_found"))
	errScorecardTeamUnknown = errors.InvalidArgument("team is unknown in this domain",
		errors.WithID("audit.scorecard.team_unknown"))
	// Ids are global uuid keys: a payload must not take over rows of another scorecard.
	errScorecardForeignID = errors.InvalidArgument("id belongs to another scorecard",
		errors.WithID("audit.scorecard.foreign_id"))
	errScorecardInEnabledPlan = errors.New("scorecard is used by an enabled plan",
		errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.scorecard.used_by_enabled_plan"))
	errScorecardTypesInEnabledPlan = errors.New("scorecard types must cover the types of its enabled plans",
		errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.scorecard.types_used_by_enabled_plan"))
	errScorecardInPlan = errors.New("scorecard is used by a plan",
		errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.scorecard.used_by_plan"))
)

var scorecardSortable = map[string]string{
	"id":          "s.id",
	"name":        "s.name",
	"description": "s.description",
	"enabled":     "s.enabled",
	"editable":    "s.editable",
	"created_at":  "s.created_at",
	"updated_at":  "s.updated_at",
}

// Field names of ScorecardSearch.Fields; only these two change what is loaded.
const (
	fieldTeams = "teams"
	fieldItems = "items"
)

var (
	scorecardFields = []string{
		"id", "name", "description", "enabled", "editable", "types",
		"created_at", "created_by", "updated_at", "updated_by", fieldTeams, fieldItems,
	}
	scorecardDefaultFields = slices.DeleteFunc(slices.Clone(scorecardFields),
		func(f string) bool { return f == fieldItems })
)

// ScorecardStore implements store.ScorecardStore on the audit schema.
type ScorecardStore struct {
	pm *pgw.PoolManager
}

var _ store.ScorecardStore = (*ScorecardStore)(nil)

func NewScorecardStore(pm *pgw.PoolManager) *ScorecardStore {
	return &ScorecardStore{pm: pm}
}

func inTx(ctx context.Context, pm *pgw.PoolManager, fn func(tx pgx.Tx) error) error {
	db, err := pm.Primary()
	if err != nil {
		return ParseError(err)
	}

	return ParseError(pgx.BeginFunc(ctx, db, fn))
}

func (s *ScorecardStore) Create(ctx context.Context, domainID int64, in *model.Scorecard) (*model.ScorecardView, error) {
	var out *model.ScorecardView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		// editable keeps its default (true); the trigger scorecard_set_rbac_acl writes the owner and role ACL.
		sql, args, err := psql.Insert("audit.scorecard").
			Columns("domain_id", "name", "description", "enabled", "types", "created_by", "updated_by").
			Values(domainID, in.Name, nullIfZero(in.Description), in.Enabled,
				in.Types, nullIfZero(in.CreatedBy), nullIfZero(in.CreatedBy)).
			Suffix("RETURNING id").
			ToSql()
		if err != nil {
			return err
		}

		var id int32
		if err := tx.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			return parseScorecardError(err)
		}

		if err := replaceScorecardTeams(ctx, tx, domainID, id, nil, in.TeamIDs); err != nil {
			return err
		}

		if err := writeChildren(ctx, tx, id, in); err != nil {
			return err
		}

		out, err = readOne(ctx, tx, domainID, id, nil)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (s *ScorecardStore) Read(ctx context.Context, domainID int64, id int32, rbac *store.RBAC) (*model.ScorecardView, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return nil, ParseError(err)
	}

	return snapshotRead(ctx, db, func(q querier) (*model.ScorecardView, error) {
		return readOne(ctx, q, domainID, id, rbac)
	})
}

func (s *ScorecardStore) Search(
	ctx context.Context, domainID int64, params *model.ScorecardSearch, rbac *store.RBAC,
) ([]*model.ScorecardView, bool, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return nil, false, ParseError(err)
	}

	paging := util.NewPaging(params.Size, params.Page)

	items, err := snapshotRead(ctx, db, func(q querier) ([]*model.ScorecardView, error) {
		return search(ctx, q, domainID, params, rbac, paging)
	})
	if err != nil {
		return nil, false, err
	}

	items, next := util.ResolvePaging(paging, items)

	return items, next, nil
}

func (s *ScorecardStore) Patch(
	ctx context.Context, domainID int64, id int32, rbac *store.RBAC, mutate func(sc *model.Scorecard, editable bool) error,
) (*model.ScorecardView, error) {
	var out *model.ScorecardView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		editable, err := lockScorecard(ctx, tx, domainID, id, rbac, store.AccessUpdate)
		if err != nil {
			return err
		}

		current, err := readOne(ctx, tx, domainID, id, nil)
		if err != nil {
			return err
		}

		before := current.Clone()
		next := &current.Scorecard

		if err := mutate(next, editable); err != nil {
			return err
		}

		next.ID = id
		out, err = save(ctx, tx, domainID, &before, next)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// save writes in over the locked scorecard in.ID and reads it back; teams and items are written only when they
// differ from before.
func save(ctx context.Context, tx querier, domainID int64, before, in *model.Scorecard) (*model.ScorecardView, error) {
	if before.Enabled && !in.Enabled {
		if err := checkNoEnabledPlan(ctx, tx, domainID, in.ID); err != nil {
			return nil, err
		}
	}

	if !slices.Equal(before.Types, in.Types) {
		if err := checkEnabledPlanTypes(ctx, tx, domainID, in.ID, in.Types); err != nil {
			return nil, err
		}
	}

	sql, args, err := psql.Update("audit.scorecard").
		Set("name", in.Name).
		Set("description", nullIfZero(in.Description)).
		Set("enabled", in.Enabled).
		Set("types", in.Types).
		Set("updated_at", squirrel.Expr("now()")).
		Set("updated_by", nullIfZero(in.UpdatedBy)).
		Where("id = ? AND domain_id = ?", in.ID, domainID).
		ToSql()
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return nil, parseScorecardError(err)
	}

	if !sameIDs(before.TeamIDs, in.TeamIDs) {
		if err := replaceScorecardTeams(ctx, tx, domainID, in.ID, before.TeamIDs, in.TeamIDs); err != nil {
			return nil, err
		}
	}

	if !reflect.DeepEqual(before.Items, in.Items) {
		if err := writeChildren(ctx, tx, in.ID, in); err != nil {
			return nil, err
		}
	}

	return readOne(ctx, tx, domainID, in.ID, nil)
}

func (s *ScorecardStore) Delete(ctx context.Context, domainID int64, id int32, rbac *store.RBAC) error {
	return inTx(ctx, s.pm, func(tx pgx.Tx) error {
		editable, err := lockScorecard(ctx, tx, domainID, id, rbac, store.AccessDelete)
		if err != nil {
			return err
		}

		if !editable {
			return model.ErrNotEditable
		}

		_, err = tx.Exec(ctx, `DELETE FROM audit.scorecard WHERE id = $1 AND domain_id = $2`, id, domainID)

		return parseScorecardError(err)
	})
}

// checkNoEnabledPlan refuses to disable a scorecard an enabled plan uses. The caller holds the scorecard row lock and
// plan writes take a share lock on it (checkPlanScorecard), so no plan can be enabled on it before the commit.
func checkNoEnabledPlan(ctx context.Context, tx querier, domainID int64, id int32) error {
	var used bool

	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit.plan WHERE scorecard_id = $1 AND domain_id = $2 AND enabled)`,
		id, domainID).Scan(&used)
	if err != nil {
		return ParseError(err)
	}

	if used {
		return errScorecardInEnabledPlan
	}

	return nil
}

// checkEnabledPlanTypes refuses types that leave out a type of an enabled plan, under the same locks as checkNoEnabledPlan.
func checkEnabledPlanTypes(
	ctx context.Context, tx querier, domainID int64, id int32, types []model.InteractionType,
) error {
	var conflict bool

	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit.plan
		WHERE scorecard_id = $1 AND domain_id = $2 AND enabled AND NOT types <@ $3::smallint[])`,
		id, domainID, types).Scan(&conflict)
	if err != nil {
		return ParseError(err)
	}

	if conflict {
		return errScorecardTypesInEnabledPlan
	}

	return nil
}

// The caller holds the scorecard row lock (lockScorecard), so concurrent ratings cannot insert the same content twice.
func takeSnapshot(ctx context.Context, tx querier, domainID int64, f *model.Scorecard) (int64, error) {
	hash := f.ContentHash()

	var id int64

	err := tx.QueryRow(ctx, `SELECT id FROM audit.scorecard_snapshot WHERE scorecard_id = $1 AND hash = $2 AND domain_id = $3`,
		f.ID, hash, domainID).Scan(&id)
	if err == nil {
		return id, nil
	}

	if !stderrors.Is(err, pgx.ErrNoRows) {
		return 0, ParseError(err)
	}

	err = tx.QueryRow(ctx, `INSERT INTO audit.scorecard_snapshot (scorecard_id, domain_id, hash, content)
		VALUES (@scorecard_id, @domain_id, @hash, @content)
		RETURNING id`, pgx.NamedArgs{
		"scorecard_id": f.ID, "domain_id": domainID, "hash": hash, "content": string(f.SnapshotContent()),
	}).Scan(&id)
	if err != nil {
		return 0, ParseError(err)
	}

	return id, nil
}

// lockScorecard locks the scorecard row for the rest of the transaction and reports editable.
func lockScorecard(ctx context.Context, tx querier, domainID int64, id int32, rbac *store.RBAC, access int) (bool, error) {
	q := psql.Select("s.editable").From("audit.scorecard s").
		Where("s.id = ? AND s.domain_id = ?", id, domainID).
		Suffix("FOR UPDATE OF s")
	if rbac != nil {
		q = q.Where(rbacFilter(rbac, access))
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return false, err
	}

	var editable bool
	if err := tx.QueryRow(ctx, sql, args...).Scan(&editable); err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return false, errScorecardNotFound
		}

		return false, err
	}

	return editable, nil
}

// rbacFilter keeps the rows whose ACL grants one of rbac.Roles the access bit.
func rbacFilter(rbac *store.RBAC, access int) squirrel.Sqlizer {
	return squirrel.Expr(`EXISTS (SELECT 1 FROM audit.scorecard_acl a
		WHERE a.object = s.id AND a.dc = s.domain_id AND a.subject = ANY(?::bigint[]) AND a.access & ?::int = ?::int)`,
		rbac.Roles, access, access)
}

// parseScorecardError gives the duplicate form name, the unknown team and a delete blocked by a plan their own ids, the rest goes through ParseError.
func parseScorecardError(err error) error {
	var pgErr *pgconn.PgError
	if !stderrors.As(err, &pgErr) {
		return ParseError(err)
	}

	switch pgErr.ConstraintName {
	case scorecardDuplicateNameConstraint:
		return errors.New("scorecard with this name already exists",
			errors.WithCode(errors.Code(ParseError(err))), errors.WithID("audit.scorecard.name_exists"), errors.WithCause(err))
	case scorecardTeamFKConstraint:
		// The team was deleted between the domain check of replaceScorecardTeams and the insert.
		return errors.Wrap(errScorecardTeamUnknown, errors.WithCause(err))
	case planScorecardFKConstraint:
		return errors.Wrap(errScorecardInPlan, errors.WithCause(err))
	}

	return ParseError(err)
}

func readOne(ctx context.Context, db querier, domainID int64, id int32, rbac *store.RBAC) (*model.ScorecardView, error) {
	items, err := search(ctx, db, domainID,
		&model.ScorecardSearch{IDs: []int64{int64(id)}, Fields: scorecardFields}, rbac, util.NewPaging(1, 1))
	if err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return nil, errScorecardNotFound
	}

	return items[0], nil
}

// search fetches paging.Limit() rows (one more than a page) and the children Fields ask for.
func search(
	ctx context.Context, db querier, domainID int64, params *model.ScorecardSearch, rbac *store.RBAC, paging util.Paging,
) ([]*model.ScorecardView, error) {
	fields, err := util.ParseFields(params.Fields, scorecardFields, scorecardDefaultFields)
	if err != nil {
		return nil, err
	}

	sql, args, err := buildSearch(domainID, params, rbac, paging)
	if err != nil {
		return nil, err
	}

	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, ParseError(err)
	}

	items, err := pgx.CollectRows(rows, scanScorecard)
	if err != nil {
		return nil, ParseError(err)
	}

	if len(items) == 0 {
		return items, nil
	}

	if err := loadChildren(ctx, db, items, fields); err != nil {
		return nil, ParseError(err)
	}

	return items, nil
}

func buildSearch(domainID int64, p *model.ScorecardSearch, rbac *store.RBAC, paging util.Paging) (string, []any, error) {
	q := psql.Select(
		"s.id", "s.domain_id", "s.name", "coalesce(s.description, '')", "s.enabled", "s.editable",
		"s.types", "s.created_at", "s.created_by", "coalesce(uc.name, uc.username)",
		"s.updated_at", "coalesce(s.updated_by, 0)", "coalesce(uu.name, uu.username)",
	).
		From("audit.scorecard s").
		LeftJoin("directory.wbt_user uc ON uc.id = s.created_by").
		LeftJoin("directory.wbt_user uu ON uu.id = s.updated_by").
		Where("s.domain_id = ?", domainID).
		Limit(paging.Limit()).
		Offset(paging.Offset())

	if rbac != nil {
		q = q.Where(rbacFilter(rbac, store.AccessRead))
	}

	if p.Q != "" {
		like := likePattern(p.Q)
		q = q.Where(`(s.name ILIKE ? OR EXISTS (SELECT 1 FROM audit.scorecard_criterion c
			WHERE c.scorecard_id = s.id AND c.text ILIKE ?))`, like, like)
	}

	// bigint[]: an API id above the int range just matches nothing.
	if len(p.IDs) > 0 {
		q = q.Where("s.id = ANY(?::bigint[])", p.IDs)
	}

	if len(p.TeamIDs) > 0 {
		q = q.Where(`EXISTS (`+formTeam+`AND st.team_id = ANY(?::bigint[]))`, p.TeamIDs)
	}

	if p.Enabled != nil {
		q = q.Where("s.enabled = ?", *p.Enabled)
	}

	if p.Editable != nil {
		q = q.Where("s.editable = ?", *p.Editable)
	}

	if len(p.Types) > 0 {
		q = q.Where("s.types && ?::smallint[]", p.Types)
	}

	// Forms without teams or with a team the user is an agent of.
	const userTeam = `EXISTS (` + formTeam + `AND EXISTS (SELECT 1 FROM call_center.cc_agent ag
		WHERE ag.team_id = st.team_id AND ag.domain_id = st.domain_id AND ag.user_id = ?))`
	if p.UserID != 0 {
		q = q.Where(`(NOT EXISTS (`+formTeam+`) OR `+userTeam+`)`, p.UserID)
	}

	switch {
	case p.Sort == "" && p.UserID != 0:
		q = q.OrderByClause(`CASE WHEN `+userTeam+` THEN 0 ELSE 1 END, s.name`, p.UserID)
	default:
		sort := p.Sort
		if sort == "" {
			sort = defaultScorecardSort
		}

		orderBy, err := util.ParseSort(sort, scorecardSortable)
		if err != nil {
			return "", nil, err
		}

		q = q.OrderBy(orderBy...)
	}

	// The id tiebreaker keeps pages stable when the sort keys repeat.
	return q.OrderBy("s.id").ToSql()
}

func likePattern(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`, `*`, `%`).Replace(s)
}

func scanScorecard(row pgx.CollectableRow) (*model.ScorecardView, error) {
	var (
		out                    model.ScorecardView
		creatorName, updaterNm *string
	)

	err := row.Scan(&out.ID, &out.DomainID, &out.Name, &out.Description, &out.Enabled, &out.Editable,
		&out.Types, &out.CreatedAt, &out.CreatedBy, &creatorName, &out.UpdatedAt, &out.UpdatedBy, &updaterNm)
	if err != nil {
		return nil, err
	}

	out.Creator = lookup(out.CreatedBy, creatorName)
	out.Updater = lookup(out.UpdatedBy, updaterNm)

	return &out, nil
}

func lookup(id int64, name *string) *model.Lookup {
	if id == 0 {
		return nil
	}

	out := &model.Lookup{ID: id}
	if name != nil {
		out.Name = *name
	}

	return out
}

// loadChildren fills teams and items of items with one query per level.
func loadChildren(ctx context.Context, db querier, items []*model.ScorecardView, fields []string) error {
	byID := make(map[int32]*model.ScorecardView, len(items))
	ids := make([]int32, 0, len(items))

	for _, it := range items {
		byID[it.ID] = it
		ids = append(ids, it.ID)
	}

	args := pgx.NamedArgs{"ids": ids}

	if slices.Contains(fields, fieldTeams) {
		rows, err := db.Query(ctx, `SELECT st.scorecard_id, st.team_id, t.name
			FROM audit.scorecard_team st
			JOIN call_center.cc_team t ON t.id = st.team_id AND t.domain_id = st.domain_id
			WHERE st.scorecard_id = ANY(@ids)
			ORDER BY t.name, st.team_id`, args)
		if err != nil {
			return err
		}

		var (
			owner int32
			team  model.Lookup
		)

		_, err = pgx.ForEachRow(rows, []any{&owner, &team.ID, &team.Name}, func() error {
			byID[owner].TeamIDs = append(byID[owner].TeamIDs, team.ID)
			byID[owner].Teams = append(byID[owner].Teams, team)

			return nil
		})
		if err != nil {
			return err
		}
	}

	if slices.Contains(fields, fieldItems) {
		return loadItems(ctx, db, byID, args)
	}

	return nil
}

// positioned is a top-level item with its stored position, before the sort.
type positioned struct {
	position int16
	item     model.Item
}

// loadItems builds Items of every form: groups and loose criteria share one top-level position sequence,
// the position of a grouped criterion is its place in the group.
func loadItems(ctx context.Context, db querier, byID map[int32]*model.ScorecardView, args pgx.NamedArgs) error {
	top := make(map[int32][]positioned, len(byID))
	groups := make(map[uuid.UUID]*model.Group)

	rows, err := db.Query(ctx, `SELECT scorecard_id, id, name, position
		FROM audit.scorecard_group
		WHERE scorecard_id = ANY(@ids)`, args)
	if err != nil {
		return err
	}

	var (
		owner    int32
		position int16
		g        model.Group
	)

	_, err = pgx.ForEachRow(rows, []any{&owner, &g.ID, &g.Name, &position}, func() error {
		group := &model.Group{ID: g.ID, Name: g.Name}
		groups[g.ID] = group
		top[owner] = append(top[owner], positioned{position: position, item: model.Item{Group: group}})

		return nil
	})
	if err != nil {
		return err
	}

	rows, err = db.Query(ctx, `SELECT scorecard_id, id, group_id, position, type, text, coalesce(description, ''),
			required, critical, allow_na, coalesce(min_score, 0), coalesce(max_score, 0), weight,
			comment_required, comment_threshold
		FROM audit.scorecard_criterion
		WHERE scorecard_id = ANY(@ids)
		ORDER BY scorecard_id, position`, args)
	if err != nil {
		return err
	}

	var (
		c         model.Criterion
		groupID   *uuid.UUID
		threshold *int16
	)

	_, err = pgx.ForEachRow(rows, []any{
		&owner, &c.ID, &groupID, &position, &c.Type, &c.Text, &c.Description,
		&c.Required, &c.Critical, &c.AllowNA, &c.Min, &c.Max, &c.Weight,
		&c.CommentRequired, &threshold,
	}, func() error {
		c.CommentThreshold = nil

		if threshold != nil {
			v := *threshold
			c.CommentThreshold = &v
		}

		if groupID != nil {
			// Rows come in position order, so appending keeps the order within the group.
			g := groups[*groupID]
			g.Criteria = append(g.Criteria, c)

			return nil
		}

		loose := c
		top[owner] = append(top[owner], positioned{position: position, item: model.Item{Criterion: &loose}})

		return nil
	})
	if err != nil {
		return err
	}

	for id, list := range top {
		slices.SortStableFunc(list, func(a, b positioned) int { return int(a.position) - int(b.position) })

		sc := byID[id]
		for _, p := range list {
			sc.Items = append(sc.Items, p.item)
		}
	}

	// Criteria by id, for the options below; taken after the appends so the pointers stay valid.
	at := make(map[uuid.UUID]*model.Criterion)

	for _, sc := range byID {
		for _, c := range sc.Criteria() {
			at[c.ID] = c
		}
	}

	rows, err = db.Query(ctx, `SELECT o.criterion_id, o.id, o.name, o.score, o.comment_required
		FROM audit.scorecard_criterion_option o
		JOIN audit.scorecard_criterion c ON c.id = o.criterion_id
		WHERE c.scorecard_id = ANY(@ids)
		ORDER BY o.criterion_id, o.position`, args)
	if err != nil {
		return err
	}

	var (
		criterionID uuid.UUID
		o           model.Option
	)

	_, err = pgx.ForEachRow(rows, []any{&criterionID, &o.ID, &o.Name, &o.Score, &o.CommentRequired}, func() error {
		at[criterionID].Options = append(at[criterionID].Options, o)

		return nil
	})

	return err
}

// sameIDs reports whether a and b hold the same ids, in any order.
func sameIDs(a, b []int64) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

// addedIDs returns the distinct ids of after that before does not hold.
func addedIDs(before, after []int64) []int64 {
	added := slices.DeleteFunc(slices.Clone(after), func(id int64) bool { return slices.Contains(before, id) })
	slices.Sort(added)

	return slices.Compact(added)
}

// writeChildren makes the groups, criteria and options of scorecard id exactly those of in, rejecting any id that
// belongs to another scorecard. Groups and loose criteria take their index in in.Items as position, a grouped
// criterion its index in the group; a group left out of in is deleted, its criteria with it unless in moves them.
func writeChildren(ctx context.Context, tx querier, id int32, in *model.Scorecard) error {
	criteria := in.Criteria()

	groupIDs := make([]uuid.UUID, 0, len(in.Items))
	criterionIDs := make([]uuid.UUID, 0, len(criteria))
	optionIDs := make([]uuid.UUID, 0)

	for _, it := range in.Items {
		if it.Group != nil {
			groupIDs = append(groupIDs, it.Group.ID)
		}
	}

	for _, c := range criteria {
		criterionIDs = append(criterionIDs, c.ID)

		for _, o := range c.Options {
			optionIDs = append(optionIDs, o.ID)
		}
	}

	batch := &pgx.Batch{}
	batch.Queue(`DELETE FROM audit.scorecard_criterion WHERE scorecard_id = $1 AND NOT id = ANY($2::uuid[])`, id, criterionIDs)
	batch.Queue(`DELETE FROM audit.scorecard_group WHERE scorecard_id = $1 AND NOT id = ANY($2::uuid[])`, id, groupIDs)
	batch.Queue(`DELETE FROM audit.scorecard_criterion_option o USING audit.scorecard_criterion c
		WHERE c.id = o.criterion_id AND c.scorecard_id = $1 AND NOT o.id = ANY($2::uuid[])`, id, optionIDs)

	if err := execBatch(ctx, tx, batch, false); err != nil {
		return err
	}

	// Rows are upserted one by one; the unique group name is deferred to the commit, so names may move between groups.
	// Each upsert returns one row when the id is free or already ours (changed or not), none for an id of another
	// scorecard; the existence check sees the rows as they were before the statement.
	batch = &pgx.Batch{}

	for i, it := range in.Items {
		if c := it.Criterion; c != nil {
			queueCriterion(batch, id, nil, toPosition(i), c)

			continue
		}

		g := it.Group
		batch.Queue(`WITH up AS (
				INSERT INTO audit.scorecard_group AS g (id, scorecard_id, name, position)
				VALUES (@id, @scorecard_id, @name, @position)
				ON CONFLICT (id) DO UPDATE SET name = excluded.name, position = excluded.position
				WHERE g.scorecard_id = excluded.scorecard_id
					AND (g.name, g.position) IS DISTINCT FROM (excluded.name, excluded.position)
				RETURNING 1)
			SELECT FROM up
			UNION ALL
			SELECT FROM audit.scorecard_group WHERE id = @id AND scorecard_id = @scorecard_id AND NOT EXISTS (SELECT FROM up)`,
			pgx.NamedArgs{"id": g.ID, "scorecard_id": id, "name": g.Name, "position": toPosition(i)})

		for j := range g.Criteria {
			queueCriterion(batch, id, &g.ID, toPosition(j), &g.Criteria[j])
		}
	}

	return execBatch(ctx, tx, batch, true)
}

// queueCriterion upserts c with its options; groupID is nil for a loose criterion.
func queueCriterion(batch *pgx.Batch, scorecardID int32, groupID *uuid.UUID, position int16, c *model.Criterion) {
	var minScore, maxScore *int16
	if c.Type == model.CriterionTypeScore {
		minScore, maxScore = &c.Min, &c.Max
	}

	batch.Queue(`WITH up AS (
			INSERT INTO audit.scorecard_criterion AS c (id, scorecard_id, group_id, position, type, text,
				description, required, critical, allow_na, min_score, max_score, weight, comment_required,
				comment_threshold)
			VALUES (@id, @scorecard_id, @group_id, @position, @type, @text, @description, @required,
				@critical, @allow_na, @min_score, @max_score, @weight, @comment_required, @comment_threshold)
			ON CONFLICT (id) DO UPDATE SET group_id = excluded.group_id, position = excluded.position,
				type = excluded.type, text = excluded.text, description = excluded.description,
				required = excluded.required, critical = excluded.critical,
				allow_na = excluded.allow_na, min_score = excluded.min_score, max_score = excluded.max_score,
				weight = excluded.weight, comment_required = excluded.comment_required,
				comment_threshold = excluded.comment_threshold
			WHERE c.scorecard_id = excluded.scorecard_id
				AND (c.group_id, c.position, c.type, c.text, c.description, c.required, c.critical, c.allow_na,
					c.min_score, c.max_score, c.weight, c.comment_required, c.comment_threshold)
				IS DISTINCT FROM (excluded.group_id, excluded.position, excluded.type, excluded.text,
					excluded.description, excluded.required, excluded.critical, excluded.allow_na,
					excluded.min_score, excluded.max_score, excluded.weight, excluded.comment_required,
					excluded.comment_threshold)
			RETURNING 1)
		SELECT FROM up
		UNION ALL
		SELECT FROM audit.scorecard_criterion WHERE id = @id AND scorecard_id = @scorecard_id AND NOT EXISTS (SELECT FROM up)`,
		pgx.NamedArgs{
			"id": c.ID, "scorecard_id": scorecardID, "group_id": groupID, "position": position, "type": c.Type,
			"text": c.Text, "description": nullIfZero(c.Description), "required": c.Required,
			"critical": c.Critical, "allow_na": c.AllowNA, "min_score": minScore,
			"max_score": maxScore, "weight": c.Weight, "comment_required": c.CommentRequired,
			"comment_threshold": c.CommentThreshold,
		})

	for k, o := range c.Options {
		// An existing option is ours when its current criterion is; it may move to another criterion of the form.
		batch.Queue(`WITH up AS (
				INSERT INTO audit.scorecard_criterion_option AS o (id, criterion_id, position, name, score, comment_required)
				VALUES (@id, @criterion_id, @position, @name, @score, @comment_required)
				ON CONFLICT (id) DO UPDATE SET criterion_id = excluded.criterion_id, position = excluded.position,
					name = excluded.name, score = excluded.score, comment_required = excluded.comment_required
				WHERE EXISTS (SELECT FROM audit.scorecard_criterion c
						WHERE c.id = o.criterion_id AND c.scorecard_id = @scorecard_id)
					AND (o.criterion_id, o.position, o.name, o.score, o.comment_required)
					IS DISTINCT FROM (excluded.criterion_id, excluded.position, excluded.name, excluded.score,
						excluded.comment_required)
				RETURNING 1)
			SELECT FROM up
			UNION ALL
			SELECT FROM audit.scorecard_criterion_option o JOIN audit.scorecard_criterion c ON c.id = o.criterion_id
			WHERE o.id = @id AND c.scorecard_id = @scorecard_id AND NOT EXISTS (SELECT FROM up)`,
			pgx.NamedArgs{
				"id": o.ID, "criterion_id": c.ID, "scorecard_id": scorecardID, "position": toPosition(k),
				"name": o.Name, "score": o.Score, "comment_required": o.CommentRequired,
			})
	}
}

// toPosition clamps a slice index to the smallint column; Validate keeps forms far below the limit.
func toPosition(i int) int16 {
	return int16(min(max(i, 0), math.MaxInt16))
}

// execBatch runs the batch; with eachRow every statement must touch exactly one row,
// a statement that touched none hit an id of another scorecard.
func execBatch(ctx context.Context, tx querier, batch *pgx.Batch, eachRow bool) error {
	br := tx.SendBatch(ctx, batch)

	for range batch.Len() {
		tag, err := br.Exec()
		if err != nil {
			_ = br.Close()

			return ParseError(err)
		}

		if eachRow && tag.RowsAffected() != 1 {
			_ = br.Close()

			return errScorecardForeignID
		}
	}

	return ParseError(br.Close())
}

// replaceScorecardTeams binds the scorecard, bound to the teams before, to exactly teamIDs, each a team of the same domain.
// Only the difference is written, new rows first: deleting and inserting the row of a kept team again deadlocks with a
// delete of that team.
func replaceScorecardTeams(ctx context.Context, tx querier, domainID int64, id int32, before, teamIDs []int64) error {
	if added := addedIDs(before, teamIDs); len(added) > 0 {
		tag, err := tx.Exec(ctx, `INSERT INTO audit.scorecard_team (scorecard_id, team_id, domain_id)
			SELECT @id, t.id, t.domain_id FROM call_center.cc_team t
			WHERE t.id = ANY(@team_ids) AND t.domain_id = @domain_id`,
			pgx.NamedArgs{"id": id, "team_ids": added, "domain_id": domainID})
		if err != nil {
			return parseScorecardError(err)
		}

		if tag.RowsAffected() != int64(len(added)) {
			return errScorecardTeamUnknown
		}
	}

	_, err := tx.Exec(ctx, `DELETE FROM audit.scorecard_team
		WHERE scorecard_id = $1 AND team_id <> ALL(coalesce($2::bigint[], '{}'))`, id, teamIDs)

	return ParseError(err)
}

func nullIfZero[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}

	return &v
}
