package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/core"
)

// replication_dashboard_rows.go is the Replication Dashboard's grid rows
// and the figures derived for them (gossms's ag_dashboard.go "derived
// metrics" and "grid rows"): pure functions of one reading.
//
// Unknown stays "—", never 0: "no lag" and "can't tell" are opposites, as
// gossms's agDuration has it.

const rdUnknown = "—"

var rdSenderColumns = []string{
	"PID", "Application", "Client", "State", "Sync", "Sent LSN", "Replay LSN",
	"Replay lag (WAL)", "Write lag", "Flush lag", "Replay lag", "Slot",
}

func rdSenderRows(senders []*pgmo.WALSender) [][]string {
	rows := make([][]string, len(senders))
	for i, w := range senders {
		row := []string{strconv.Itoa(w.PID), w.ApplicationName, rdClient(w)}
		if w.DetailsHidden {
			// The server withheld State onward (pg_read_all_stats); the
			// header says why.
			for range len(rdSenderColumns) - len(row) - 1 {
				row = append(row, rdUnknown)
			}
			rows[i] = append(row, w.SlotName)
			continue
		}
		rows[i] = append(row,
			w.State, rdSyncText(w), lsnOrUnknown(w.SentLSN), lsnOrUnknown(w.ReplayLSN),
			rdReplayLagBytes(w), rdLag(w.WriteLag, w.WriteLagValid), rdLag(w.FlushLag, w.FlushLagValid),
			rdLag(w.ReplayLag, w.ReplayLagValid),
			w.SlotName)
	}
	return rows
}

// rdClient is where the sender streams to: host name (else address) and
// port, a Unix socket said so.
func rdClient(w *pgmo.WALSender) string {
	host := w.ClientHostname
	if host == "" {
		host = w.ClientAddr
	}
	switch {
	case w.ClientPort < 0:
		return "local socket"
	case host == "":
		return ""
	case w.ClientPort == 0:
		return host
	}
	return host + ":" + strconv.Itoa(w.ClientPort)
}

// rdSyncText is the synchronous state, with the priority when one is
// assigned.
func rdSyncText(w *pgmo.WALSender) string {
	if w.SyncPriority > 0 {
		return w.SyncState + " (" + strconv.Itoa(w.SyncPriority) + ")"
	}
	return w.SyncState
}

// rdReplayLagBytes is the WAL the consumer has yet to replay (a logical
// one: to confirm); unknown before it has reported a position.
func rdReplayLagBytes(w *pgmo.WALSender) string {
	if w.ReplayLSN == 0 {
		return rdUnknown
	}
	return core.FormatBytes(max(w.ReplayLagBytes(), 0))
}

// rdLag renders a sender's time lag, preserving whether PostgreSQL measured
// the value: a valid zero means no lag, while an invalid measurement is
// unknown.
func rdLag(d time.Duration, valid bool) string {
	if !valid {
		return rdUnknown
	}
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
	}
	return rdDuration(d, true)
}

// lsnOrUnknown is lsnText with "—" for none.
func lsnOrUnknown(l pgmo.LSN) string {
	if l == 0 {
		return rdUnknown
	}
	return l.String()
}

var rdSlotColumns = []string{
	"Slot", "Type", "Database", "Active", "PID", "WAL status", "WAL distance", "Safe WAL headroom",
	"Restart LSN", "Confirmed flush", "Issues",
}

func rdSlotRows(slots []*pgmo.ReplicationSlot, retention slotWALRetention) [][]string {
	rows := make([][]string, len(slots))
	for i, s := range slots {
		pid := ""
		if s.ActivePID != 0 {
			pid = strconv.Itoa(s.ActivePID)
		}
		rows[i] = []string{
			s.Name, s.Type, s.Database, boolStr(s.Active), pid, s.WALStatus,
			orUnknown(retainedWAL(s)), safeWALHeadroom(s, retention), lsnOrUnknown(s.RestartLSN), lsnText(s.ConfirmedFlushLSN),
			rdSlotIssues(s, retention),
		}
	}
	return rows
}

