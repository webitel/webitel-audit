package postgres

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"slices"
	"time"

	"github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/infra/pgw"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-audit/internal/model"
	"github.com/webitel/webitel-audit/internal/store"
	"github.com/webitel/webitel-audit/internal/store/util"
)

const (
	planDuplicateNameConstraint = "plan_domain_name_key"
	planScorecardFKConstraint   = "plan_scorecard_fk"
	planUserFKConstraint        = "plan_evaluator_user_user_id_fkey"
	planTeamFKConstraint        = "plan_evaluator_team_team_id_fkey"
	defaultPlanSort             = "-created_at"
)

var (
	errPlanNotFound          = errors.NotFound("plan not found", errors.WithID("audit.plan.not_found"))
	errPlanScorecardDisabled = errors.New("scorecard of an enabled plan must be enabled",
		errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.plan.scorecard_disabled"))
	errPlanEvaluatorUnknown = errors.InvalidArgument("evaluator user or team is unknown in this domain",
		errors.WithID("audit.plan.evaluator_unknown"))
	errPlanNoActiveEvaluators = errors.New("an enabled plan needs a team or a user that is not deleted",
		errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.plan.no_active_evaluators"))
)

var planSortable = map[string]string{
	"id":          "p.id",
	"name":        "p.name",
	"description": "p.description",
	"priority":    "p.priority",
	"enabled":     "p.enabled",
	"scorecard":   "sc.name",
	"created_at":  "p.created_at",
	"updated_at":  "p.updated_at",
}

// Field names of PlanSearch.Fields; only these two change what is loaded.
const (
	fieldEvaluators = "evaluators"
	fieldConditions = "conditions"
)

var (
	planFields = []string{
		"id", "name", "description", "enabled", "enabled_at", "types", "priority", "volume_percent", "due_in_sec",
		"scorecard", "allow_other_scorecard", "transcribe", "created_at", "created_by", "updated_at", "updated_by",
		"pending_count", "overdue_count", "completed_count", "skipped_count", fieldEvaluators, fieldConditions,
	}
	planDefaultFields = slices.DeleteFunc(slices.Clone(planFields),
		func(f string) bool { return f == fieldConditions })
)

// PlanStore implements store.PlanStore on the audit schema.
type PlanStore struct {
	pm *pgw.PoolManager
}

var _ store.PlanStore = (*PlanStore)(nil)

func NewPlanStore(pm *pgw.PoolManager) *PlanStore {
	return &PlanStore{pm: pm}
}

func (s *PlanStore) Create(
	ctx context.Context, domainID int64, in *model.Plan, rbac *store.RBAC,
) (*model.PlanView, error) {
	var out *model.PlanView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		if err := checkPlanScorecard(ctx, tx, domainID, in, rbac, in.Enabled); err != nil {
			return err
		}

		conditions, err := json.Marshal(in.Conditions)
		if err != nil {
			return err
		}

		enabledAt := squirrel.Expr("NULL")
		if in.Enabled {
			enabledAt = squirrel.Expr("now()")
		}

		sql, args, err := psql.Insert("audit.plan").
			Columns("domain_id", "name", "description", "types", "priority", "enabled", "enabled_at", "conditions",
				"volume_percent", "due_in", "scorecard_id", "allow_other_scorecard", "transcribe", "created_by", "updated_by").
			Values(domainID, in.Name, nullIfZero(in.Description), in.Types, in.Priority, in.Enabled, enabledAt,
				string(conditions), in.VolumePercent, in.DueIn, in.ScorecardID, in.AllowOtherScorecard, in.Transcribe,
				nullIfZero(in.CreatedBy), nullIfZero(in.CreatedBy)).
			Suffix("RETURNING id").
			ToSql()
		if err != nil {
			return err
		}

		var id int64
		if err := tx.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			return parsePlanError(err)
		}

		if err := replaceEvaluators(ctx, tx, domainID, id, &model.Plan{}, in); err != nil {
			return err
		}

		out, err = readPlan(ctx, tx, domainID, id, planFields)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Get returns the plan with every field when fields is empty.
func (s *PlanStore) Get(ctx context.Context, domainID, id int64, fields []string) (*model.PlanView, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return nil, ParseError(err)
	}

	if len(fields) == 0 {
		fields = planFields
	}

	return snapshotRead(ctx, db, func(q querier) (*model.PlanView, error) {
		return readPlan(ctx, q, domainID, id, fields)
	})
}

func (s *PlanStore) List(ctx context.Context, domainID int64, params *model.PlanSearch) ([]*model.PlanView, bool, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return nil, false, ParseError(err)
	}

	paging := util.NewPaging(params.Size, params.Page)

	items, err := snapshotRead(ctx, db, func(q querier) ([]*model.PlanView, error) {
		return searchPlans(ctx, q, domainID, params, paging)
	})
	if err != nil {
		return nil, false, err
	}

	items, next := util.ResolvePaging(paging, items)

	return items, next, nil
}

