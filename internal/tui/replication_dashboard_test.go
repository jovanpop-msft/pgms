package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/tuikittest"
)

// rdTestDashboard is a dashboard with no refresh loop, holding snap and
// laid out at w×h.
func rdTestDashboard(t *testing.T, snap rdSnapshot, w, h int) *ReplicationDashboard {
	t.Helper()
	a := newTestApp()
	a.cfg.MaxCellLength = config.DefaultMaxCellLength
	d := &ReplicationDashboard{app: a, kick: make(chan struct{}, 1), rateCh: make(chan struct{}, 1)}
	d.sections = [rdSectionCount]*rdSection{
		rdSenders:       {title: "WAL senders", columns: rdSenderColumns},
		rdSlots:         {title: "Replication slots", columns: rdSlotColumns},
		rdSubscriptions: {title: "Subscriptions", columns: rdSubscriptionColumns},
	}
	for _, sec := range d.sections {
		sec.grid = newRDGrid(a)
	}
	d.initRegions()
	d.showSnapshot(snap)
	d.SetBounds(0, 0, w, h)
	return d
}

// rdTestSnapshot is a primary streaming to one standby through slot
// standby1, with an inactive logical slot and a same-cluster subscription
// whose slot is sub1.
func rdTestSnapshot() rdSnapshot {
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	return rdSnapshot{
		recovery:     &pgmo.RecoveryStatus{CurrentLSN: 0x3000000, FlushLSN: 0x3000000, SampledAt: at},
		walRetention: slotWALRetentionUnlimited,
		senders: []*pgmo.WALSender{
			{PID: 101, ApplicationName: "standby1", ClientAddr: "10.0.0.2", ClientPort: 5000, State: "streaming",
				SentLSN: 0x3000000, ReplayLSN: 0x2F00000, ReplayLag: 1500 * time.Millisecond,
				WriteLagValid: true, FlushLagValid: true, ReplayLagValid: true, SyncState: "async",
				SlotName: "standby1", CurrentLSN: 0x3000000},
			{PID: 102, ApplicationName: "sub1", ClientPort: -1, State: "streaming", SlotName: "sub1",
				ReplayLSN: 0x3000000, CurrentLSN: 0x3000000},
		},
		slots: []*pgmo.ReplicationSlot{
			{Name: "old", Type: "logical", Database: "app", RestartLSN: 0x1000000, CurrentLSN: 0x3000000,
				WALStatus: "extended", SafeWALSize: -1, InactiveSince: at.Add(-2 * time.Hour), SampledAt: at},
			{Name: "standby1", Type: "physical", Active: true, ActivePID: 101, RestartLSN: 0x2F00000, CurrentLSN: 0x3000000, WALStatus: "reserved"},
			{Name: "sub1", Type: "logical", Database: "app", Active: true, ActivePID: 102, RestartLSN: 0x3000000, CurrentLSN: 0x3000000, WALStatus: "reserved"},
		},
		subs: joinSubscriptions(
			[]*pgmo.SubscriptionWorker{{SubscriptionOID: 7, Subscription: "s1", Database: "copy", WorkerType: "apply", PID: 201,
				ReceivedLSN: 0x3000000, LastMessageReceiptTime: at.Add(-3 * time.Second), SampledAt: at}},
			[]*pgmo.SubscriptionStats{{SubscriptionOID: 7, ApplyErrorCount: 2}},
			[]*pgmo.Subscription{{OID: 7, Name: "s1", Enabled: true, SlotName: "sub1"}}),
		at: at,
	}
}

