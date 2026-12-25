package tui

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/sqledit"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// cron_job_props.go is Job Properties for a pg_cron job (P14.5), gossms's
// agent_job_props.go and agent_job_props_history.go: General (the job as
// cron.alter_job changes it — schedule, command, database, user, active —
// and its latest run) and History (its runs, the selected one's detail).
// gossms's Steps, Schedules, Alerts, Notifications and Targets pages have
// nothing to show: a pg_cron job is one command on one schedule.

// cronUnsetItem stands in for a database or user a job lacks, which
// pg_cron never leaves so.
const cronUnsetItem = "(none)"

// cronCommandHeight is the Command editor's height, its label's line
// included: a job's command is usually one statement.
const cronCommandHeight = 8

// cronCommandRow is a job's Command: SQL, highlighted and indented as a
// query window's.
func cronCommandRow() *propsheet.EditorRow {
	ed := editor.NewEditor(sqledit.Highlighter(theme.Active()))
	ed.SetIndentRule(sqledit.IndentRule(ed))
	sqledit.Configure(ed)
	ed.SetPairFinder(sqledit.PairAt)
	ed.SetGutterVisible(false)
	return propsheet.NewEditorRow("Command", ed, cronCommandHeight)
}

// cronScheduleRow is a job's Schedule, refused empty here; its syntax is
// pg_cron's to check (22023, "invalid schedule").
func cronScheduleRow(value string) *propsheet.TextRow {
	row := propsheet.Text("Schedule", value, 30)
	row.SetValidate(func(s string) error {
		if strings.TrimSpace(s) == "" {
			return errors.New("a schedule is required: a cron expression (5 4 * * *, @daily) or an interval (30 seconds)")
		}
		return nil
	})
	return row
}

// cronScheduleNote explains the Schedule row's forms.
const cronScheduleNote = "Schedule is a cron expression in the scheduler's time zone (min hour day month weekday: " +
	"5 4 * * *, @daily, $ for the month's last day) or an interval of 1 to 59 seconds (30 seconds)."

// cronCommand is the Command row's text, or why it is refused.
func cronCommand(row *propsheet.EditorRow) (string, error) {
	text := strings.TrimSpace(row.Value())
	if text == "" {
		return "", errors.New("a command is required: the SQL the job runs")
	}
	return text, nil
}

// cronDatabaseNames is every database a job may run in: those that take
// connections and are not templates.
func cronDatabaseNames(dbs []*pgmo.Database) []string {
	var out []string
	for _, d := range dbs {
		if d.AllowConnections && !d.IsTemplate {
			out = append(out, d.Name)
		}
	}
	return out
}

// cronUserNames is every role a job may run as: those that can log in.
func cronUserNames(roles []*pgmo.Role) []string {
	var out []string
	for _, r := range roles {
		if r.CanLogin {
			out = append(out, r.Name)
		}
	}
	return out
}

// cronAlterReason is why the connected role may not change jobs, "" when it
// may: cron.alter_job is revoked from PUBLIC. Changing another user's job,
// or making it run as another, is the server's to refuse.
func cronAlterReason(c *pgmo.Cron) string {
	switch {
	case !c.CanRead:
		return "Read-only: the role has no USAGE on schema cron."
	case !c.CanAlterJob:
		return "Read-only: changing a job needs EXECUTE on cron.alter_job, which a superuser grants."
	}
	return ""
}

func cronJobPropPages(d *PropDialog, sc *db.ServerConn, dbName string, id int64) []propPage {
	return []propPage{
		pageCronJobGeneral(sc, dbName, id),
		pageCronJobHistory(d, sc, dbName, id),
	}
}

// showCronJobPropertiesFor opens Job Properties on the job with id id in
// pg_cron's database dbName; name is its label. The Jobs folder reloads
// after a write: Active dims the job.
func (a *App) showCronJobPropertiesFor(sc *db.ServerConn, dbName string, id int64, name string) {
	a.propDialog().showReloading(sc, dbName, "Job Properties", "Job: "+name, "Database: "+dbName,
		func() []propPage { return cronJobPropPages(a.propDialog(), sc, dbName, id) },
		folderOf(dbName, NodeCronJobs))
}

