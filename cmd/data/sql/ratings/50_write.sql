WITH up AS (
    INSERT INTO audit.rating AS r (id, domain_id, scorecard_id, snapshot_id, interaction_type, interaction_id,
                                   interaction_parent_id, interaction_created_at, rated_user_id, comment,
                                   score_required, score_optional, select_yes_count, critical_count,
                                   created_at, created_by, updated_at, updated_by)
    SELECT x.id, x.domain_id, x.form_id,
           coalesce((SELECT a.snapshot_id FROM audit.rating a WHERE a.id = x.id),
                    (SELECT p.snapshot_id FROM rating_snapshot p WHERE p.scorecard_id = x.form_id)),
           x.interaction_type, x.interaction_id, x.interaction_parent_id, x.interaction_created_at,
           x.rated_user_id, x.comment, x.score_required, x.score_optional, x.select_yes_count, x.critical_count,
           x.created_at, x.created_by, x.updated_at, x.updated_by
      FROM src_rating x
    ON CONFLICT (id) DO UPDATE
       SET interaction_parent_id = excluded.interaction_parent_id,
           interaction_created_at = excluded.interaction_created_at, rated_user_id = excluded.rated_user_id,
           comment = excluded.comment, score_required = excluded.score_required,
           score_optional = excluded.score_optional, select_yes_count = excluded.select_yes_count,
           critical_count = excluded.critical_count, created_at = excluded.created_at,
           created_by = excluded.created_by, updated_at = excluded.updated_at, updated_by = excluded.updated_by
     WHERE r.domain_id = excluded.domain_id
       AND (r.interaction_parent_id, r.interaction_created_at, r.rated_user_id, r.comment, r.score_required,
            r.score_optional, r.select_yes_count, r.critical_count, r.created_at, r.created_by, r.updated_at,
            r.updated_by)
           IS DISTINCT FROM
           (excluded.interaction_parent_id, excluded.interaction_created_at, excluded.rated_user_id,
            excluded.comment, excluded.score_required, excluded.score_optional, excluded.select_yes_count,
            excluded.critical_count, excluded.created_at, excluded.created_by, excluded.updated_at,
            excluded.updated_by)
    RETURNING r.id, r.xmax = 0 AS inserted
)
INSERT INTO rating_change SELECT 'rating', CASE WHEN inserted THEN 'insert' ELSE 'update' END, id FROM up;

WITH d AS (
    DELETE FROM audit.rating_answer a
     USING src_rating x
     WHERE a.rating_id = x.id
       AND NOT EXISTS (SELECT FROM src_answer y
                        WHERE y.has_criterion AND y.rating_id = a.rating_id AND y.criterion_id = a.criterion_id)
    RETURNING a.rating_id
)
INSERT INTO rating_change SELECT 'rating_answer', 'delete', rating_id FROM d;

WITH up AS (
    INSERT INTO audit.rating_answer AS a (rating_id, criterion_id, score, na, comment, updated_at, updated_by)
    SELECT y.rating_id, y.criterion_id, y.score, false, y.comment, y.updated_at, y.updated_by
      FROM src_answer y
     WHERE y.has_criterion
    ON CONFLICT (rating_id, criterion_id) DO UPDATE
       SET score = excluded.score, na = excluded.na, comment = excluded.comment,
           updated_at = excluded.updated_at, updated_by = excluded.updated_by
     WHERE (a.score, a.na, a.comment, a.updated_at, a.updated_by)
           IS DISTINCT FROM
           (excluded.score, excluded.na, excluded.comment, excluded.updated_at, excluded.updated_by)
    RETURNING a.rating_id, a.xmax = 0 AS inserted
)
INSERT INTO rating_change
SELECT 'rating_answer', CASE WHEN inserted THEN 'insert' ELSE 'update' END, rating_id FROM up;