func TestRDSenderRows(t *testing.T) {
	rows := rdSenderRows(rdTestSnapshot().senders)
	if len(rows) != 2 || len(rows[0]) != len(rdSenderColumns) || len(rows[1]) != len(rdSenderColumns) {
		t.Fatalf("rows = %v", rows)
	}
	want := []string{"101", "standby1", "10.0.0.2:5000", "streaming", "async", "0/3000000", "0/2F00000",
		"1.0 MB", "0s", "0s", "1s", "standby1"}
	if !slices.Equal(rows[0], want) {
		t.Errorf("standby row = %v, want %v", rows[0], want)
	}
	if rows[1][2] != "local socket" {
		t.Errorf("socket client = %q", rows[1][2])
	}
	if got := rows[1][8:11]; !slices.Equal(got, []string{rdUnknown, rdUnknown, rdUnknown}) {
		t.Errorf("invalid sender lag = %v, want three unknown measurements", got)
	}
	// Withheld details are unknown, not zero; the slot is still the server's.
	hidden := rdSenderRows([]*pgmo.WALSender{{PID: 5, DetailsHidden: true, SlotName: "s"}})[0]
	if len(hidden) != len(rdSenderColumns) || hidden[3] != rdUnknown || hidden[7] != rdUnknown || hidden[len(hidden)-1] != "s" {
		t.Errorf("hidden row = %v", hidden)
	}
}

