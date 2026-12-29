-- Changes
SELECT t.tbl AS "table",
       count(c.op) FILTER (WHERE c.op = 'insert') AS inserted,
       count(c.op) FILTER (WHERE c.op = 'update') AS updated,
       count(c.op) FILTER (WHERE c.op = 'delete') AS deleted,
       count(DISTINCT c.form_id) AS forms
  FROM (VALUES (1, 'scorecard'), (2, 'scorecard_acl'), (3, 'scorecard_team'), (4, 'scorecard_criterion'),
               (5, 'scorecard_criterion_option')) AS t(n, tbl)
  LEFT JOIN change c ON c.tbl = t.tbl
 GROUP BY t.n, t.tbl
 ORDER BY t.n;
