-- Skipped ratings (not copied; repeated on every run until fixed; first 50 ids)
SELECT reason, count(*) AS ratings, array_to_string((array_agg(rating_id ORDER BY rating_id))[1:50], ', ') AS ids
  FROM skip_rating
 GROUP BY reason
 ORDER BY reason;