func TestRDSenderLagValidityIndependent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sender pgmo.WALSender
		want   []string
	}{
		{
			name: "valid zero measurements",
			sender: pgmo.WALSender{
				WriteLagValid: true, FlushLagValid: true, ReplayLagValid: true,
			},
			want: []string{"0s", "0s", "0s"},
		},
		{
			name: "invalid positive values remain unknown",
			sender: pgmo.WALSender{
				WriteLag: time.Second, FlushLag: 2 * time.Second, ReplayLag: 3 * time.Second,
			},
			want: []string{rdUnknown, rdUnknown, rdUnknown},
		},
		{
			name: "each measurement keeps independent validity",
			sender: pgmo.WALSender{
				WriteLag: 0, WriteLagValid: true,
				FlushLag:  2 * time.Second,
				ReplayLag: 500 * time.Millisecond, ReplayLagValid: true,
			},
			want: []string{"0s", rdUnknown, "500ms"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := rdSenderRows([]*pgmo.WALSender{&tc.sender})[0]
			if got := row[8:11]; !slices.Equal(got, tc.want) {
				t.Errorf("lag columns = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRDSlotIssues(t *testing.T) {
	if rdSlotColumns[6] != "WAL distance" || rdSlotColumns[7] != "Safe WAL headroom" {
		t.Fatalf("slot columns = %v", rdSlotColumns)
	}
	snap := rdTestSnapshot()
	rows := rdSlotRows(snap.slots, snap.walRetention)
	if got := rows[0][len(rows[0])-1]; got != "Inactive for 2h 00m, retaining WAL; unlimited retention; WAL may accumulate" {
		t.Errorf("inactive slot issues = %q", got)
	}
	if got := rows[0][6]; got != "32.0 MB" {
		t.Errorf("WAL distance = %q", got)
	}
	if got := rows[0][7]; got != "Unlimited" {
		t.Errorf("safe WAL headroom = %q", got)
	}
	if got := rows[1][len(rows[1])-1]; got != "Unlimited retention; WAL may accumulate" {
		t.Errorf("unlimited-retention slot issues = %q", got)
	}
	lost := &pgmo.ReplicationSlot{Name: "x", WALStatus: "lost", InvalidationReason: "wal_removed"}
	if got := rdSlotIssues(lost, slotWALRetentionUnknown); got != "Invalidated: wal_removed" {
		t.Errorf("lost slot issues = %q", got)
	}
	if !replicationSlotLost(lost) || !strings.Contains(replicationSlotLabel(lost), "lost") {
		t.Errorf("lost slot label = %q", replicationSlotLabel(lost))
	}
}

func TestRDSlotTooltipShowsFullClippedRiskAndName(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	longName := "very_long_replication_slot_name_for_narrow_terminal"
	snap := rdSnapshot{
		recovery:     &pgmo.RecoveryStatus{CurrentLSN: 0x900000, SampledAt: at},
		walRetention: slotWALRetentionUnknown,
		slots: []*pgmo.ReplicationSlot{{
			Name: longName, Type: "logical", Database: "app", RestartLSN: 0x100000, CurrentLSN: 0x900000,
			WALStatus: "unreserved", SafeWALSize: -65536, SafeWALSizeValid: true,
			InactiveSince: at.Add(-10 * time.Minute), SampledAt: at,
		}},
		at: at,
	}
	d := rdTestDashboard(t, snap, 84, 24)
	d.regions.Select(rdSlots)
	screen := tuikittest.NewScreen(84, 24)
	d.DrawContent(frameScreen{screen}) // settle widths before selection, like the first UI frame
	grid := d.sections[rdSlots].grid
	grid.SetSelectedCell(0, 10)
	d.DrawContent(frameScreen{screen})
	if x, y, ok := screen.Find("WAL limit exceeded"); !ok {
		t.Fatal("risk text is not visible after scrolling to Issues")
	} else {
		grid.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
	}
	d.DrawOverlay(frameScreen{screen})
	shown := screen.Snapshot()
	plain := strings.Join(strings.Fields(strings.ReplaceAll(shown, "│", " ")), " ")
	if !strings.Contains(plain, "removal risks slot loss") || !strings.Contains(plain, "Inactive for 10m 00s, retaining WAL") {
		t.Fatalf("clipped issue tooltip did not show the complete combined risk:\n%s", shown)
	}

	grid.SetSelectedCell(0, 0)
	d.DrawContent(frameScreen{screen})
	if x, y, ok := screen.Find("very_long_replication_s"); !ok {
		t.Fatal("long slot name is not visible after scrolling to Slot")
	} else {
		grid.HandleMouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
	}
	d.DrawOverlay(frameScreen{screen})
	if !strings.Contains(screen.Snapshot(), longName) {
		t.Fatal("slot-name tooltip did not reveal the full name")
	}
}

func TestRDSlotRetentionIssues(t *testing.T) {
	base := pgmo.ReplicationSlot{Name: "slot", Active: true, RestartLSN: 0x10, CurrentLSN: 0x2010, WALStatus: "reserved"}
	cases := []struct {
		name      string
		slot      pgmo.ReplicationSlot
		retention slotWALRetention
		want      string
	}{
		{name: "negative headroom", slot: func() pgmo.ReplicationSlot { s := base; s.SafeWALSize, s.SafeWALSizeValid = -1, true; return s }(), want: "WAL limit exceeded; checkpoint risks slot loss"},
		{name: "zero headroom", slot: func() pgmo.ReplicationSlot { s := base; s.SafeWALSizeValid = true; return s }(), want: "No headroom; checkpoint risks slot loss"},
		{name: "unreserved", slot: func() pgmo.ReplicationSlot { s := base; s.WALStatus = "unreserved"; return s }(), want: "WAL unreserved; checkpoint may remove WAL"},
		{name: "unreserved negative", slot: func() pgmo.ReplicationSlot {
			s := base
			s.WALStatus, s.SafeWALSize, s.SafeWALSizeValid = "unreserved", -1, true
			return s
		}(), want: "WAL limit exceeded; removal risks slot loss"},
		{name: "lost without reason", slot: func() pgmo.ReplicationSlot { s := base; s.WALStatus = "lost"; return s }(), want: "WAL removed"},
		{name: "invalidated with reason", slot: func() pgmo.ReplicationSlot { s := base; s.InvalidationReason = "wal_removed"; return s }(), want: "Invalidated: wal_removed"},
		{name: "inactive retaining WAL", slot: func() pgmo.ReplicationSlot { s := base; s.Active = false; return s }(), want: "Inactive, retaining WAL; WAL headroom unknown"},
		{name: "inactive without restart position", slot: func() pgmo.ReplicationSlot { s := base; s.Active, s.RestartLSN = false, 0; return s }(), want: ""},
		{name: "confirmed unlimited and retaining WAL", slot: base, retention: slotWALRetentionUnlimited, want: "Unlimited retention; WAL may accumulate"},
		{name: "inactive unlimited retention combines warnings", slot: func() pgmo.ReplicationSlot { s := base; s.Active = false; return s }(), retention: slotWALRetentionUnlimited, want: "Inactive, retaining WAL; unlimited retention; WAL may accumulate"},
		{name: "unavailable headroom and config", slot: base, want: "WAL headroom unknown"},
		{name: "extended alone is healthy", slot: func() pgmo.ReplicationSlot {
			s := base
			s.WALStatus = "extended"
			s.SafeWALSize, s.SafeWALSizeValid = 100, true
			return s
		}(), want: ""},
		{name: "lost invalidation is not duplicated", slot: func() pgmo.ReplicationSlot {
			s := base
			s.WALStatus, s.InvalidationReason = "lost", "wal_removed"
			return s
		}(), want: "Invalidated: wal_removed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rdSlotIssues(&tc.slot, tc.retention); got != tc.want {
				t.Errorf("rdSlotIssues() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSafeWALHeadroom(t *testing.T) {
	base := pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "reserved"}
	cases := []struct {
		name      string
		slot      pgmo.ReplicationSlot
		retention slotWALRetention
		want      string
	}{
		{name: "SQL NULL with finite retention", slot: base, retention: slotWALRetentionFinite, want: rdUnknown},
		{name: "SQL NULL with missing configuration", slot: base, want: rdUnknown},
		{name: "SQL NULL with unlimited retention", slot: base, retention: slotWALRetentionUnlimited, want: "Unlimited"},
		{name: "measured negative one", slot: pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "extended", SafeWALSize: -1, SafeWALSizeValid: true}, retention: slotWALRetentionUnlimited, want: "-1 B"},
		{name: "measured negative megabytes", slot: pgmo.ReplicationSlot{SafeWALSize: -41757704, SafeWALSizeValid: true}, want: "-39.8 MB"},
		{name: "measured negative exact kilobyte", slot: pgmo.ReplicationSlot{SafeWALSize: -2048, SafeWALSizeValid: true}, want: "-2 KB"},
		{name: "measured negative bytes", slot: pgmo.ReplicationSlot{SafeWALSize: -512, SafeWALSizeValid: true}, want: "-512 B"},
		{name: "measured zero", slot: pgmo.ReplicationSlot{SafeWALSizeValid: true}, want: "0 B"},
		{name: "measured positive exact kilobyte", slot: pgmo.ReplicationSlot{SafeWALSize: 2048, SafeWALSizeValid: true}, want: "2 KB"},
		{name: "measured positive fractional megabytes", slot: pgmo.ReplicationSlot{SafeWALSize: 41757704, SafeWALSizeValid: true}, want: "39.8 MB"},
		{name: "reserved unlimited", slot: base, retention: slotWALRetentionUnlimited, want: "Unlimited"},
		{name: "extended unlimited", slot: pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "extended"}, retention: slotWALRetentionUnlimited, want: "Unlimited"},
		{name: "unreserved", slot: pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "unreserved"}, retention: slotWALRetentionUnlimited, want: rdUnknown},
		{name: "lost", slot: pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "lost"}, retention: slotWALRetentionUnlimited, want: rdUnknown},
		{name: "invalidated", slot: pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "extended", InvalidationReason: "wal_removed"}, retention: slotWALRetentionUnlimited, want: rdUnknown},
		{name: "conflicting", slot: pgmo.ReplicationSlot{RestartLSN: 0x10, WALStatus: "reserved", Conflicting: true}, retention: slotWALRetentionUnlimited, want: rdUnknown},
		{name: "missing restart LSN", slot: pgmo.ReplicationSlot{WALStatus: "reserved"}, retention: slotWALRetentionUnlimited, want: rdUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeWALHeadroom(&tc.slot, tc.retention); got != tc.want {
				t.Errorf("safeWALHeadroom() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRDSubscriptionRows(t *testing.T) {
	snap := rdTestSnapshot()
	row := rdSubscriptionRows(snap.subs)[0]
	want := []string{"copy", "s1", "True", "apply", "201", "0/3000000", "", "3s ago", "2", "0", "2 error(s)"}
	if !slices.Equal(row, want) {
		t.Errorf("row = %v, want %v", row, want)
	}
	// A subscription no worker runs for: disabled says why; enabled, it is
	// failing.
	idle := rdSubscription{worker: &pgmo.SubscriptionWorker{SubscriptionOID: 8}, sub: &pgmo.Subscription{Enabled: false}}
	if got := rdSubscriptionIssues(idle); got != "Disabled" {
		t.Errorf("disabled issues = %q", got)
	}
	idle.sub.Enabled = true
	if got := rdSubscriptionIssues(idle); got != "No worker running" {
		t.Errorf("enabled idle issues = %q", got)
	}
}

func TestRDRoleSummary(t *testing.T) {
	got := rdRoleSummary(rdTestSnapshot())
	for _, want := range []string{"Role: Primary", "WAL: 0/3000000", "WAL senders: 2", "Slots: 3 (1 inactive)", "Subscriptions: 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary %q lacks %q", got, want)
		}
	}
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	standby := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{InRecovery: true, ReplayLSN: 0x10, ReceiveLSN: 0x20,
			LastReplayTime: at.Add(-5 * time.Second), SampledAt: at, ReplayPauseState: "paused"},
		receiver: &pgmo.WALReceiver{Status: "streaming", SenderHost: "primary", SenderPort: 5432, SlotName: "standby1"},
	}
	got = rdRoleSummary(standby)
	for _, want := range []string{"Role: Standby (replay paused)", "Last replayed txn age: 5s", "Receiver: streaming from primary:5432, slot standby1"} {
		if !strings.Contains(got, want) {
			t.Errorf("standby summary %q lacks %q", got, want)
		}
	}
}

func TestRDRoleSummaryReplayAge(t *testing.T) {
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	streaming := &pgmo.WALReceiver{Status: "streaming", SenderHost: "primary", SenderPort: 5432}
	for _, tc := range []struct {
		name     string
		recovery pgmo.RecoveryStatus
		receiver *pgmo.WALReceiver
		want     string
		also     []string
		absent   string
	}{
		{
			name: "idle standby with no WAL backlog",
			recovery: pgmo.RecoveryStatus{InRecovery: true, ReceiveLSN: 0x200, ReplayLSN: 0x200,
				LastReplayTime: at.Add(-time.Hour), SampledAt: at},
			receiver: streaming,
			want:     "Last replayed txn age: 1h 00m",
			also:     []string{"Replayed: 0/200", "Received: 0/200"},
		},
		{
			name: "active standby",
			recovery: pgmo.RecoveryStatus{InRecovery: true, ReceiveLSN: 0x300, ReplayLSN: 0x300,
				LastReplayTime: at.Add(-2 * time.Second), SampledAt: at},
			receiver: streaming,
			want:     "Last replayed txn age: 2s",
		},
		{
			name: "paused standby with received WAL backlog",
			recovery: pgmo.RecoveryStatus{InRecovery: true, ReceiveLSN: 0x400, ReplayLSN: 0x300,
				LastReplayTime: at.Add(-25 * time.Second), SampledAt: at, ReplayPauseState: "paused"},
			receiver: streaming,
			want:     "Last replayed txn age: 25s",
			also:     []string{"Role: Standby (replay paused)", "Replayed: 0/300", "Received: 0/400"},
		},
		{
			name: "disconnected standby",
			recovery: pgmo.RecoveryStatus{InRecovery: true, ReceiveLSN: 0x300, ReplayLSN: 0x300,
				LastReplayTime: at.Add(-time.Minute), SampledAt: at},
			want: "Last replayed txn age: 1m 00s",
			also: []string{"Receiver: not running"},
		},
		{
			name:     "promoted standby",
			recovery: pgmo.RecoveryStatus{CurrentLSN: 0x400, LastReplayTime: at.Add(-time.Minute), SampledAt: at},
			want:     "Role: Primary",
			absent:   "Last replayed txn age:",
		},
		{
			name:     "unavailable replay timestamp",
			recovery: pgmo.RecoveryStatus{InRecovery: true, ReceiveLSN: 0x300, ReplayLSN: 0x300, SampledAt: at},
			want:     "Last replayed txn age: —",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rdRoleSummary(rdSnapshot{recovery: &tc.recovery, receiver: tc.receiver})
			if !strings.Contains(got, tc.want) {
				t.Errorf("summary %q lacks %q", got, tc.want)
			}
			for _, want := range tc.also {
				if !strings.Contains(got, want) {
					t.Errorf("summary %q lacks %q", got, want)
				}
			}
			if tc.absent != "" && strings.Contains(got, tc.absent) {
				t.Errorf("summary %q unexpectedly contains %q", got, tc.absent)
			}
		})
	}
}

func TestRDNoteReplicationEmptyState(t *testing.T) {
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	standalone := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{SampledAt: at},
	}
	streaming := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{InRecovery: true, SampledAt: at},
		receiver: &pgmo.WALReceiver{Status: "streaming", SenderHost: "primary", SenderPort: 5432},
	}
	disconnected := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{InRecovery: true, SampledAt: at},
	}
	cascading := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{InRecovery: true, SampledAt: at},
		receiver: &pgmo.WALReceiver{Status: "streaming", SenderHost: "async-standby", SenderPort: 5432},
	}
	restricted := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{InRecovery: true, SampledAt: at},
		receiver: &pgmo.WALReceiver{DetailsHidden: true},
	}
	primaryWithSender := rdSnapshot{
		recovery: &pgmo.RecoveryStatus{SampledAt: at},
		senders:  []*pgmo.WALSender{{PID: 101, State: "streaming"}},
	}

	for _, tc := range []struct {
		name string
		snap rdSnapshot
		want string
	}{
		{name: "standalone primary", snap: standalone, want: "Nothing replicates from or to this server: no WAL sender, slot or subscription."},
		{name: "streaming standby", snap: streaming, want: "Enter on a sender or a subscription goes to its slot; on a slot, to the sender using it."},
		{name: "disconnected standby", snap: disconnected, want: "Nothing replicates from or to this server: no WAL sender, slot or subscription."},
		{name: "cascading standby", snap: cascading, want: "Enter on a sender or a subscription goes to its slot; on a slot, to the sender using it."},
		{name: "restricted role receiver", snap: restricted, want: "The server shows WAL sender and receiver details only to roles with pg_read_all_stats."},
		{name: "primary with WAL sender", snap: primaryWithSender, want: "Enter on a sender or a subscription goes to its slot; on a slot, to the sender using it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := rdTestDashboard(t, tc.snap, 120, 40)
			if got := d.note(); got != tc.want {
				t.Errorf("note() = %q, want %q", got, tc.want)
			}
		})
	}
}