func pageCronJobGeneral(sc *db.ServerConn, dbName string, id int64) propPage {
	return propPage{
		title: "General",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			c, err := sc.Server.DatabaseRef(dbName).Cron(ctx)
			if err != nil {
				return nil, nil, err
			}
			j, err := c.JobByID(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			dbs, err := sc.Server.Databases(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			roles, err := sc.Server.Roles(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return nil, nil, err
			}
			schedule := cronScheduleRow(j.Schedule)
			command := cronCommandRow()
			command.SetValue(j.Command)
			database := propsheet.SelectPreserving("Database", cronDatabaseNames(dbs), j.Database, cronUnsetItem)
			user := propsheet.SelectPreserving("User", cronUserNames(roles), j.Username, cronUnsetItem)
			active := propsheet.Check("Active", j.Active)
			rows := []propsheet.Row{
				propsheet.Section("Job"),
				propsheet.Static("Name", cronJobLabel(j.Name, j.JobID)),
				propsheet.Static("Job ID", strconv.FormatInt(j.JobID, 10)),
				schedule,
				command,
				database,
				user,
				active,
				propsheet.Note(cronScheduleNote),
				propsheet.Note("pg_cron has no rename: a job's name is fixed when it is scheduled. Running it as another user needs a superuser."),
			}
			if j.NodeName != "" {
				rows = append(rows, propsheet.Static("Node", j.NodeName+":"+strconv.Itoa(j.NodePort)))
			}
			rows = append(rows, propsheet.Section("Latest run"))
			if j.LastRunID == 0 {
				rows = append(rows, propsheet.Note("No run recorded: never run, cron.log_run off, or its rows deleted."))
			} else {
				rows = append(rows,
					propsheet.Static("Run ID", strconv.FormatInt(j.LastRunID, 10)),
					propsheet.Static("Status", string(j.LastRunStatus)),
					propsheet.Static("Start", formatTime(j.LastRunStart)),
					propsheet.Static("End", formatTime(j.LastRunEnd)),
					propsheet.Static("Duration", cronRunDuration(j.LastRunStart, j.LastRunEnd)),
					propsheet.Static("Message", oneLine(j.LastRunMessage)))
			}
			f := propsheet.NewForm(rows...)
			apply := func(ctx context.Context) error {
				// One cron.alter_job for the page, as gossms's one
				// sp_update_job.
				var ch pgmo.CronJobChanges
				if schedule.Dirty() {
					ch.Schedule = new(strings.TrimSpace(schedule.Value()))
				}
				if command.Dirty() {
					text, err := cronCommand(command)
					if err != nil {
						return err
					}
					ch.Command = &text
				}
				if v, ok := database.ChangedTo(); ok {
					ch.Database = &v
				}
				if v, ok := user.ChangedTo(); ok {
					ch.Username = &v
				}
				if active.Dirty() {
					ch.Active = new(active.Checked())
				}
				return c.JobRef(id).Alter(ctx, ch)
			}
			return gatedBy(f, apply, cronAlterReason(c))
		},
	}
}

// cronHistoryPageRuns is how many runs the History page lists; View Full
// History reads them all.
const cronHistoryPageRuns = 100

// pageCronJobHistory is the read-only History page: the job's runs, newest
// first, and the selected run's detail, gossms's pageJobHistory. Ctrl+C on
// Message copies it.
func pageCronJobHistory(d *PropDialog, sc *db.ServerConn, dbName string, id int64) propPage {
	return propPage{
		title: "History",
		load: func(ctx context.Context) (*propsheet.Form, propApply, error) {
			runs, err := sc.Server.DatabaseRef(dbName).CronRef().JobRef(id).History(ctx, cronHistoryPageRuns)
			if err != nil {
				return nil, nil, err
			}
			rows := slicex.Map(runs, func(r *pgmo.CronJobRun) []string {
				return []string{formatTime(r.Start), string(r.Status), cronRunDuration(r.Start, r.End), strconv.FormatInt(r.RunID, 10)}
			})
			grid := controls.NewDataGrid()
			grid.SetData([]string{"Start", "Status", "Duration", "Run ID"}, rows)

			statics := []*propsheet.StaticRow{
				propsheet.Static("Run ID", ""),
				propsheet.Static("Status", ""),
				propsheet.Static("Start", ""),
				propsheet.Static("End", ""),
				propsheet.Static("Duration", ""),
				propsheet.Static("Process ID", ""),
				propsheet.Static("Database", ""),
				propsheet.Static("User", ""),
				propsheet.Static("Command", ""),
				propsheet.Static("Message", ""),
			}
			propsheet.NewStaticBlock(statics...).BindGrid(grid, func(row int) []string {
				r := runs[row]
				return []string{strconv.FormatInt(r.RunID, 10), string(r.Status), formatTime(r.Start), formatTime(r.End),
					cronRunDuration(r.Start, r.End), strconv.Itoa(r.PID), r.Database, r.Username,
					oneLine(r.Command), oneLine(r.Message)}
			})

			viewFull := widgets.NewButton("View Full History", func() { d.app.showCronJobHistory(sc, dbName, id) })
			formRows := []propsheet.Row{propsheet.Section("Recent runs"), propsheet.NewGridRow(grid, 10)}
			if len(runs) == 0 {
				formRows = append(formRows, propsheet.Note("No run recorded: never run, cron.log_run off, or its rows deleted."))
			}
			formRows = append(formRows, propsheet.Section("Selected run"))
			for _, s := range statics {
				formRows = append(formRows, s)
			}
			formRows = append(formRows, propsheet.Buttons(viewFull))
			return propsheet.NewForm(formRows...), nil, nil
		},
	}
}