// Patch locks the plan, lets mutate change it and saves the result; mutate sees the plan as stored.
// A change of Enabled is not saved, see SetEnabled.
func (s *PlanStore) Patch(
	ctx context.Context, domainID, id int64, rbac *store.RBAC, mutate func(p *model.Plan) error,
) (*model.PlanView, error) {
	var out *model.PlanView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		if err := lockPlan(ctx, tx, domainID, id); err != nil {
			return err
		}

		current, err := readPlan(ctx, tx, domainID, id, planFields)
		if err != nil {
			return err
		}

		before := current.Clone()
		next := &current.Plan

		if err := mutate(next); err != nil {
			return err
		}

		next.ID = id
		out, err = savePlan(ctx, tx, domainID, &before, next, rbac)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// SetEnabled locks the plan and switches it. Only a switch to On is checked: the scorecard must be enabled and support
// the plan types, and one evaluator must be active.
// TODO(DT-103): removePending is ignored until evaluations are linked to plans.
func (s *PlanStore) SetEnabled(
	ctx context.Context, domainID, id, userID int64, enabled, _ bool,
) (*model.PlanView, error) {
	var out *model.PlanView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		if err := lockPlan(ctx, tx, domainID, id); err != nil {
			return err
		}

		current, err := readPlan(ctx, tx, domainID, id, []string{"enabled", "types", "scorecard"})
		if err != nil {
			return err
		}

		if enabled && !current.Enabled {
			if err := checkPlanScorecard(ctx, tx, domainID, &current.Plan, nil, true); err != nil {
				return err
			}

			if err := checkActiveEvaluators(ctx, tx, id); err != nil {
				return err
			}
		}

		_, err = tx.Exec(ctx, `UPDATE audit.plan
			SET enabled = $3,
			    enabled_at = CASE WHEN NOT enabled AND $3 THEN now() ELSE enabled_at END,
				updated_at = now(),
				updated_by = $4
			WHERE id = $1 AND domain_id = $2`, id, domainID, enabled, nullIfZero(userID))
		if err != nil {
			return parsePlanError(err)
		}

		out, err = readPlan(ctx, tx, domainID, id, planFields)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// savePlan writes in over the locked plan in.ID and reads it back. A change of the scorecard or the types is checked
// against the scorecard only while the plan is enabled; the scorecard is read under rbac only when it is another one.
// Evaluators are written only when they differ from before.
func savePlan(
	ctx context.Context, tx querier, domainID int64, before, in *model.Plan, rbac *store.RBAC,
) (*model.PlanView, error) {
	scorecardChanged := before.ScorecardID != in.ScorecardID
	if !scorecardChanged {
		rbac = nil
	}

	isCheckScorecard := in.RequiresScorecardCheck(before)

	if scorecardChanged || isCheckScorecard {
		if err := checkPlanScorecard(ctx, tx, domainID, in, rbac, isCheckScorecard); err != nil {
			return nil, err
		}
	}

	conditions, err := json.Marshal(in.Conditions)
	if err != nil {
		return nil, err
	}

	sql, args, err := psql.Update("audit.plan").
		Set("name", in.Name).
		Set("description", nullIfZero(in.Description)).
		Set("types", in.Types).
		Set("priority", in.Priority).
		Set("conditions", string(conditions)).
		Set("volume_percent", in.VolumePercent).
		Set("due_in", in.DueIn).
		Set("scorecard_id", in.ScorecardID).
		Set("allow_other_scorecard", in.AllowOtherScorecard).
		Set("transcribe", in.Transcribe).
		Set("updated_at", squirrel.Expr("now()")).
		Set("updated_by", nullIfZero(in.UpdatedBy)).
		Where("id = ? AND domain_id = ?", in.ID, domainID).
		ToSql()
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return nil, parsePlanError(err)
	}

	if !sameIDs(before.EvaluatorUserIDs, in.EvaluatorUserIDs) || !sameIDs(before.EvaluatorTeamIDs, in.EvaluatorTeamIDs) {
		if err := replaceEvaluators(ctx, tx, domainID, in.ID, before, in); err != nil {
			return nil, err
		}
	}

	return readPlan(ctx, tx, domainID, in.ID, planFields)
}

func (s *PlanStore) Delete(ctx context.Context, domainID, id int64) error {
	db, err := s.pm.Primary()
	if err != nil {
		return ParseError(err)
	}

	tag, err := db.Exec(ctx, `DELETE FROM audit.plan WHERE id = $1 AND domain_id = $2`, id, domainID)
	if err != nil {
		return ParseError(err)
	}

	if tag.RowsAffected() == 0 {
		return errPlanNotFound
	}

	return nil
}

func lockPlan(ctx context.Context, tx querier, domainID, id int64) error {
	var one int

	err := tx.QueryRow(ctx, `SELECT 1 FROM audit.plan WHERE id = $1 AND domain_id = $2 FOR NO KEY UPDATE`, id, domainID).Scan(&one)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errPlanNotFound
	}

	return ParseError(err)
}