// rdSplit sizes sections to their rows when they fit, else shares the
// room, and drops the later ones when even their least does not fit.
func TestRDSplit(t *testing.T) {
	for _, c := range []struct {
		avail int
		wants []int
		want  []int
	}{
		{30, []int{4, 5, 4}, []int{4, 5, 18}},
		{20, []int{10, 10, 10}, []int{5, 5, 7}},
		{20, []int{4, 30, 30}, []int{4, 6, 7}},
		{10, []int{4, 4, 4}, []int{4, 4, 0}},
		{3, []int{4, 4, 4}, []int{0, 0, 0}},
	} {
		got := rdSplit(c.avail, c.wants)
		if !slices.Equal(got, c.want) {
			t.Errorf("rdSplit(%d, %v) = %v, want %v", c.avail, c.wants, got, c.want)
		}
		used := 0
		for _, h := range got {
			if h > 0 {
				used += h + 1
			}
		}
		if used > c.avail {
			t.Errorf("rdSplit(%d, %v) uses %d lines", c.avail, c.wants, used)
		}
	}
}

// Enter goes from a sender to its slot, from that slot back to the sender,
// and from a subscription to its slot.
func TestRDDrill(t *testing.T) {
	d := rdTestDashboard(t, rdTestSnapshot(), 120, 40)
	d.regions.Select(rdSenders)
	d.sections[rdSenders].grid.SetSelectedRow(1) // sub1's sender
	if !d.HandleKey(key(tcell.KeyEnter)) {
		t.Fatal("Enter on a sender was not handled")
	}
	if d.regions.Selected() != rdSlots || d.sections[rdSlots].grid.SelectedRow() != 2 {
		t.Fatalf("after Enter: focus %d row %d, want slots row 2", d.regions.Selected(), d.sections[rdSlots].grid.SelectedRow())
	}
	d.HandleKey(key(tcell.KeyEnter))
	if d.regions.Selected() != rdSenders || d.sections[rdSenders].grid.SelectedRow() != 1 {
		t.Fatalf("back from the slot: focus %d row %d, want senders row 1", d.regions.Selected(), d.sections[rdSenders].grid.SelectedRow())
	}
	d.regions.Select(rdSubscriptions)
	d.HandleKey(key(tcell.KeyEnter))
	if d.regions.Selected() != rdSlots || d.sections[rdSlots].grid.SelectedRow() != 2 {
		t.Errorf("from the subscription: focus %d row %d, want slots row 2", d.regions.Selected(), d.sections[rdSlots].grid.SelectedRow())
	}
	// An inactive slot has no sender: Enter is the grid's.
	d.sections[rdSlots].grid.SetSelectedRow(0)
	if d.drill() {
		t.Error("an inactive slot drilled")
	}
}

