CREATE TEMP TABLE src_rating ON COMMIT DROP AS
SELECT r.id, r.domain_id, r.form_id,
       CASE WHEN r.call_id IS NOT NULL THEN 1 ELSE 2 END::smallint AS interaction_type,
       CASE WHEN r.call_id IS NULL THEN r.conversation_id
            WHEN r.call_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN r.call_id::uuid
            END AS interaction_id,
       CASE WHEN r.call_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            THEN coalesce(r.call_root_id, r.call_id::uuid) END AS interaction_parent_id,
       coalesce(r.call_created_at, r.created_at) AS interaction_created_at,
       r.call_id, r.conversation_id, r.call_root_id, r.call_created_at,
       r.rated_user_id, nullif(r.comment, '') AS comment, r.score_required, r.score_optional,
       coalesce(r.select_yes_count, 0)::int AS select_yes_count, coalesce(r.critical_count, 0)::int AS critical_count,
       r.created_at, r.created_by, r.updated_at, r.updated_by, coalesce(r.answers, '[]') AS answers
  FROM call_center.cc_audit_rate r
 WHERE r.created_at >= current_setting('migrate_data.from')::timestamptz
   AND r.created_at < current_setting('migrate_data.to')::timestamptz;

CREATE TEMP TABLE rating_change (tbl text NOT NULL, op text NOT NULL, rating_id bigint) ON COMMIT DROP;

CREATE TEMP TABLE rating_snapshot (scorecard_id int PRIMARY KEY, snapshot_id bigint NOT NULL) ON COMMIT DROP;