// checkPlanScorecard holds a share lock on the plan's scorecard until the commit, so the scorecard cannot change its
// types or be disabled in between. It checks that the scorecard exists and, when checkTypes is set, that it supports the
// plan types.
// A scorecard that rbac hides is reported as unknown.
func checkPlanScorecard(
	ctx context.Context, tx querier, domainID int64, p *model.Plan, rbac *store.RBAC, checkTypes bool,
) error {
	q := psql.Select("s.enabled", "s.types").From("audit.scorecard s").
		Where("s.id = ? AND s.domain_id = ?", p.ScorecardID, domainID).
		Suffix("FOR SHARE OF s")
	if rbac != nil {
		q = q.Where(rbacFilter(rbac, store.AccessRead))
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return err
	}

	var (
		scEnabled bool
		scTypes   []model.InteractionType
	)

	err = tx.QueryRow(ctx, sql, args...).Scan(&scEnabled, &scTypes)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return model.ErrPlanScorecardUnknown
	}

	if err != nil {
		return ParseError(err)
	}

	if !checkTypes {
		return nil
	}

	if err := p.CheckScorecardTypes(scTypes); err != nil {
		return err
	}

	if !scEnabled {
		return errPlanScorecardDisabled
	}

	return nil
}

// replaceEvaluators binds the plan to exactly the users and teams of in, each of the same domain; deleted users do not
// count. Only the difference from before is written, new rows first: deleting and inserting the row of a kept evaluator
// again deadlocks with a delete of that user or team.
func replaceEvaluators(ctx context.Context, tx querier, domainID, id int64, before, in *model.Plan) error {
	newUsers := addedIDs(before.EvaluatorUserIDs, in.EvaluatorUserIDs)
	newTeams := addedIDs(before.EvaluatorTeamIDs, in.EvaluatorTeamIDs)

	args := pgx.NamedArgs{
		"id": id, "domain_id": domainID, "new_users": newUsers, "new_teams": newTeams,
		"user_ids": in.EvaluatorUserIDs, "team_ids": in.EvaluatorTeamIDs,
	}

	if len(newUsers) > 0 {
		tag, err := tx.Exec(ctx, `INSERT INTO audit.plan_evaluator_user (plan_id, user_id, domain_id)
			SELECT @id, u.id, u.dc FROM directory.wbt_user u
			WHERE u.id = ANY(@new_users) AND u.dc = @domain_id AND u.deleted_at IS NULL`, args)
		if err != nil {
			return parsePlanError(err)
		}

		if tag.RowsAffected() != int64(len(newUsers)) {
			return errPlanEvaluatorUnknown
		}
	}

	if len(newTeams) > 0 {
		tag, err := tx.Exec(ctx, `INSERT INTO audit.plan_evaluator_team (plan_id, team_id, domain_id)
			SELECT @id, t.id, t.domain_id FROM call_center.cc_team t
			WHERE t.id = ANY(@new_teams) AND t.domain_id = @domain_id`, args)
		if err != nil {
			return parsePlanError(err)
		}

		if tag.RowsAffected() != int64(len(newTeams)) {
			return errPlanEvaluatorUnknown
		}
	}

	_, err := tx.Exec(ctx, `DELETE FROM audit.plan_evaluator_user
		WHERE plan_id = @id AND user_id <> ALL(coalesce(@user_ids::bigint[], '{}'))`, args)
	if err != nil {
		return ParseError(err)
	}

	_, err = tx.Exec(ctx, `DELETE FROM audit.plan_evaluator_team
		WHERE plan_id = @id AND team_id <> ALL(coalesce(@team_ids::bigint[], '{}'))`, args)

	return ParseError(err)
}