// rdSlotIssues names slot retention risks in severity order. WAL status and
// measured headroom describe checkpoint/invalidation risk; retained bytes and
// the effective setting describe potential WAL growth, not disk exhaustion.
func rdSlotIssues(s *pgmo.ReplicationSlot, retention slotWALRetention) string {
	var issues []string
	unknownHeadroom := false
	switch {
	case s.InvalidationReason != "":
		issues = append(issues, "Invalidated: "+s.InvalidationReason)
	case s.Conflicting:
		issues = append(issues, "Conflicts with recovery")
	case s.WALStatus == "lost":
		issues = append(issues, "WAL removed")
	case s.WALStatus == "unreserved":
		switch {
		case s.SafeWALSizeValid && s.SafeWALSize < 0:
			issues = append(issues, "WAL limit exceeded; removal risks slot loss")
		case s.SafeWALSizeValid && s.SafeWALSize == 0:
			issues = append(issues, "No headroom; checkpoint risks slot loss")
		default:
			issues = append(issues, "WAL unreserved; checkpoint may remove WAL")
		}
	default:
		if s.SafeWALSizeValid {
			switch {
			case s.SafeWALSize < 0:
				issues = append(issues, "WAL limit exceeded; checkpoint risks slot loss")
			case s.SafeWALSize == 0:
				issues = append(issues, "No headroom; checkpoint risks slot loss")
			}
		} else if s.RestartLSN != 0 && !replicationSlotLost(s) &&
			!(retention == slotWALRetentionUnlimited && (s.WALStatus == "reserved" || s.WALStatus == "extended")) {
			unknownHeadroom = true
		}
	}
	if !s.Active && s.RestartLSN != 0 && !replicationSlotLost(s) {
		inactive := "Inactive, retaining WAL"
		if !s.InactiveSince.IsZero() && !s.SampledAt.IsZero() && !s.SampledAt.Before(s.InactiveSince) {
			inactive = "Inactive for " + rdDuration(s.SampledAt.Sub(s.InactiveSince), true) + ", retaining WAL"
		}
		if retention == slotWALRetentionUnlimited && s.RetainedBytes() > 0 &&
			(s.WALStatus == "reserved" || s.WALStatus == "extended") {
			inactive += "; unlimited retention; WAL may accumulate"
		}
		issues = append(issues, inactive)
	} else if retention == slotWALRetentionUnlimited && s.RestartLSN != 0 && s.RetainedBytes() > 0 &&
		(s.WALStatus == "reserved" || s.WALStatus == "extended") && !replicationSlotLost(s) {
		issues = append(issues, "Unlimited retention; WAL may accumulate")
	}
	if unknownHeadroom {
		issues = append(issues, "WAL headroom unknown")
	}
	return strings.Join(issues, "; ")
}

var rdSubscriptionColumns = []string{
	"Database", "Subscription", "Enabled", "Worker", "PID", "Received LSN", "Reported LSN",
	"Last message", "Apply errors", "Sync errors", "Issues",
}

func rdSubscriptionRows(subs []rdSubscription) [][]string {
	rows := make([][]string, len(subs))
	for i, s := range subs {
		w := s.worker
		enabled := rdUnknown
		if s.sub != nil {
			enabled = boolStr(s.sub.Enabled)
		}
		worker, pid, last := "", "", ""
		if w.PID != 0 {
			worker, pid = w.WorkerType, strconv.Itoa(w.PID)
			if !w.LastMessageReceiptTime.IsZero() && !w.SampledAt.IsZero() {
				last = rdDuration(w.SampledAt.Sub(w.LastMessageReceiptTime), true) + " ago"
			}
		}
		applyErr, syncErr := rdUnknown, rdUnknown
		if s.stats != nil {
			applyErr, syncErr = core.FormatThousands(s.stats.ApplyErrorCount), core.FormatThousands(s.stats.SyncErrorCount)
		}
		rows[i] = []string{
			w.Database, w.Subscription, enabled, worker, pid,
			lsnText(w.ReceivedLSN), lsnText(w.LatestEndLSN), last, applyErr, syncErr,
			rdSubscriptionIssues(s),
		}
	}
	return rows
}

// rdSubscriptionIssues names what's wrong with a subscription row, worst
// first: no worker for an enabled subscription (it is failing and
// restarting), then its errors and conflicts.
func rdSubscriptionIssues(s rdSubscription) string {
	var issues []string
	switch {
	case s.sub != nil && !s.sub.Enabled:
		issues = append(issues, "Disabled")
	case s.worker.PID == 0:
		issues = append(issues, "No worker running")
	}
	if st := s.stats; st != nil {
		if n := st.ApplyErrorCount + st.SyncErrorCount; n > 0 {
			issues = append(issues, fmt.Sprintf("%s error(s)", core.FormatThousands(n)))
		}
		conflicts := st.ConflictInsertExists + st.ConflictUpdateOriginDiffers + st.ConflictUpdateExists +
			st.ConflictUpdateMissing + st.ConflictDeleteOriginDiffers + st.ConflictDeleteMissing +
			st.ConflictMultipleUniqueConflicts
		if conflicts > 0 {
			issues = append(issues, fmt.Sprintf("%s conflict(s)", core.FormatThousands(conflicts)))
		}
	}
	return strings.Join(issues, "; ")
}

// rdKey identifies a grid row across refreshes. id is the sender's PID, the
// slot's name or the subscription's OID; worker tells a subscription's rows
// apart, "" for its apply worker and for the row it has while none runs.
type rdKey struct{ id, worker string }

func rdSenderKeys(senders []*pgmo.WALSender) []rdKey {
	keys := make([]rdKey, len(senders))
	for i, w := range senders {
		keys[i].id = strconv.Itoa(w.PID)
	}
	return keys
}

func rdSlotKeys(slots []*pgmo.ReplicationSlot) []rdKey {
	keys := make([]rdKey, len(slots))
	for i, s := range slots {
		keys[i].id = s.Name
	}
	return keys
}

