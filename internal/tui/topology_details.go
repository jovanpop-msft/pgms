package tui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// topology_details.go is the text about the selected card or row, and the pane that shows it.

func (d *TopologyDashboard) selectedDetail() topologyDisplayRow {
	if !d.modeSelect && d.view == topologyGraphView {
		if tile := d.graphTileByKey(d.graphSelected); tile != nil {
			return tile.item.row
		}
		return topologyDisplayRow{}
	}
	row := d.grid.SelectedRow()
	if row >= 0 && row < len(d.rows) {
		return d.rows[row]
	}
	return topologyDisplayRow{}
}

func (d *TopologyDashboard) semanticDetails(lines []string) []string {
	if tile := d.graphTileByKey(d.graphSelected); tile != nil && len(tile.item.row.detailLines) > 0 {
		lines = tile.item.row.detailLines
	}
	for _, row := range topologyDisplayRows(d.snapshot, d.knownLabels) {
		r := row.relationship
		if r == nil || !d.showsRelationship(r) {
			continue
		}
		lines = append(lines, topologyDetailLines(row)...)
	}
	for _, finding := range d.diagnostics() {
		lines = append(lines, finding.severity+" · "+finding.server+" · "+finding.explanation, finding.evidence, finding.investigation)
	}
	return lines
}

func topologyDetailLines(row topologyDisplayRow) []string {
	if row.diagnostic != nil {
		v := row.diagnostic
		return []string{v.severity + " · " + v.server, v.explanation, "Evidence · " + v.evidence, "DBA investigation · " + v.investigation}
	}
	if row.detailLines != nil {
		return row.detailLines
	}
	if row.node != nil {
		n := row.node
		monitoring := topologyMonitoringState(n)
		if !n.Open {
			monitoring += "; registered session unavailable"
		}
		registration := "Registration · " + row.label
		if n.Route != "" {
			registration += " · " + n.Route
		}
		if row.userName != "" {
			registration += " · " + row.userName
		}
		lines := []string{
			registration,
			"Roles · physical " + string(n.Role) + " · logical " + row.logicalRole,
			"Monitoring · " + monitoring,
			"Replication · " + row.replicationStatus,
		}
		if n.Version != "" {
			lines = append(lines, "Server · PostgreSQL "+n.Version)
		}
		if hasHiddenTopologyFamily(n) {
			lines = append(lines, "Access · some monitoring details restricted")
		}
		for _, family := range []topology.Family{topology.FamilyInfo, topology.FamilyRole, topology.FamilySenders, topology.FamilySlots, topology.FamilyReceiver, topology.FamilySubscriptions, topology.FamilyWorkers} {
			if result, ok := n.Results[family]; ok {
				lines = append(lines, fmt.Sprintf("%s · %s · %s", family, result.State, result.Err))
			}
		}
		if row.relationship != nil {
			lines = append(lines, topologyRelationshipDetailLines(row)...)
		}
		return lines
	}
	if row.connectionError != nil {
		failure := row.connectionError
		return []string{"Registration · " + row.label, "Monitoring · " + string(failure.State), "Error · " + failure.Message}
	}
	if row.relationship == nil {
		return []string{"No observation selected"}
	}
	return topologyRelationshipDetailLines(row)
}