// checkActiveEvaluators refuses to enable a plan whose evaluators are all deleted users.
func checkActiveEvaluators(ctx context.Context, tx querier, id int64) error {
	var active bool

	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit.plan_evaluator_team WHERE plan_id = $1)
		OR EXISTS (SELECT 1 FROM audit.plan_evaluator_user e JOIN directory.wbt_user u ON u.id = e.user_id
			WHERE e.plan_id = $1 AND u.deleted_at IS NULL)`, id).Scan(&active)
	if err != nil {
		return ParseError(err)
	}

	if !active {
		return errPlanNoActiveEvaluators
	}

	return nil
}

// parsePlanError gives the duplicate plan name and the unknown references their own ids, the rest goes through ParseError.
func parsePlanError(err error) error {
	var pgErr *pgconn.PgError
	if !stderrors.As(err, &pgErr) {
		return ParseError(err)
	}

	switch pgErr.ConstraintName {
	case planDuplicateNameConstraint:
		return errors.New("plan with this name already exists",
			errors.WithCode(errors.Code(ParseError(err))), errors.WithID("audit.plan.name_exists"), errors.WithCause(err))
	case planScorecardFKConstraint:
		return errors.Wrap(model.ErrPlanScorecardUnknown, errors.WithCause(err))
	case planUserFKConstraint, planTeamFKConstraint:
		return errors.Wrap(errPlanEvaluatorUnknown, errors.WithCause(err))
	}

	return ParseError(err)
}

func readPlan(ctx context.Context, db querier, domainID, id int64, fields []string) (*model.PlanView, error) {
	items, err := searchPlans(ctx, db, domainID, &model.PlanSearch{IDs: []int64{id}, Fields: fields}, util.NewPaging(1, 1))
	if err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return nil, errPlanNotFound
	}

	return items[0], nil
}

// searchPlans fetches paging.Limit() rows (one more than a page) and the evaluators when Fields ask for them.
func searchPlans(
	ctx context.Context, db querier, domainID int64, params *model.PlanSearch, paging util.Paging,
) ([]*model.PlanView, error) {
	fields, err := util.ParseFields(params.Fields, planFields, planDefaultFields)
	if err != nil {
		return nil, err
	}

	sql, args, err := buildPlanSearch(domainID, params, slices.Contains(fields, fieldConditions), paging)
	if err != nil {
		return nil, err
	}

	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, ParseError(err)
	}

	items, err := pgx.CollectRows(rows, scanPlan)
	if err != nil {
		return nil, ParseError(err)
	}

	if len(items) == 0 || !slices.Contains(fields, fieldEvaluators) {
		return items, nil
	}

	if err := loadEvaluators(ctx, db, items); err != nil {
		return nil, ParseError(err)
	}

	return items, nil
}

// TODO(DT-101): the counters are 0 until evaluations are linked to plans.
func buildPlanSearch(domainID int64, p *model.PlanSearch, conditions bool, paging util.Paging) (string, []any, error) {
	conditionsColumn := "NULL::jsonb"
	if conditions {
		conditionsColumn = "p.conditions"
	}

	q := psql.Select(
		"p.id", "p.domain_id", "p.name", "coalesce(p.description, '')", "p.types", "p.priority", "p.enabled",
		"p.enabled_at", conditionsColumn, "p.volume_percent", "p.due_in", "p.scorecard_id", "sc.name",
		"p.allow_other_scorecard", "p.transcribe", "p.created_at", "p.created_by", "coalesce(uc.name, uc.username)",
		"p.updated_at", "coalesce(p.updated_by, 0)", "coalesce(uu.name, uu.username)",
		"0 AS pending_count", "0 AS overdue_count", "0 AS completed_count", "0 AS skipped_count",
	).
		From("audit.plan p").
		Join("audit.scorecard sc ON sc.id = p.scorecard_id AND sc.domain_id = p.domain_id").
		LeftJoin("directory.wbt_user uc ON uc.id = p.created_by").
		LeftJoin("directory.wbt_user uu ON uu.id = p.updated_by").
		Where("p.domain_id = ?", domainID).
		Limit(paging.Limit()).
		Offset(paging.Offset())

	if p.Q != "" {
		q = q.Where("p.name ILIKE ?", likePattern(p.Q))
	}

	if len(p.IDs) > 0 {
		q = q.Where("p.id = ANY(?::bigint[])", p.IDs)
	}

	if len(p.Types) > 0 {
		q = q.Where("p.types && ?::smallint[]", p.Types)
	}

	// bigint[]: an API id above the int range just matches nothing.
	if len(p.ScorecardIDs) > 0 {
		q = q.Where("p.scorecard_id = ANY(?::bigint[])", p.ScorecardIDs)
	}

	if p.Enabled != nil {
		q = q.Where("p.enabled = ?", *p.Enabled)
	}

	sort := p.Sort
	if sort == "" {
		sort = defaultPlanSort
	}

	orderBy, err := util.ParseSort(sort, planSortable)
	if err != nil {
		return "", nil, err
	}

	// The id tiebreaker keeps pages stable when the sort keys repeat.
	return q.OrderBy(orderBy...).OrderBy("p.id").ToSql()
}

func scanPlan(row pgx.CollectableRow) (*model.PlanView, error) {
	var (
		out                      model.PlanView
		dueIn                    pgtype.Interval
		scorecardName            string
		creatorName, updaterName *string
	)

	err := row.Scan(&out.ID, &out.DomainID, &out.Name, &out.Description, &out.Types, &out.Priority, &out.Enabled,
		&out.EnabledAt, &out.Conditions, &out.VolumePercent, &dueIn, &out.ScorecardID, &scorecardName,
		&out.AllowOtherScorecard, &out.Transcribe, &out.CreatedAt, &out.CreatedBy, &creatorName,
		&out.UpdatedAt, &out.UpdatedBy, &updaterName,
		&out.PendingCount, &out.OverdueCount, &out.CompletedCount, &out.SkippedCount)
	if err != nil {
		return nil, err
	}

	out.DueIn = intervalDuration(dueIn)
	out.Scorecard = &model.Lookup{ID: int64(out.ScorecardID), Name: scorecardName}
	out.Creator = lookup(out.CreatedBy, creatorName)
	out.Updater = lookup(out.UpdatedBy, updaterName)

	return &out, nil
}

// intervalDuration reads back an interval written from a time.Duration; a month counts 30 days, as in Postgres.
func intervalDuration(v pgtype.Interval) *time.Duration {
	if !v.Valid {
		return nil
	}

	d := time.Duration(v.Microseconds)*time.Microsecond +
		time.Duration(int64(v.Days)+30*int64(v.Months))*24*time.Hour

	return &d
}

// loadEvaluators fills the evaluator users and teams of items, each list sorted by name; deleted users are left out.
func loadEvaluators(ctx context.Context, db querier, items []*model.PlanView) error {
	byID := make(map[int64]*model.PlanView, len(items))
	ids := make([]int64, 0, len(items))

	for _, it := range items {
		byID[it.ID] = it
		ids = append(ids, it.ID)
	}

	args := pgx.NamedArgs{"ids": ids}

	rows, err := db.Query(ctx, `SELECT e.plan_id, e.user_id, coalesce(u.name, u.username, '')
		FROM audit.plan_evaluator_user e
		JOIN directory.wbt_user u ON u.id = e.user_id
		WHERE e.plan_id = ANY(@ids) AND u.deleted_at IS NULL
		ORDER BY 3, e.user_id`, args)
	if err != nil {
		return err
	}

	var (
		owner int64
		item  model.Lookup
	)

	_, err = pgx.ForEachRow(rows, []any{&owner, &item.ID, &item.Name}, func() error {
		byID[owner].EvaluatorUserIDs = append(byID[owner].EvaluatorUserIDs, item.ID)
		byID[owner].EvaluatorUsers = append(byID[owner].EvaluatorUsers, item)

		return nil
	})
	if err != nil {
		return err
	}

	rows, err = db.Query(ctx, `SELECT e.plan_id, e.team_id, t.name
		FROM audit.plan_evaluator_team e
		JOIN call_center.cc_team t ON t.id = e.team_id
		WHERE e.plan_id = ANY(@ids)
		ORDER BY 3, e.team_id`, args)
	if err != nil {
		return err
	}

	_, err = pgx.ForEachRow(rows, []any{&owner, &item.ID, &item.Name}, func() error {
		byID[owner].EvaluatorTeamIDs = append(byID[owner].EvaluatorTeamIDs, item.ID)
		byID[owner].EvaluatorTeams = append(byID[owner].EvaluatorTeams, item)

		return nil
	})

	return err
}
