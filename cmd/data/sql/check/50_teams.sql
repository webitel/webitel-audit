-- Team differences (expected: no rows)
WITH scope AS (
    SELECT f.id, f.domain_id, f.team_ids FROM call_center.cc_audit_form f
     WHERE f.created_at >= current_setting('migrate_data.from')::timestamptz AND f.created_at < current_setting('migrate_data.to')::timestamptz
),
old_team AS (
    SELECT DISTINCT f.id AS scorecard_id, u.team_id::bigint AS team_id, f.domain_id
      FROM scope f
     CROSS JOIN LATERAL unnest(f.team_ids) AS u(team_id)
     WHERE EXISTS (SELECT FROM call_center.cc_team t WHERE t.id = u.team_id)
),
new_team AS (
    SELECT t.scorecard_id, t.team_id, t.domain_id
      FROM audit.scorecard_team t
     WHERE t.scorecard_id IN (SELECT id FROM scope)
)
SELECT 'engine only' AS side, d.* FROM (TABLE old_team EXCEPT TABLE new_team) AS d
UNION ALL
SELECT 'audit only', d.* FROM (TABLE new_team EXCEPT TABLE old_team) AS d
ORDER BY 2, 3, 1;