// rdSubscriptionKeys names a worker by its job, not its PID: a failing one is
// restarted under a new PID every few seconds. Only parallel apply workers have
// nothing else to tell them apart.
func rdSubscriptionKeys(subs []rdSubscription) []rdKey {
	keys := make([]rdKey, len(subs))
	for i, s := range subs {
		w := s.worker
		keys[i].id = fmt.Sprint(w.SubscriptionOID)
		switch {
		case w.RelationOID != 0:
			keys[i].worker = fmt.Sprintf("table %d", w.RelationOID)
		case w.LeaderPID != 0 || w.WorkerType == "parallel apply":
			keys[i].worker = fmt.Sprintf("parallel %d", w.PID)
		}
	}
	return keys
}

// rdFindRow is the row of keys that row of old is now. A worker that has ended
// gives its subscription's apply row; anything else gone, the same index, which
// the grid clamps to its last row.
func rdFindRow(old []rdKey, row int, keys []rdKey) int {
	if row < 0 || row >= len(old) {
		return 0
	}
	want := old[row]
	if i := slices.Index(keys, want); i >= 0 {
		return i
	}
	return slicex.IndexOr(keys, rdKey{id: want.id}, row)
}

// orUnknown is s, or "—" for "".
func orUnknown(s string) string {
	if s == "" {
		return rdUnknown
	}
	return s
}

// rdDuration renders a derived time as gossms's agDuration does; known
// false is "—", never "0s".
func rdDuration(d time.Duration, known bool) string {
	if !known {
		return rdUnknown
	}
	d = max(d, 0)
	switch {
	case d < time.Second:
		return "0s"
	case d < time.Minute:
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int64(d/time.Minute), int64(d/time.Second)%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %02dm", int64(d/time.Hour), int64(d/time.Minute)%60)
	default:
		return fmt.Sprintf("%dd %02dh", int64(d/(24*time.Hour)), int64(d/time.Hour)%24)
	}
}

// rdRoleSummary is the header's second line: what the server is and where
// it is in the WAL, then the counts.
func rdRoleSummary(s rdSnapshot) string {
	r := s.recovery
	var parts []string
	if r.InRecovery {
		role := "Standby"
		if r.ReplayPauseState != "" && r.ReplayPauseState != "not paused" {
			role += " (replay " + r.ReplayPauseState + ")"
		}
		parts = append(parts, "Role: "+role,
			"Replayed: "+lsnOrUnknown(r.ReplayLSN),
			"Received: "+lsnOrUnknown(r.ReceiveLSN),
			"Last replayed txn age: "+rdDuration(r.ReplayDelay(), !r.LastReplayTime.IsZero()),
			"Receiver: "+rdReceiverText(s.receiver))
	} else {
		parts = append(parts, "Role: Primary", "WAL: "+lsnOrUnknown(r.CurrentLSN))
		// Only while it trails: flushed up to the written position is the
		// ordinary case and would crowd the counts off the line.
		if r.FlushLSN != 0 && r.FlushLSN != r.CurrentLSN {
			parts = append(parts, "Flushed: "+r.FlushLSN.String())
		}
	}
	inactive, lost := 0, 0
	for _, sl := range s.slots {
		switch {
		case replicationSlotLost(sl):
			lost++
		case !sl.Active:
			inactive++
		}
	}
	slots := strconv.Itoa(len(s.slots))
	var notes []string
	if inactive > 0 {
		notes = append(notes, strconv.Itoa(inactive)+" inactive")
	}
	if lost > 0 {
		notes = append(notes, strconv.Itoa(lost)+" lost")
	}
	if len(notes) > 0 {
		slots += " (" + strings.Join(notes, ", ") + ")"
	}
	parts = append(parts,
		"WAL senders: "+strconv.Itoa(len(s.senders)),
		"Slots: "+slots,
		"Subscriptions: "+strconv.Itoa(rdDistinctSubscriptions(s.subs)))
	return strings.Join(parts, "     ")
}

// rdReceiverText is a standby's WAL receiver: its status and the server it
// streams from, or that none runs (restoring from an archive, or between
// attempts).
func rdReceiverText(w *pgmo.WALReceiver) string {
	switch {
	case w == nil:
		return "not running"
	case w.DetailsHidden:
		return "running (details need pg_read_all_stats)"
	}
	text := w.Status
	if w.SenderHost != "" {
		text += " from " + w.SenderHost
		if w.SenderPort != 0 {
			text += ":" + strconv.Itoa(w.SenderPort)
		}
	}
	if w.SlotName != "" {
		text += ", slot " + w.SlotName
	}
	return text
}

// rdDistinctSubscriptions counts subscriptions, not worker rows.
func rdDistinctSubscriptions(subs []rdSubscription) int {
	seen := map[pgmo.OID]bool{}
	for _, s := range subs {
		seen[s.worker.SubscriptionOID] = true
	}
	return len(seen)
}

// rdDetailsHidden reports a reading the server withheld sender or receiver
// details from: the role lacks pg_read_all_stats.
func rdDetailsHidden(s rdSnapshot) bool {
	if s.receiver != nil && s.receiver.DetailsHidden {
		return true
	}
	for _, w := range s.senders {
		if w.DetailsHidden {
			return true
		}
	}
	return false
}
