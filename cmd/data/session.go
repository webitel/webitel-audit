package data

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/jackc/pgx/v5"
	"github.com/urfave/cli/v2"
)

//go:embed sql
var files embed.FS

// lockID keeps two runs from copying at the same time.
var lockID = int64(crc32.ChecksumIEEE([]byte("webitel-audit/migrate-data")))

// errDryRun rolls the run back without failing the command.
var errDryRun = errors.New("dry run")

type session struct {
	ctx context.Context
	tx  pgx.Tx
	out io.Writer
}

type step func(s *session) error

var (
	estimateSteps = []step{report("estimate/10_rows.sql")}

	copySteps = []step{
		exec("forms/10_source.sql"),
		exec("forms/20_skip.sql"),
		exec("forms/30_children.sql"),
		exec("forms/40_write.sql"),
		report("forms/report/10_changes.sql"),
		report("forms/report/20_skipped.sql"),
		report("forms/report/30_not_in_engine.sql"),
		report("forms/report/40_warnings.sql"),
		exec("ratings/10_source.sql"),
		exec("ratings/20_skip.sql"),
		exec("ratings/30_answers.sql"),
		snapshots,
		exec("ratings/50_write.sql"),
		report("ratings/report/10_changes.sql"),
		report("ratings/report/20_skipped.sql"),
		report("ratings/report/30_not_in_engine.sql"),
		report("ratings/report/40_warnings.sql"),
	}

	applySteps = []step{report("90_sequences.sql")}

	checkSteps = []step{
		report("check/10_counts.sql"),
		report("check/20_forms.sql"),
		report("check/25_form_types.sql"),
		report("check/30_criteria.sql"),
		report("check/40_options.sql"),
		report("check/50_teams.sql"),
		report("check/60_acl.sql"),
		report("check/70_form_warnings.sql"),
		report("check/80_ratings.sql"),
		report("check/90_answers.sql"),
	}
)

// execute runs fn in one REPEATABLE READ transaction over the window of the command, then commits it.
// A read-only session and errDryRun roll back.
func execute(c *cli.Context, readOnly bool, fn func(s *session) error) error {
	cfg, err := loadConfig(c)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(c.Context, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	conn, err := pgx.Connect(ctx, cfg.Postgres.DSN)
	if err != nil {
		return err
	}

	defer func() { _ = conn.Close(context.Background()) }()

	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead}
	if readOnly {
		opts.AccessMode = pgx.ReadOnly
	}

	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(context.Background()) }()

	s := &session{ctx: ctx, tx: tx, out: c.App.Writer}

	if _, err := tx.Exec(ctx, `SET LOCAL TimeZone = 'UTC';
		SET LOCAL lock_timeout = '10s';
		SET LOCAL statement_timeout = '10min'`); err != nil {
		return err
	}

	var from, to string
	if err := tx.QueryRow(ctx, `SELECT set_config('migrate_data.from', $1::timestamptz::text, true),
			set_config('migrate_data.to', $2::timestamptz::text, true)`,
		c.String("from"), c.String("to")).Scan(&from, &to); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(s.out, "%s: created_at in [%s, %s)\n", c.Command.FullName(), from, to)

	err = fn(s)

	switch {
	case errors.Is(err, errDryRun):
		_, _ = fmt.Fprintln(s.out, "\ndry run: rolled back")

		return nil
	case err != nil:
		return err
	case readOnly:
		return nil
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(s.out, "\ncommitted")

	return nil
}

func (s *session) run(steps []step) error {
	for _, st := range steps {
		if err := st(s); err != nil {
			return err
		}
	}

	return nil
}

func (s *session) set(name, value string) error {
	_, err := s.tx.Exec(s.ctx, `SELECT set_config($1, $2, true)`, name, value)

	return err
}

func (s *session) lock() error {
	var ok bool
	if err := s.tx.QueryRow(s.ctx, `SELECT pg_try_advisory_xact_lock($1)`, lockID).Scan(&ok); err != nil {
		return err
	}

	if !ok {
		return errors.New("another migrate-data run is in progress")
	}

	return nil
}

// exec runs every statement of an embedded file in one round trip.
func exec(name string) step {
	return func(s *session) error {
		text, err := files.ReadFile("sql/" + name)
		if err != nil {
			return err
		}

		if _, err := s.tx.Exec(s.ctx, string(text)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}

		return nil
	}
}

// guard refuses --apply once audit holds a form or rating newer than every engine one: after the switch such
// rows come from the new API, and a run would overwrite them.
func guard(s *session, apply bool) error {
	count, err := s.report("guard.sql")
	if err != nil {
		return err
	}

	if apply && count > 0 {
		return errors.New("audit has rows newer than engine: the switch to webitel-audit is done, do not apply (--force skips this guard)")
	}

	return nil
}

func report(name string) step {
	return func(s *session) error {
		_, err := s.report(name)

		return err
	}
}

// report prints the rows of the SELECT of an embedded file under the title on its first line.
func (s *session) report(name string) (int, error) {
	text, err := files.ReadFile("sql/" + name)
	if err != nil {
		return 0, err
	}

	title, _, _ := strings.Cut(string(text), "\n")

	rows, err := s.tx.Query(s.ctx, string(text), pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}

	defer rows.Close()

	_, _ = fmt.Fprintf(s.out, "\n%s\n", strings.TrimPrefix(title, "-- "))

	w := tabwriter.NewWriter(s.out, 0, 0, 2, ' ', 0)
	cells := make([]string, 0, len(rows.FieldDescriptions()))

	for _, f := range rows.FieldDescriptions() {
		cells = append(cells, f.Name)
	}

	_, _ = fmt.Fprintln(w, strings.Join(cells, "\t"))

	count := 0

	for rows.Next() {
		cells = cells[:0]
		for _, v := range rows.RawValues() {
			cells = append(cells, cellEscaper.Replace(string(v)))
		}

		_, _ = fmt.Fprintln(w, strings.Join(cells, "\t"))
		count++
	}

	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}

	if err := w.Flush(); err != nil {
		return 0, err
	}

	_, _ = fmt.Fprintf(s.out, "(%d rows)\n", count)

	return count, nil
}

var cellEscaper = strings.NewReplacer("\t", `\t`, "\n", `\n`, "\r", `\r`)
