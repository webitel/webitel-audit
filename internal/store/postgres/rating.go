package postgres

import (
	"context"
	stderrors "errors"
	"slices"
	"time"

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

const ratingObjClass = "rating"

var ratingUniqueConstraints = []string{"rating_interaction_key", "rating_call_root_user_udx"}

const defaultRatingSort = "id"

var (
	errRatingNotFound     = errors.NotFound("rating not found", errors.WithID("audit.rating.not_found"))
	errRatingCallNotFound = errors.NotFound("call not found", errors.WithID("audit.rating.call_not_found"))
	errRatingChatNotFound = errors.NotFound("chat period not found", errors.WithID("audit.rating.chat_not_found"))

	errRatingScorecardUnavailable = failedPrecondition("scorecard is disabled", "scorecard_unavailable")
	errRatingScorecardType        = failedPrecondition("scorecard is not meant for this interaction type",
		"scorecard_type")
	errRatingCallNotEvaluable = failedPrecondition("call leg has no operator to rate", "call_not_evaluable")
	errRatingChatActive       = failedPrecondition("chat period is still active, rate it once the operator has left",
		"chat_active")
	errRatingChatBot         = failedPrecondition("chat period belongs to a bot, rate an operator period", "chat_bot")
	errRatingChatNotOperator = failedPrecondition("chat period does not belong to an operator", "chat_not_operator")
	errRatingChatOperator    = failedPrecondition("the operator of the chat period is not a known user",
		"chat_operator_unknown")
)

func failedPrecondition(msg, reason string) error {
	return errors.New(msg, errors.WithCode(codes.FailedPrecondition), errors.WithID("audit.rating."+reason))
}

var ratingSortable = map[string]string{
	"id":             "r.id",
	"created_at":     "r.created_at",
	"updated_at":     "r.updated_at",
	"score_required": "r.score_required",
	"score_optional": "r.score_optional",
}

const fieldAnswers = "answers"

var (
	ratingFields = []string{
		"id", "created_at", "created_by", "updated_at", "updated_by", "scorecard", "rated_user", "score_required",
		"score_optional", "comment", "interaction", "interaction_created_at", "select_yes_count", "critical_count",
		fieldAnswers, fieldItems,
	}
	ratingDefaultFields = slices.DeleteFunc(slices.Clone(ratingFields),
		func(f string) bool { return f == fieldAnswers || f == fieldItems })
	ratingAllParts = []string{fieldAnswers, fieldItems}
)

type RatingStore struct {
	pm *pgw.PoolManager
}

var _ store.RatingStore = (*RatingStore)(nil)

func NewRatingStore(pm *pgw.PoolManager) *RatingStore {
	return &RatingStore{pm: pm}
}

func (s *RatingStore) Create(ctx context.Context, domainID int64, in *model.Rating) (*model.RatingView, error) {
	var out *model.RatingView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		// The row lock serializes with Patch of the scorecard, so the snapshot and editable=false describe the form that is scored.
		if _, err := lockScorecard(ctx, tx, domainID, in.ScorecardID, nil, 0); err != nil {
			return err
		}

		form, err := readOne(ctx, tx, domainID, in.ScorecardID, nil)
		if err != nil {
			return err
		}

		if !form.Enabled {
			return errRatingScorecardUnavailable
		}

		if !slices.Contains(form.Types, in.InteractionType) {
			return errRatingScorecardType
		}

		res, err := model.Score(&form.Scorecard, in.Answers)
		if err != nil {
			return err
		}

		snapshotID, _, err := takeSnapshot(ctx, tx, domainID, &form.Scorecard)
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `UPDATE audit.scorecard SET editable = false WHERE id = $1 AND domain_id = $2 AND editable`,
			in.ScorecardID, domainID); err != nil {
			return ParseError(err)
		}

		var id int64

		err = tx.QueryRow(ctx, `INSERT INTO audit.rating (domain_id, scorecard_id, snapshot_id, interaction_type,
				interaction_id, interaction_parent_id, interaction_created_at, rated_user_id, comment, score_required,
				score_optional, select_yes_count, critical_count, created_by, updated_by)
			VALUES (@domain_id, @scorecard_id, @snapshot_id, @interaction_type, @interaction_id, @interaction_parent_id,
				@interaction_created_at, @rated_user_id, @comment, @score_required, @score_optional, @select_yes_count,
				@critical_count, @created_by, @created_by)
			RETURNING id`, pgx.NamedArgs{
			"domain_id": domainID, "scorecard_id": in.ScorecardID, "snapshot_id": snapshotID,
			"interaction_type": in.InteractionType, "interaction_id": in.InteractionID,
			"interaction_parent_id": nullIfZero(in.InteractionParentID), "interaction_created_at": in.InteractionCreatedAt,
			"rated_user_id": nullIfZero(in.RatedUserID),
			"comment":       nullIfEmpty(in.Comment), "score_required": res.ScoreRequired, "score_optional": res.ScoreOptional,
			"select_yes_count": res.SelectYesCount, "critical_count": res.CriticalCount, "created_by": in.CreatedBy,
		}).Scan(&id)
		if err != nil {
			return parseRatingError(err)
		}

		if err := writeAnswers(ctx, tx, id, in.Answers); err != nil {
			return err
		}

		out, err = readRating(ctx, tx, domainID, id, nil, store.AccessRead, ratingAllParts)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (s *RatingStore) Read(ctx context.Context, domainID, id int64, author *store.AuthorFilter) (*model.RatingView, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return nil, ParseError(err)
	}

	return snapshotRead(ctx, db, func(q querier) (*model.RatingView, error) {
		return readRating(ctx, q, domainID, id, author, store.AccessRead, ratingAllParts)
	})
}

