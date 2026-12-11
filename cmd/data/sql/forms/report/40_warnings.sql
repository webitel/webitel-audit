-- Warnings for the forms changed by this run (check lists them for every form)
WITH touched AS (
    SELECT DISTINCT form_id AS id FROM change
),
crit AS (
    SELECT x.*,
           CASE x.type WHEN 1 THEN x.max_score
                       WHEN 2 THEN (SELECT max(o.score) FROM src_option o WHERE o.criterion_id = x.id)
                       ELSE 0 END AS max_points,
           (SELECT count(*) FROM src_option o WHERE o.criterion_id = x.id) AS option_count
      FROM src_criterion x
      JOIN touched t ON t.id = x.scorecard_id
),
warning AS (
    SELECT f.id AS form_id, 'name must be 3 to 256 characters' AS rule
      FROM src_form f JOIN touched t USING (id)
     WHERE char_length(btrim(f.name, E' \t\n\r\v\f')) NOT BETWEEN 3 AND 256
    UNION ALL
    SELECT f.id, 'description longer than 516 characters'
      FROM src_form f JOIN touched t USING (id)
     WHERE char_length(f.description) > 516
    UNION ALL
    SELECT f.id, 'enabled form without a required score/choice criterion with a maximum above 0'
      FROM src_form f JOIN touched t USING (id)
     WHERE f.enabled
       AND NOT EXISTS (SELECT FROM crit c WHERE c.scorecard_id = f.id AND c.required AND c.max_points > 0)
    UNION ALL
    SELECT scorecard_id, 'more than 500 criteria' FROM crit GROUP BY scorecard_id HAVING count(*) > 500
    UNION ALL
    SELECT scorecard_id, format('criterion %s: empty text or longer than 2000 characters', position + 1)
      FROM crit WHERE char_length(btrim(text, E' \t\n\r\v\f')) NOT BETWEEN 1 AND 2000
    UNION ALL
    SELECT scorecard_id, format('criterion %s: description longer than 10000 characters', position + 1)
      FROM crit WHERE char_length(description) > 10000
    UNION ALL
    SELECT scorecard_id, format('criterion %s: score range %s..%s outside -15 <= min <= max <= 15, max >= 0',
                                position + 1, min_score, max_score)
      FROM crit
     WHERE type = 1 AND (min_score < -15 OR max_score > 15 OR min_score > max_score OR max_score < 0)
    UNION ALL
    SELECT scorecard_id, format('criterion %s: choice without options or with more than 50', position + 1)
      FROM crit WHERE type = 2 AND option_count NOT BETWEEN 1 AND 50
    UNION ALL
    SELECT c.scorecard_id, format('criterion %s: option score outside -15..15 or no option score >= 0', c.position + 1)
      FROM crit c
     WHERE c.type = 2 AND c.option_count > 0
       AND (EXISTS (SELECT FROM src_option o WHERE o.criterion_id = c.id AND o.score NOT BETWEEN -15 AND 15)
        OR NOT EXISTS (SELECT FROM src_option o WHERE o.criterion_id = c.id AND o.score >= 0))
    UNION ALL
    SELECT c.scorecard_id, format('criterion %s: empty option name or longer than 256 characters', c.position + 1)
      FROM crit c
     WHERE EXISTS (SELECT FROM src_option o
                    WHERE o.criterion_id = c.id
                      AND char_length(btrim(o.name, E' \t\n\r\v\f')) NOT BETWEEN 1 AND 256)
    UNION ALL
    SELECT f.id, format('team ids not in call_center.cc_team: %s', array_to_string(array_agg(u.team_id ORDER BY u.team_id), ', '))
      FROM src_form f
      JOIN touched t USING (id)
     CROSS JOIN LATERAL unnest(f.team_ids) AS u(team_id)
     WHERE NOT EXISTS (SELECT FROM call_center.cc_team ct WHERE ct.id = u.team_id)
     GROUP BY f.id
)
SELECT form_id, rule FROM warning ORDER BY form_id, rule;
