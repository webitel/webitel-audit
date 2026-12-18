CREATE TEMP TABLE change (tbl text NOT NULL, op text NOT NULL, form_id int NOT NULL) ON COMMIT DROP;

WITH up AS (
    INSERT INTO audit.scorecard AS s (id, domain_id, name, description, enabled, editable, types,
                                      created_at, created_by, updated_at, updated_by)
    SELECT f.id, f.domain_id, f.name, f.description, f.enabled, f.editable, f.types,
           f.created_at, f.created_by, f.updated_at, f.updated_by
      FROM src_form f
    ON CONFLICT (id) DO UPDATE
       SET name = excluded.name, description = excluded.description, enabled = excluded.enabled,
           editable = excluded.editable, types = excluded.types,
           created_at = excluded.created_at, updated_at = excluded.updated_at, updated_by = excluded.updated_by
     WHERE s.domain_id = excluded.domain_id
       AND (s.name, s.description, s.enabled, s.editable, s.types, s.created_at, s.updated_at, s.updated_by)
           IS DISTINCT FROM
           (excluded.name, excluded.description, excluded.enabled, excluded.editable, excluded.types,
            excluded.created_at, excluded.updated_at, excluded.updated_by)
    RETURNING s.id, s.xmax = 0 AS inserted
)
INSERT INTO change
SELECT 'scorecard', CASE WHEN inserted THEN 'insert' ELSE 'update' END, id FROM up;

DELETE FROM audit.scorecard_acl a
 USING change c
 WHERE c.tbl = 'scorecard' AND c.op = 'insert' AND a.object = c.form_id;

WITH d AS (
    DELETE FROM audit.scorecard_acl a
     USING src_form f
     WHERE a.object = f.id
       AND NOT EXISTS (SELECT FROM src_acl x
                        WHERE (x.dc, x.object, x.subject, x.access) = (a.dc, a.object, a.subject, a.access)
                          AND x.grantor IS NOT DISTINCT FROM a.grantor)
    RETURNING a.object
)
INSERT INTO change SELECT 'scorecard_acl', 'delete', object FROM d;

WITH i AS (
    INSERT INTO audit.scorecard_acl (dc, object, grantor, subject, access)
    SELECT x.dc, x.object, x.grantor, x.subject, x.access
      FROM src_acl x
     WHERE NOT EXISTS (SELECT FROM audit.scorecard_acl a WHERE (a.object, a.subject) = (x.object, x.subject))
    RETURNING object
)
INSERT INTO change SELECT 'scorecard_acl', 'insert', object FROM i;

WITH d AS (
    DELETE FROM audit.scorecard_team t
     USING src_form f
     WHERE t.scorecard_id = f.id
       AND NOT EXISTS (SELECT FROM src_team x
                        WHERE (x.scorecard_id, x.team_id, x.domain_id) = (t.scorecard_id, t.team_id, t.domain_id))
    RETURNING t.scorecard_id
)
INSERT INTO change SELECT 'scorecard_team', 'delete', scorecard_id FROM d;

WITH i AS (
    INSERT INTO audit.scorecard_team (scorecard_id, team_id, domain_id)
    SELECT x.scorecard_id, x.team_id, x.domain_id
      FROM src_team x
     WHERE NOT EXISTS (SELECT FROM audit.scorecard_team t
                        WHERE (t.scorecard_id, t.team_id) = (x.scorecard_id, x.team_id))
    RETURNING scorecard_id
)
INSERT INTO change SELECT 'scorecard_team', 'insert', scorecard_id FROM i;

WITH d AS (
    DELETE FROM audit.scorecard_criterion c
     USING src_form f
     WHERE c.scorecard_id = f.id
       AND NOT EXISTS (SELECT FROM src_criterion x WHERE x.id = c.id)
    RETURNING c.scorecard_id
)
INSERT INTO change SELECT 'scorecard_criterion', 'delete', scorecard_id FROM d;

WITH up AS (
    INSERT INTO audit.scorecard_criterion AS c (id, scorecard_id, group_id, position, type, text, description,
                                                required, critical, allow_na, min_score, max_score, weight,
                                                comment_required, comment_threshold)
    SELECT x.id, x.scorecard_id, NULL, x.position, x.type, x.text, x.description, x.required, x.critical, false,
           x.min_score, x.max_score, 1, x.comment_required, NULL
      FROM src_criterion x
    ON CONFLICT (id) DO UPDATE
       SET group_id = excluded.group_id, position = excluded.position, type = excluded.type,
           text = excluded.text, description = excluded.description, required = excluded.required,
           critical = excluded.critical, allow_na = excluded.allow_na, min_score = excluded.min_score,
           max_score = excluded.max_score, weight = excluded.weight, comment_required = excluded.comment_required,
           comment_threshold = excluded.comment_threshold
     WHERE c.scorecard_id = excluded.scorecard_id
       AND (c.group_id, c.position, c.type, c.text, c.description, c.required, c.critical, c.allow_na,
            c.min_score, c.max_score, c.weight, c.comment_required, c.comment_threshold)
           IS DISTINCT FROM
           (excluded.group_id, excluded.position, excluded.type, excluded.text, excluded.description,
            excluded.required, excluded.critical, excluded.allow_na, excluded.min_score, excluded.max_score,
            excluded.weight, excluded.comment_required, excluded.comment_threshold)
    RETURNING c.scorecard_id, c.xmax = 0 AS inserted
)
INSERT INTO change
SELECT 'scorecard_criterion', CASE WHEN inserted THEN 'insert' ELSE 'update' END, scorecard_id FROM up;

WITH d AS (
    DELETE FROM audit.scorecard_criterion_option o
     USING audit.scorecard_criterion c, src_form f
     WHERE o.criterion_id = c.id
       AND c.scorecard_id = f.id
       AND NOT EXISTS (SELECT FROM src_option x WHERE x.id = o.id)
    RETURNING c.scorecard_id
)
INSERT INTO change SELECT 'scorecard_criterion_option', 'delete', scorecard_id FROM d;

WITH up AS (
    INSERT INTO audit.scorecard_criterion_option AS o (id, criterion_id, position, name, score, comment_required)
    SELECT x.id, x.criterion_id, x.position, x.name, x.score, false
      FROM src_option x
    ON CONFLICT (id) DO UPDATE
       SET position = excluded.position, name = excluded.name, score = excluded.score,
           comment_required = excluded.comment_required
     WHERE o.criterion_id = excluded.criterion_id
       AND (o.position, o.name, o.score, o.comment_required)
           IS DISTINCT FROM
           (excluded.position, excluded.name, excluded.score, excluded.comment_required)
    RETURNING o.criterion_id, o.xmax = 0 AS inserted
)
INSERT INTO change
SELECT 'scorecard_criterion_option', CASE WHEN up.inserted THEN 'insert' ELSE 'update' END, x.scorecard_id
  FROM up
  JOIN src_criterion x ON x.id = up.criterion_id;