func (s *RatingStore) Search(
	ctx context.Context, domainID int64, params *model.RatingSearch, author *store.AuthorFilter,
) ([]*model.RatingView, bool, error) {
	db, err := s.pm.StandbyPreferred()
	if err != nil {
		return nil, false, ParseError(err)
	}

	paging := util.NewPaging(params.Size, params.Page)

	items, err := snapshotRead(ctx, db, func(q querier) ([]*model.RatingView, error) {
		return searchRatings(ctx, q, domainID, params, author, store.AccessRead, paging)
	})
	if err != nil {
		return nil, false, err
	}

	items, next := util.ResolvePaging(paging, items)

	return items, next, nil
}

func (s *RatingStore) Update(
	ctx context.Context, domainID, id int64, author *store.AuthorFilter,
	mutate func(r *model.Rating) error,
) (*model.RatingView, error) {
	var out *model.RatingView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		if err := lockRating(ctx, tx, domainID, id, author, store.AccessUpdate); err != nil {
			return err
		}

		current, err := readRating(ctx, tx, domainID, id, nil, store.AccessRead, ratingAllParts)
		if err != nil {
			return err
		}

		before := slices.Clone(current.Answers)

		next := &current.Rating
		if err := mutate(next); err != nil {
			return err
		}

		// Unchanged answers are neither checked nor rewritten, so a comment fix keeps the stored score of a copied rating.
		answersChanged := !model.SameAnswers(before, next.Answers)
		if answersChanged {
			if next.ScoreResult, err = model.Score(current.Snapshot, next.Answers); err != nil {
				return err
			}
		}

		_, err = tx.Exec(ctx, `UPDATE audit.rating SET comment = @comment, updated_by = @updated_by, updated_at = now(),
				score_required = @score_required, score_optional = @score_optional,
				select_yes_count = @select_yes_count, critical_count = @critical_count
			WHERE id = @id AND domain_id = @domain_id`, pgx.NamedArgs{
			"id": id, "domain_id": domainID, "comment": nullIfEmpty(next.Comment), "updated_by": nullIfZero(next.UpdatedBy),
			"score_required": next.ScoreRequired, "score_optional": next.ScoreOptional,
			"select_yes_count": next.SelectYesCount, "critical_count": next.CriticalCount,
		})
		if err != nil {
			return ParseError(err)
		}

		if answersChanged {
			if err := syncAnswers(ctx, tx, id, before, next.Answers); err != nil {
				return err
			}
		}

		out, err = readRating(ctx, tx, domainID, id, nil, store.AccessRead, ratingAllParts)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Delete removes the rating; the scorecard stays not editable.
func (s *RatingStore) Delete(ctx context.Context, domainID, id int64, author *store.AuthorFilter) (*model.RatingView, error) {
	var out *model.RatingView

	err := inTx(ctx, s.pm, func(tx pgx.Tx) error {
		if err := lockRating(ctx, tx, domainID, id, author, store.AccessDelete); err != nil {
			return err
		}

		var err error
		if out, err = readRating(ctx, tx, domainID, id, nil, store.AccessRead, ratingAllParts); err != nil {
			return err
		}

		_, err = tx.Exec(ctx, `DELETE FROM audit.rating WHERE id = $1 AND domain_id = $2`, id, domainID)

		return ParseError(err)
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func authorFilter(a *store.AuthorFilter, access int) squirrel.Sqlizer {
	return squirrel.Expr(`(r.created_by = ?::bigint OR EXISTS (SELECT 1 FROM directory.wbt_class c
		JOIN directory.wbt_default_acl a ON a.object = c.id
		JOIN directory.wbt_auth a2 ON a2.id = a.grantor
		LEFT JOIN directory.wbt_auth_member am ON am.role_id = a2.id
		LEFT JOIN directory.wbt_auth a3 ON a3.id = am.member_id AND a3.can_login
		WHERE c.name = '`+ratingObjClass+`' AND c.dc = r.domain_id AND a.access & ?::int = ?::int AND a.subject = ANY(?::bigint[])
			AND CASE WHEN a2.can_login THEN a2.id ELSE a3.id END = r.created_by))`,
		a.UserID, access, access, a.Roles)
}

func lockRating(ctx context.Context, tx querier, domainID, id int64, author *store.AuthorFilter, access int) error {
	q := psql.Select("1").From("audit.rating r").
		Where("r.id = ? AND r.domain_id = ?", id, domainID).
		Suffix("FOR UPDATE OF r")
	if author != nil {
		q = q.Where(authorFilter(author, access))
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return err
	}

	var one int
	if err := tx.QueryRow(ctx, sql, args...).Scan(&one); err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			return errRatingNotFound
		}

		return ParseError(err)
	}

	return nil
}

func parseRatingError(err error) error {
	var pgErr *pgconn.PgError
	if stderrors.As(err, &pgErr) && slices.Contains(ratingUniqueConstraints, pgErr.ConstraintName) {
		return errors.New("interaction is already rated",
			errors.WithCode(codes.AlreadyExists), errors.WithID("audit.rating.already_rated"), errors.WithCause(err))
	}

	return ParseError(err)
}

func syncAnswers(ctx context.Context, tx querier, ratingID int64, before, answers []model.Answer) error {
	prev := make(map[uuid.UUID]model.Answer, len(before))
	for _, a := range before {
		prev[a.CriterionID] = a
	}

	// Never nil: ANY(NULL) would match no row and keep every old answer.
	keep := make([]uuid.UUID, 0, len(answers))

	var changed []model.Answer

	for _, a := range answers {
		if !a.NA && a.Score == nil {
			continue
		}

		keep = append(keep, a.CriterionID)

		if p, ok := prev[a.CriterionID]; !ok || !p.SameAs(a) {
			changed = append(changed, a)
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM audit.rating_answer WHERE rating_id = $1 AND NOT criterion_id = ANY($2::uuid[])`,
		ratingID, keep); err != nil {
		return ParseError(err)
	}

	return writeAnswers(ctx, tx, ratingID, changed)
}

// An answer that is neither scored nor N/A has no row.
func writeAnswers(ctx context.Context, tx querier, ratingID int64, answers []model.Answer) error {
	batch := &pgx.Batch{}

	for _, a := range answers {
		if !a.NA && a.Score == nil {
			continue
		}

		batch.Queue(`INSERT INTO audit.rating_answer (rating_id, criterion_id, score, na, comment, updated_at, updated_by)
			VALUES (@rating_id, @criterion_id, @score, @na, @comment, @updated_at, @updated_by)
			ON CONFLICT (rating_id, criterion_id) DO UPDATE SET score = excluded.score, na = excluded.na,
				comment = excluded.comment, updated_at = excluded.updated_at, updated_by = excluded.updated_by`, pgx.NamedArgs{
			"rating_id": ratingID, "criterion_id": a.CriterionID, "score": a.Score, "na": a.NA,
			"comment": nullIfEmpty(a.Comment), "updated_at": nullIfZeroTime(a.UpdatedAt), "updated_by": nullIfZero(a.UpdatedBy),
		})
	}

	if batch.Len() == 0 {
		return nil
	}

	return execBatch(ctx, tx, batch, false)
}

func readRating(
	ctx context.Context, db querier, domainID, id int64, author *store.AuthorFilter, access int, parts []string,
) (*model.RatingView, error) {
	items, err := searchRatings(ctx, db, domainID,
		&model.RatingSearch{IDs: []int64{id}, Fields: append(slices.Clone(ratingDefaultFields), parts...)},
		author, access, util.NewPaging(1, 1))
	if err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return nil, errRatingNotFound
	}

	return items[0], nil
}

func searchRatings(
	ctx context.Context, db querier, domainID int64, params *model.RatingSearch, author *store.AuthorFilter,
	access int, paging util.Paging,
) ([]*model.RatingView, error) {
	fields, err := util.ParseFields(params.Fields, ratingFields, ratingDefaultFields)
	if err != nil {
		return nil, err
	}

	sql, args, err := buildRatingSearch(domainID, params, author, access, paging)
	if err != nil {
		return nil, err
	}

	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, ParseError(err)
	}

	items, err := pgx.CollectRows(rows, scanRating)
	if err != nil {
		return nil, ParseError(err)
	}

	if len(items) == 0 {
		return items, nil
	}

	if err := loadRatingParts(ctx, db, items, fields); err != nil {
		return nil, ParseError(err)
	}

	return items, nil
}

func buildRatingSearch(
	domainID int64, p *model.RatingSearch, author *store.AuthorFilter, access int, paging util.Paging,
) (string, []any, error) {
	q := psql.Select(
		"r.id", "r.domain_id", "r.scorecard_id", "r.snapshot_id", "r.interaction_type", "r.interaction_id",
		"r.interaction_created_at",
		"coalesce(r.rated_user_id, 0)", "coalesce(r.comment, '')", "r.score_required::float8", "r.score_optional::float8",
		"r.select_yes_count", "r.critical_count", "r.created_at", "coalesce(r.created_by, 0)", "coalesce(uc.name, uc.username)",
		"r.updated_at", "coalesce(r.updated_by, 0)", "coalesce(uu.name, uu.username)", "s.name", "ur.name",
	).
		From("audit.rating r").
		Join("audit.scorecard s ON s.id = r.scorecard_id AND s.domain_id = r.domain_id").
		LeftJoin("directory.wbt_user uc ON uc.id = r.created_by").
		LeftJoin("directory.wbt_user uu ON uu.id = r.updated_by").
		LeftJoin("directory.wbt_user ur ON ur.id = r.rated_user_id").
		Where("r.domain_id = ?", domainID).
		Limit(paging.Limit()).
		Offset(paging.Offset())

	if author != nil {
		q = q.Where(authorFilter(author, access))
	}

	if p.Q != "" {
		q = q.Where("r.comment ILIKE ?", likePattern(p.Q))
	}

	if len(p.IDs) > 0 {
		q = q.Where("r.id = ANY(?::bigint[])", p.IDs)
	}

	if len(p.Types) > 0 {
		q = q.Where("r.interaction_type = ANY(?::smallint[])", p.Types)
	}

	if len(p.InteractionIDs) > 0 {
		q = q.Where("r.interaction_id = ANY(?::uuid[])", p.InteractionIDs)
	}

	// bigint: an id out of the int range of the column finds nothing instead of failing.
	if len(p.ScorecardIDs) > 0 {
		q = q.Where("r.scorecard_id = ANY(?::bigint[])", p.ScorecardIDs)
	}

	if len(p.RatedUserIDs) > 0 {
		q = q.Where("r.rated_user_id = ANY(?::bigint[])", p.RatedUserIDs)
	}

	if !p.CreatedAtFrom.IsZero() {
		q = q.Where("r.created_at >= ?", p.CreatedAtFrom)
	}

	if !p.CreatedAtTo.IsZero() {
		q = q.Where("r.created_at <= ?", p.CreatedAtTo)
	}

	sort := p.Sort
	if sort == "" {
		sort = defaultRatingSort
	}

	orderBy, err := util.ParseSort(sort, ratingSortable)
	if err != nil {
		return "", nil, err
	}

	return q.OrderBy(orderBy...).OrderBy("r.id").ToSql()
}

func scanRating(row pgx.CollectableRow) (*model.RatingView, error) {
	var (
		out                                 model.RatingView
		creatorName, updaterName, ratedName *string
		ratedUserID                         int64
	)

	err := row.Scan(&out.ID, &out.DomainID, &out.ScorecardID, &out.SnapshotID, &out.InteractionType, &out.InteractionID,
		&out.InteractionCreatedAt,
		&ratedUserID, &out.Comment, &out.ScoreRequired, &out.ScoreOptional, &out.SelectYesCount, &out.CriticalCount,
		&out.CreatedAt, &out.CreatedBy, &creatorName, &out.UpdatedAt, &out.UpdatedBy, &updaterName,
		&out.Scorecard.Name, &ratedName)
	if err != nil {
		return nil, err
	}

	out.Scorecard.ID = int64(out.ScorecardID)
	out.RatedUserID = ratedUserID
	out.Creator = lookup(out.CreatedBy, creatorName)
	out.Updater = lookup(out.UpdatedBy, updaterName)
	out.RatedUser = lookup(ratedUserID, ratedName)

	return &out, nil
}

func loadRatingParts(ctx context.Context, db querier, items []*model.RatingView, fields []string) error {
	byID := make(map[int64]*model.RatingView, len(items))
	ids := make([]int64, 0, len(items))

	for _, it := range items {
		byID[it.ID] = it
		ids = append(ids, it.ID)
	}

	args := pgx.NamedArgs{"ids": ids}

	if slices.Contains(fields, fieldAnswers) {
		rows, err := db.Query(ctx, `SELECT a.rating_id, a.criterion_id, a.score, a.na, coalesce(a.comment, ''),
				a.updated_at, coalesce(a.updated_by, 0), coalesce(u.name, u.username)
			FROM audit.rating_answer a
				LEFT JOIN directory.wbt_user u ON u.id = a.updated_by
			WHERE a.rating_id = ANY(@ids)
			ORDER BY a.rating_id, a.criterion_id`, args)
		if err != nil {
			return err
		}

		var (
			owner       int64
			a           model.Answer
			score       *float32
			updatedAt   *time.Time
			updaterName *string
		)

		_, err = pgx.ForEachRow(rows, []any{&owner, &a.CriterionID, &score, &a.NA, &a.Comment, &updatedAt, &a.UpdatedBy, &updaterName},
			func() error {
				a.Score = score
				a.UpdatedAt = time.Time{}

				if updatedAt != nil {
					a.UpdatedAt = *updatedAt
				}

				v := byID[owner]
				v.Answers = append(v.Answers, a)

				if a.UpdatedBy != 0 {
					if v.AnswerUpdaters == nil {
						v.AnswerUpdaters = make(map[int64]*model.Lookup)
					}

					v.AnswerUpdaters[a.UpdatedBy] = lookup(a.UpdatedBy, updaterName)
				}

				return nil
			})
		if err != nil {
			return err
		}
	}

	if slices.Contains(fields, fieldItems) {
		rows, err := db.Query(ctx, `SELECT r.id, sn.content::text
			FROM audit.rating r JOIN audit.scorecard_snapshot sn ON sn.id = r.snapshot_id AND sn.domain_id = r.domain_id
			WHERE r.id = ANY(@ids)`, args)
		if err != nil {
			return err
		}

		var (
			owner   int64
			content string
		)

		_, err = pgx.ForEachRow(rows, []any{&owner, &content}, func() error {
			form, err := model.ScorecardFromSnapshot([]byte(content))
			if err != nil {
				return err
			}

			byID[owner].Snapshot = form

			return nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func nullIfZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t
}
