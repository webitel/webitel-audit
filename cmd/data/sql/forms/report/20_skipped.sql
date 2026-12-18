-- Skipped forms (not copied; repeated on every run until fixed)
SELECT reason, count(*) AS forms, string_agg(form_id::text, ', ' ORDER BY form_id) AS ids
  FROM skip
 GROUP BY reason
 ORDER BY reason;
