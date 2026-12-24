-- Rating changes
SELECT t.tbl AS "table",
       count(c.op) FILTER (WHERE c.op = 'insert') AS inserted,
       count(c.op) FILTER (WHERE c.op = 'update') AS updated,
       count(c.op) FILTER (WHERE c.op = 'delete') AS deleted,
       count(DISTINCT c.rating_id) AS ratings
  FROM (VALUES (1, 'scorecard_snapshot'), (2, 'rating'), (3, 'rating_answer')) AS t(n, tbl)
  LEFT JOIN rating_change c ON c.tbl = t.tbl
 GROUP BY t.n, t.tbl
 ORDER BY t.n;