// A refresh keeps the cursor on the sender, slot or subscription worker, not on
// the row number; one that is gone leaves it on the nearest row.
func TestRDRefreshKeepsTheRow(t *testing.T) {
	senders := func(pids ...int) (s rdSnapshot) {
		for _, pid := range pids {
			s.senders = append(s.senders, &pgmo.WALSender{PID: pid})
		}
		return s
	}
	slots := func(names ...string) (s rdSnapshot) {
		for _, n := range names {
			s.slots = append(s.slots, &pgmo.ReplicationSlot{Name: n})
		}
		return s
	}
	subs := func(workers ...pgmo.SubscriptionWorker) (s rdSnapshot) {
		for _, w := range workers {
			s.subs = append(s.subs, rdSubscription{worker: &w})
		}
		return s
	}
	none := func(oid pgmo.OID) pgmo.SubscriptionWorker { return pgmo.SubscriptionWorker{SubscriptionOID: oid} }
	apply := func(oid pgmo.OID, pid int) pgmo.SubscriptionWorker {
		return pgmo.SubscriptionWorker{SubscriptionOID: oid, WorkerType: "apply", PID: pid}
	}
	parallel := func(oid pgmo.OID, pid int) pgmo.SubscriptionWorker {
		return pgmo.SubscriptionWorker{SubscriptionOID: oid, WorkerType: "parallel apply", PID: pid}
	}
	sync := func(oid pgmo.OID, pid int, rel pgmo.OID) pgmo.SubscriptionWorker {
		return pgmo.SubscriptionWorker{SubscriptionOID: oid, WorkerType: "table synchronization", PID: pid, RelationOID: rel}
	}
	for _, tc := range []struct {
		name      string
		sec       int
		old, new  rdSnapshot
		sel, want int
	}{
		{"sender: one left as another arrived", rdSenders, senders(1, 2, 3), senders(2, 3, 4), 1, 0},
		{"sender: one added above", rdSenders, senders(2, 3), senders(1, 2, 3), 1, 2},
		{"sender: gone", rdSenders, senders(1, 2, 3), senders(1, 3), 1, 1},
		{"sender: the last gone", rdSenders, senders(1, 2, 3), senders(1, 2), 2, 1},
		{"slot: one left as another arrived", rdSlots, slots("a", "c", "d"), slots("c", "d", "e"), 1, 0},
		{"slot: one added above", rdSlots, slots("b", "c"), slots("a", "b", "c"), 1, 2},
		{"slot: gone, same count", rdSlots, slots("a", "b", "c"), slots("a", "c", "d"), 1, 1},
		{"slot: all gone", rdSlots, slots("a", "b"), slots(), 1, -1},
		{"subscription: another order", rdSubscriptions, subs(apply(7, 30), apply(8, 31)), subs(apply(8, 31), apply(7, 30)), 0, 1},
		{"subscription: worker restarted below a sync worker", rdSubscriptions,
			subs(apply(7, 30), sync(7, 31, 500)), subs(sync(7, 31, 500), apply(7, 40)), 0, 1},
		{"subscription: worker started", rdSubscriptions,
			subs(none(7), none(8)), subs(sync(7, 31, 500), apply(7, 32), none(8)), 0, 1},
		{"subscription: a table's sync worker restarted", rdSubscriptions,
			subs(apply(7, 30), sync(7, 31, 500), sync(7, 32, 501)), subs(apply(7, 30), sync(7, 32, 501), sync(7, 33, 500)), 1, 2},
		{"subscription: a parallel worker", rdSubscriptions,
			subs(apply(7, 30), parallel(7, 31), parallel(7, 32)), subs(apply(7, 30), parallel(7, 32), parallel(7, 33)), 2, 1},
		{"subscription: sync finished", rdSubscriptions,
			subs(apply(7, 30), sync(9, 31, 500), apply(9, 32)), subs(apply(7, 30), none(8), apply(9, 32)), 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := rdTestDashboard(t, tc.old, 120, 40)
			g := d.sections[tc.sec].grid
			g.SetSelectedRow(tc.sel)
			d.showSnapshot(tc.new)
			if got := g.SelectedRow(); got != tc.want {
				t.Errorf("cursor on row %d, want %d", got, tc.want)
			}
		})
	}
}

