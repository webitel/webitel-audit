package data

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-audit/internal/store/postgres"
)

// snapshots takes the snapshot of every form that gets a new rating in this run with the code of the rating API,
// so a later rating of the same form content finds it, and fills rating_snapshot for ratings/50_write.sql.
func snapshots(s *session) error {
	type form struct {
		ID       int32
		DomainID int64
	}

	rows, err := s.tx.Query(s.ctx, `SELECT DISTINCT x.form_id, x.domain_id
		FROM src_rating x
		WHERE NOT EXISTS (SELECT FROM audit.rating a WHERE a.id = x.id)
		ORDER BY x.form_id`)
	if err != nil {
		return fmt.Errorf("snapshots: %w", err)
	}

	forms, err := pgx.CollectRows(rows, pgx.RowToStructByPos[form])
	if err != nil {
		return fmt.Errorf("snapshots: %w", err)
	}

	scorecardIDs := make([]int32, 0, len(forms))
	snapshotIDs := make([]int64, 0, len(forms))
	inserted := 0

	for _, f := range forms {
		id, isNew, err := postgres.TakeSnapshot(s.ctx, s.tx, f.DomainID, f.ID)
		if err != nil {
			return fmt.Errorf("snapshot of form %d: %w", f.ID, err)
		}

		scorecardIDs = append(scorecardIDs, f.ID)
		snapshotIDs = append(snapshotIDs, id)

		if isNew {
			inserted++
		}
	}

	if _, err := s.tx.Exec(s.ctx, `INSERT INTO rating_snapshot (scorecard_id, snapshot_id)
		SELECT * FROM unnest($1::int[], $2::bigint[])`, scorecardIDs, snapshotIDs); err != nil {
		return fmt.Errorf("snapshots: %w", err)
	}

	if _, err := s.tx.Exec(s.ctx, `INSERT INTO rating_change
		SELECT 'scorecard_snapshot', 'insert', NULL FROM generate_series(1, $1::int)`, inserted); err != nil {
		return fmt.Errorf("snapshots: %w", err)
	}

	return nil
}
