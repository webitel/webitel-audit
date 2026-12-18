// Package data copies audit forms and ratings from call_center.cc_audit_* to the audit schema.
// It is a one-time release tool: delete the package once every installation has switched to webitel-audit.
package data

import (
	"fmt"

	"github.com/spf13/pflag"
	"github.com/urfave/cli/v2"

	"github.com/webitel/webitel-audit/config"
)

func CMD() *cli.Command {
	return &cli.Command{
		Name:  "migrate-data",
		Usage: "Copy audit forms and ratings from call_center.cc_audit_* to the audit schema",
		Description: `Every mode works on the engine rows whose created_at is in [--from, --to); bounds without a time zone
are UTC. A window always selects the same engine rows, and running it again changes only what changed in
engine since the last run.

Cutover:
  1. estimate, to choose windows that keep each run short.
  2. Before the freeze, copy window by window, oldest first: run without --apply, read the report, then
     run with --apply. A rating whose form is in a later window is skipped until that window runs.
  3. Freeze agent assessment: stop all writes to call_center.cc_audit_form, cc_audit_form_acl and
     cc_audit_rate. Call and chat handling are not affected.
  4. Run the windows of step 2 again with --apply, the last one up to infinity.
  5. Check over the full range.
  6. Switch the frontend to webitel-audit and the webitel.go ACL map (DT-138).
  7. Do not run "run --apply" after step 6: the audit schema is then the source, and a run would
     overwrite changes made through the new API. run refuses --apply once audit holds a form or rating
     newer than every engine one; --force skips that guard.

Form types come from the engine ratings of the form in every window: a call rating adds Call, a chat
rating adds Chat, a form without ratings gets Call. A run adds types to a copied form and never removes
them.`,
		Subcommands: []*cli.Command{
			estimateCMD(),
			runCMD(),
			checkCMD(),
		},
	}
}

func estimateCMD() *cli.Command {
	return &cli.Command{
		Name:  "estimate",
		Usage: "Count the engine rows to copy by created_at year or month (read-only)",
		Flags: []cli.Flag{
			configFlag(), fromFlag(false), toFlag(false),
			&cli.StringFlag{Name: "by", Value: "year", Usage: "period of the counts: year or month"},
		},
		Action: func(c *cli.Context) error {
			by := c.String("by")
			if by != "year" && by != "month" {
				return fmt.Errorf("--by %q: use year or month", by)
			}

			return execute(c, true, func(s *session) error {
				if err := s.set("migrate_data.by", by); err != nil {
					return err
				}

				return s.run(estimateSteps)
			})
		},
	}
}

func runCMD() *cli.Command {
	return &cli.Command{
		Name:  "run",
		Usage: "Copy forms, then ratings with their snapshots; a dry run that rolls back unless --apply is set",
		Flags: []cli.Flag{
			configFlag(), fromFlag(true), toFlag(true),
			&cli.BoolFlag{Name: "apply", Usage: "commit the run"},
			&cli.BoolFlag{Name: "force", Usage: "apply even when audit has rows newer than engine"},
		},
		Action: func(c *cli.Context) error {
			apply := c.Bool("apply")

			return execute(c, false, func(s *session) error {
				if err := s.lock(); err != nil {
					return err
				}

				if err := guard(s, apply && !c.Bool("force")); err != nil {
					return err
				}

				if err := s.run(copySteps); err != nil {
					return err
				}

				if !apply {
					return errDryRun
				}

				return s.run(applySteps)
			})
		},
	}
}

func checkCMD() *cli.Command {
	return &cli.Command{
		Name:  "check",
		Usage: "Compare engine and audit rows (read-only); difference sections list what the copy did not make equal",
		Flags: []cli.Flag{configFlag(), fromFlag(false), toFlag(false)},
		Action: func(c *cli.Context) error {
			return execute(c, true, func(s *session) error {
				return s.run(checkSteps)
			})
		},
	}
}

func configFlag() cli.Flag {
	return &cli.StringFlag{Name: "config_file", Usage: "Path to the configuration file"}
}

func fromFlag(required bool) cli.Flag {
	f := &cli.StringFlag{Name: "from", Usage: "inclusive lower bound of created_at, e.g. 2024-01-01 or -infinity"}
	if required {
		f.Required = true
	} else {
		f.Value = "-infinity"
	}

	return f
}

func toFlag(required bool) cli.Flag {
	f := &cli.StringFlag{Name: "to", Usage: "exclusive upper bound of created_at, e.g. 2025-01-01 or infinity"}
	if required {
		f.Required = true
	} else {
		f.Value = "infinity"
	}

	return f
}

// loadConfig registers the command flags in pflag too: the config loader parses os.Args with pflag and stops
// on an unknown flag.
func loadConfig(c *cli.Context) (*config.Config, error) {
	for _, f := range c.Command.Flags {
		name := f.Names()[0]
		if name == "config_file" || pflag.CommandLine.Lookup(name) != nil {
			continue
		}

		if _, ok := f.(*cli.BoolFlag); ok {
			pflag.Bool(name, false, "")
		} else {
			pflag.String(name, "", "")
		}
	}

	return config.LoadMigrateConfig()
}