// Tab walks the sections and leaves after the last; Shift+Tab from the
// first leaves too.
func TestRDTab(t *testing.T) {
	d := rdTestDashboard(t, rdTestSnapshot(), 120, 40)
	d.FocusEntry(false)
	for _, want := range []int{rdSlots, rdSubscriptions} {
		if !d.HandleKey(key(tcell.KeyTab)) || d.regions.Selected() != want {
			t.Fatalf("Tab: focus %d, want %d", d.regions.Selected(), want)
		}
	}
	if d.HandleKey(key(tcell.KeyTab)) {
		t.Error("Tab past the last section stayed in the panel")
	}
	if d.regions.Selected() != rdSenders {
		t.Errorf("after leaving, focus %d, want the first", d.regions.Selected())
	}
	if d.HandleKey(key(tcell.KeyBacktab)) {
		t.Error("Shift+Tab before the first section stayed in the panel")
	}
	d.FocusEntry(true)
	if d.regions.Selected() != rdSubscriptions {
		t.Errorf("reverse entry: focus %d, want the last", d.regions.Selected())
	}
}

// Every replication node offers Show Dashboard; nothing else does.
func TestReplicationMenuItems(t *testing.T) {
	a := newTestApp()
	sc := addTestConn(a, "srv")
	for nt := range nodeTypeCount {
		n := &explorerNode{label: "x", data: nodeData{Type: nt, Name: "x", conn: sc}}
		got := menuLabels(a.replicationMenuItems(n))
		want := []string(nil)
		if replicationDashboardTypes[nt] {
			want = []string{"Show Dashboard"}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s offers %v, want %v", nodeTypeName(nt), got, want)
		}
	}
}