func topologyRelationshipDetailLines(row topologyDisplayRow) []string {
	r := row.relationship
	if r == nil {
		return nil
	}
	lines := []string{"Replication · " + string(r.Kind) + " · " + string(r.State),
		"Direction · " + row.fromLabel + " → " + row.toLabel,
		"Evidence · " + string(r.Confidence)}
	if len(r.Candidates) > 0 {
		candidates := row.candidateLabels
		if len(candidates) == 0 {
			candidates = r.Candidates
		}
		lines = append(lines, "Candidates · "+strings.Join(candidates, ", "))
	}
	if r.Sender != nil {
		lines = append(lines, "Sender · "+orNone(r.Sender.SyncState)+" · slot "+orNone(r.Sender.SlotName), fmt.Sprintf("Session · PID %d · %s · application %s · client %s:%d", r.Sender.PID, r.Sender.State, r.Sender.ApplicationName, r.Sender.ClientAddr, r.Sender.ClientPort))
	}
	if r.Receiver != nil {
		lines = append(lines, "Receiver · "+orNone(r.Receiver.Status)+" · upstream "+topology.CanonicalEndpoint(r.Receiver.SenderHost, r.Receiver.SenderPort).String(), fmt.Sprintf("Receiver PID %d · slot %s · timeline %d/%d", r.Receiver.PID, r.Receiver.SlotName, r.Receiver.ReceiveTimeline, r.Receiver.ReceivedTimeline))
	}
	if r.Subscription != nil {
		lines = append(lines, "Logical roles · publisher unknown · subscriber observed")
		lines = append(lines, "Subscription · "+r.Subscription.Name+" · "+enabledLabel(r.Subscription.Enabled)+" · slot "+orNone(r.Subscription.SlotName), "Database · "+r.Subscription.Database+" · publications "+strings.Join(r.Subscription.Publications, ", "))
	}
	for _, evidence := range r.Evidence {
		lines = append(lines, "Evidence · "+evidence)
	}
	if !r.FirstSeen.IsZero() {
		lines = append(lines, "Observed · first "+r.FirstSeen.Local().Format("15:04:05"))
		if !r.LastSeen.IsZero() && !r.LastSeen.Equal(r.FirstSeen) {
			lines[len(lines)-1] += " · last " + r.LastSeen.Local().Format("15:04:05")
		}
	}
	if !r.StaleAt.IsZero() {
		lines = append(lines, "Stale since · "+r.StaleAt.Local().Format("2006-01-02 15:04:05"))
	}
	return lines
}

func enabledLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

func (d *TopologyDashboard) drawTopologyDetails(s tcell.Screen, rect core.Rect) {
	if rect.W < 4 || rect.H < 2 {
		return
	}
	core.DrawTextClipped(s, rect.X+1, rect.Y, rect.W-2, theme.StyleTitleActive(), "Selected details")
	lines := []string{}
	if d.modeSelect {
		lines = []string{fmt.Sprintf("%d selected. Press Enter to collect.", d.selectedCount())}
	} else if d.hasSnapshot || d.view == topologyDiagnosticsView {
		if d.view == topologyDiagnosticsView && len(d.rows) == 0 {
			lines = []string{"No diagnostic findings"}
			if d.diagnosticFilter != "" {
				lines[0] += " with severity " + d.diagnosticFilter
			}
		} else {
			lines = topologyDetailLines(d.selectedDetail())
			if d.view == topologyGraphView {
				lines = d.semanticDetails(lines)
			}
		}
		if d.stale && d.err != nil {
			lines = append([]string{"Sample: stale · " + errorLine(d.err.Error())}, lines...)
		}
	}
	key := topologyDisplayRowKey(d.selectedDetail())
	if key != d.detailKey {
		d.detailKey = key
		d.detailOffset = 0
	}
	lineY, lineH, width := rect.Y+1, max(0, rect.H-2), max(0, rect.W-2)
	var wrapped []string
	for _, line := range lines {
		wrapped = append(wrapped, core.WrapTextLimit(line, width, max(1, core.DisplayWidth(line)))...)
	}
	d.detailOffset = max(0, min(d.detailOffset, len(wrapped)-lineH))
	if len(wrapped) > lineH {
		core.DrawTextClipped(s, rect.X+1, rect.Y, width, theme.StyleTitleActive(), "Selected details · Ctrl+↑/↓ scroll")
	}
	for _, part := range wrapped[d.detailOffset:min(len(wrapped), d.detailOffset+lineH)] {
		core.DrawTextClipped(s, rect.X+1, lineY, width, theme.StylePanel(), part)
		lineY++
	}
}
