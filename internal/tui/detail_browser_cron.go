package tui

import (
	"strconv"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

// detail_browser_cron.go is what Object Explorer Details shows of pg_cron
// (P14.5; gossms's agent_detail.go): the pg_cron folder's record (its
// folders, then the scheduler's settings, gossms's agentServerDetail), a
// job's row and record from the Jobs listing, and Job History's runs
// (gossms's agentJobHistoryDetail).

var (
	cronJobColumns = []string{"Name", "Job ID", "Schedule", "Command", "Database", "User", "Active",
		"Last Run", "Last Status", "Last Duration"}
	cronRunColumns = []string{"Job", "Run ID", "Status", "Start", "Duration", "Database", "User", "Command", "Message"}
)

// cronHistoryRuns is how many runs Job History lists, the newest of every
// job's together, as gossms's 100: a job run every few seconds can crowd
// the others out (the Jobs folder shows each one's last run; View History
// reads them all).
const cronHistoryRuns = 100

// cronRunDuration renders how long a run took: "" for one still running or
// never started, to the millisecond, as most pg_cron runs are well under a
// second (core.FormatClock would show them all as 00:00:00).
func cronRunDuration(start, end time.Time) string {
	if start.IsZero() || end.IsZero() {
		return ""
	}
	return end.Sub(start).Round(time.Millisecond).String()
}

func cronJobDetail(j *pgmo.CronJob) *nodeDetail {
	extra := [][]string{}
	add := func(name, value string) {
		if value != "" {
			extra = append(extra, []string{name, value})
		}
	}
	if j.LastRunID != 0 {
		add("Last Run ID", strconv.FormatInt(j.LastRunID, 10))
		add("Last Run End", formatTime(j.LastRunEnd))
		add("Last Message", oneLine(j.LastRunMessage))
	}
	add("Node Name", j.NodeName)
	if j.NodePort != 0 {
		add("Node Port", strconv.Itoa(j.NodePort))
	}
	return &nodeDetail{
		cells: []string{cronJobLabel(j.Name, j.JobID), strconv.FormatInt(j.JobID, 10), j.Schedule, oneLine(j.Command),
			j.Database, j.Username, boolStr(j.Active),
			formatTime(j.LastRunStart), string(j.LastRunStatus), cronRunDuration(j.LastRunStart, j.LastRunEnd)},
		extra: extra,
	}
}

// cronDetails is the pg_cron folder's record: its folders, then pg_cron as
// pgmo reads it in the folder's database. The cron.* settings are a
// superuser's or pg_read_all_settings's to read; without them the record
// says so rather than showing zeros.
func cronDetails(l loaderCtx, node *explorerNode) *detailResult {
	c, err := l.sc.Server.Cron(l.ctx)
	if err != nil {
		return &detailResult{err: err}
	}
	rows := childFolderRows(l.ctx, l.sc, node)
	rows = append(rows,
		[]string{"Database", c.Database().Name},
		[]string{"Installed", boolStr(c.Installed)},
		[]string{"Version", c.Version})
	if c.SettingsVisible {
		tz := c.Timezone
		if tz == "" {
			tz = "GMT (no cron.timezone)"
		}
		rows = append(rows,
			[]string{"Preloaded", boolStr(c.Preloaded)},
			[]string{"Time Zone", tz},
			[]string{"Max Running Jobs", strconv.Itoa(c.MaxRunningJobs)},
			[]string{"Background Workers", boolStr(c.UseBackgroundWorkers)},
			[]string{"Log Runs", boolStr(c.LogRun)},
			[]string{"Log Statements", boolStr(c.LogStatement)})
		if !c.UseBackgroundWorkers {
			rows = append(rows, []string{"Host", c.Host})
		}
	} else {
		rows = append(rows, []string{"Settings", "N/A (needs pg_read_all_settings)"})
	}
	rows = append(rows,
		[]string{"Can Read Jobs", boolStr(c.CanRead)},
		[]string{"Can Schedule In Database", boolStr(c.CanScheduleInDatabase)},
		[]string{"Can Alter Jobs", boolStr(c.CanAlterJob)})
	return &detailResult{cols: propertyValueColumns, rows: rows}
}

// cronHistoryDetails is Job History's grid: the newest runs of every job
// the role sees, newest first.
func cronHistoryDetails(l loaderCtx, node *explorerNode) *detailResult {
	runs, err := l.sc.Server.DatabaseRef(node.data.DBName).CronRef().JobHistory(l.ctx, cronHistoryRuns)
	if err != nil {
		return &detailResult{err: err}
	}
	rows := slicex.Map(runs, cronRunRow)
	return &detailResult{cols: cronRunColumns, rows: rows}
}

// cronRunRow is one run under cronRunColumns.
func cronRunRow(r *pgmo.CronJobRun) []string {
	return []string{cronJobLabel(r.JobName, r.JobID), strconv.FormatInt(r.RunID, 10), string(r.Status),
		formatTime(r.Start), cronRunDuration(r.Start, r.End), r.Database, r.Username, oneLine(r.Command), oneLine(r.Message)}
}