// The hint row is a passive menu-bar strip: the whole row on the bar's ground,
// the key legend one column in and dimmed, nothing outside the row touched, and
// the legend following the pause state.
func TestRDHintRowIsADimLegendOnTheMenuBar(t *testing.T) {
	d := &ReplicationDashboard{}
	d.paused.Store(true)
	s := tuikittest.NewScreen(120, 3)
	r := core.Rect{X: 2, Y: 1, W: 70, H: 1}
	d.drawHint(s, r)

	bar := theme.StyleMenuBar()
	dim := bar.Foreground(theme.Active().TextDim)
	legend := screenRow(s, r.Y, r.X+1, r.Right()-1)
	if !strings.HasPrefix(legend, "F5 Refresh") || !strings.Contains(legend, "P Resume") {
		t.Errorf("legend %q, want it to start with F5 Refresh and offer P Resume", legend)
	}
	for _, x := range []int{r.X, r.Right() - 1} {
		if str, st, _ := s.Get(x, r.Y); str != " " || st != bar {
			t.Errorf("edge cell %d = %q %v, want the bar's blank ground", x, str, st)
		}
	}
	if _, st, _ := s.Get(r.X+1, r.Y); st != dim {
		t.Errorf("legend style %v, want dim on the menu bar", st)
	}
	for _, x := range []int{r.X - 1, r.Right()} {
		if _, st, _ := s.Get(x, r.Y); st == bar {
			t.Errorf("cell %d outside the row was painted", x)
		}
	}
}
