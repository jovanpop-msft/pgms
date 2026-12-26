package tui

import (
	"fmt"
	"strings"

	"github.com/radix29/pgms/internal/topology"
)

// topology_rows.go is the rows of the panel's grid, which the graph and the details also read.

type topologyDisplayRow struct {
	kind, label, status string
	logicalRole         string
	replicationStatus   string
	fromLabel, toLabel  string
	fromRole, toRole    string
	candidateLabels     []string
	userName            string
	node                *topology.Node
	relationship        *topology.Relationship
	connectionError     *topology.ConnectionError
	diagnostic          *topologyDiagnostic
	detailLines         []string
}

// refreshTopologyRows shows the snapshot. While servers are being chosen the
// grid lists those, and beginCollection refreshes on leaving.
func (d *TopologyDashboard) refreshTopologyRows() {
	if d.modeSelect {
		return
	}
	selectedKey := ""
	selected := d.grid.SelectedRow()
	if selected >= 0 && selected < len(d.rows) {
		selectedKey = topologyDisplayRowKey(d.rows[selected])
	}
	allRows := topologyDisplayRows(d.snapshot, d.knownLabels)
	if d.view == topologyDiagnosticsView {
		allRows = nil
		for _, diagnostic := range d.diagnostics() {
			if d.diagnosticFilter != "" && diagnostic.severity != d.diagnosticFilter {
				continue
			}
			allRows = append(allRows, topologyDisplayRow{kind: diagnostic.severity, label: diagnostic.server, status: diagnostic.explanation, diagnostic: &diagnostic})
		}
	}
	if d.stale {
		for i := range allRows {
			allRows[i].status = "stale · " + allRows[i].status
		}
	}
	d.rows = make([]topologyDisplayRow, 0, len(allRows))
	for _, row := range allRows {
		if d.view == topologyDiagnosticsView || topologyRowMatchesFilter(row, d.filterText) {
			d.rows = append(d.rows, row)
		}
	}
	data := make([][]string, len(d.rows))
	users := make(map[string]string, len(d.registrations))
	for _, registration := range d.registrations {
		if registration.conn != nil {
			users[registration.id] = strings.TrimSpace(registration.conn.Opts.User)
		}
	}
	for i, row := range d.rows {
		if row.node != nil {
			row.userName = users[row.node.ID]
			d.rows[i] = row
		}
		data[i] = []string{row.kind, row.label, row.status}
	}
	if d.view == topologyDiagnosticsView {
		for i, row := range d.rows {
			data[i] = append(data[i], row.diagnostic.evidence, row.diagnostic.investigation)
		}
		d.grid.SetData([]string{"Severity", "Affected server", "Explanation", "Evidence", "DBA investigation"}, data)
	} else {
		d.grid.SetData([]string{"Item", "Node or relationship", "Observation"}, data)
	}
	if len(data) > 0 {
		selectedRow := -1
		if selectedKey != "" {
			for i, row := range d.rows {
				if topologyDisplayRowKey(row) == selectedKey {
					selectedRow = i
					break
				}
			}
		}
		if selectedRow < 0 {
			selectedRow = min(max(selected, 0), len(data)-1)
		}
		d.grid.SetSelectedRow(selectedRow)
	}
	status := fmt.Sprintf("%d registered · %d connected · %d selected · %d observed · %d relationship observations · sample %s · F5 refresh · S subset",
		len(d.registrations), d.connectedCount(), d.selectedCount(), d.observedNodeCount(), len(d.snapshot.Relationships), d.snapshot.CompletedAt.Local().Format("15:04:05"))
	if d.newRegistrations > 0 && !d.monitorAll {
		status += fmt.Sprintf(" · %d additional available: S to include", d.newRegistrations)
	}
	if d.view == topologyDiagnosticsView {
		status = fmt.Sprintf("%d diagnostic findings", len(d.rows))
		if d.diagnosticFilter != "" {
			status += " · " + d.diagnosticFilter + " · D all diagnostics"
		}
	}
	if d.view != topologyDiagnosticsView && d.filterText != "" {
		status = fmt.Sprintf("%d of %d rows · filter %q", len(d.rows), len(allRows), d.filterText)
	}
	if d.collecting {
		status = "Collection in progress…"
	}
	if d.err != nil {
		status = "Collection failed: " + errorLine(d.err.Error())
	}
	d.grid.SetStatus(status)
	if d.hasSnapshot {
		d.rebuildTopologyGraph()
	}
}

func topologyDisplayRowKey(row topologyDisplayRow) string {
	if row.diagnostic != nil || row.detailLines != nil {
		return row.kind + ":" + row.label + ":" + row.status + ":" + strings.Join(row.detailLines, "|")
	}
	if row.node != nil {
		return "node:" + row.node.ID
	}
	if row.relationship != nil {
		r := row.relationship
		if r.ID != "" {
			return "relationship:" + r.ID
		}
		return fmt.Sprintf("relationship:%s:%s:%s", r.Kind, r.FromID, r.ToID)
	}
	if row.connectionError != nil {
		return "error:" + row.connectionError.ConnectionID + ":" + string(row.connectionError.State) + ":" + row.connectionError.Message
	}
	return ""
}

func topologyDisplayRows(snapshot topology.Snapshot, knownLabels ...map[string]string) []topologyDisplayRow {
	labels := make(map[string]string, len(snapshot.Nodes))
	roles := make(map[string]string, len(snapshot.Nodes))
	logicalRoles := make(map[string]map[string]bool, len(snapshot.Nodes))
	linkStates := make(map[string]map[topology.LinkState]int, len(snapshot.Nodes))
	for _, known := range knownLabels {
		for id, label := range known {
			labels[id] = label
		}
	}
	for i := range snapshot.Nodes {
		n := &snapshot.Nodes[i]
		if labels[n.ID] == "" {
			labels[n.ID] = n.Label
		}
		roles[n.ID] = string(n.Role)
		logicalRoles[n.ID] = make(map[string]bool)
		linkStates[n.ID] = make(map[topology.LinkState]int)
		if labels[n.ID] == "" {
			labels[n.ID] = n.ID
		}
	}
	for _, r := range snapshot.Relationships {
		if r.Subscription != nil && r.State != topology.LinkStale {
			subscriber := r.Subscription.ObserverID
			if subscriber == "" {
				subscriber = r.FromID
			}
			if logicalRoles[subscriber] != nil {
				logicalRoles[subscriber]["subscriber"] = true
			}
		}
		if r.Kind == topology.Logical && r.State != topology.LinkStale && r.Sender != nil && logicalRoles[r.FromID] != nil {
			logicalRoles[r.FromID]["publisher"] = true
		}
		for _, id := range []string{r.FromID, r.ToID} {
			if linkStates[id] != nil {
				linkStates[id][r.State]++
			}
		}
	}
	logicalRole := func(id string) string {
		roles := logicalRoles[id]
		switch {
		case roles["publisher"] && roles["subscriber"]:
			return "publisher and subscriber"
		case roles["publisher"]:
			return "publisher"
		case roles["subscriber"]:
			return "subscriber"
		default:
			return "none observed"
		}
	}
	replicationStatus := func(id string) string {
		states := linkStates[id]
		total := 0
		for _, count := range states {
			total += count
		}
		if total == 0 {
			return "no relationship observed"
		}
		parts := make([]string, 0, 3)
		for _, state := range []topology.LinkState{topology.LinkCurrent, topology.LinkUnresolved, topology.LinkStale} {
			if states[state] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", states[state], state))
			}
		}
		return fmt.Sprintf("%d relationship(s): %s", total, strings.Join(parts, ", "))
	}
	rows := make([]topologyDisplayRow, 0, len(snapshot.Nodes)+len(snapshot.Relationships)+len(snapshot.Errors))
	for i := range snapshot.Nodes {
		n := &snapshot.Nodes[i]
		state := "monitoring " + topologyMonitoringState(n)
		if hasHiddenTopologyFamily(n) {
			state += " · monitoring details restricted"
		}
		rows = append(rows, topologyDisplayRow{kind: "Node", label: labels[n.ID], status: state,
			fromRole: string(n.Role), logicalRole: logicalRole(n.ID), replicationStatus: replicationStatus(n.ID), node: n})
	}
	for i := range snapshot.Relationships {
		r := &snapshot.Relationships[i]
		from, to := labels[r.FromID], labels[r.ToID]
		if r.Subscription != nil {
			from = "Publisher unknown"
			toID := r.Subscription.ObserverID
			if toID == "" {
				toID = r.FromID
			}
			to = labels[toID]
		}
		if from == "" {
			from = topologyPeerLabel(r.FromID)
		}
		if to == "" {
			to = topologyPeerLabel(r.ToID)
		}
		confidence := string(r.Confidence)
		if r.Confidence == topology.Confirmed {
			confidence = "observed · peer identity unknown"
		}
		rows = append(rows, topologyDisplayRow{
			kind: string(r.Kind), label: from + " → " + to,
			status: confidence + " · " + string(r.State), relationship: r, fromLabel: from, toLabel: to, fromRole: roles[r.FromID], toRole: roles[r.ToID], candidateLabels: topologyCandidateLabels(r.Candidates, labels),
		})
	}
	for _, slot := range snapshot.Slots {
		detail := fmt.Sprintf("Slot %s · %s · database %s · active %t · PID %d", slot.Name, slot.Type, slot.Database, slot.Active, slot.ActivePID)
		rows = append(rows, topologyDisplayRow{kind: "Slot", label: labels[slot.ObserverID], status: detail, detailLines: []string{detail, "Collected · " + slot.CollectedAt.String()}})
	}
	for _, worker := range snapshot.Workers {
		detail := fmt.Sprintf("Worker %s/%s · %s · PID %d", worker.Database, worker.Subscription, worker.Type, worker.PID)
		rows = append(rows, topologyDisplayRow{kind: "Worker", label: labels[worker.ObserverID], status: detail, detailLines: []string{detail, "Sampled · " + worker.SampledAt.String(), "Collected · " + worker.CollectedAt.String()}})
	}
	for _, failure := range snapshot.Errors {
		label := labels[failure.ConnectionID]
		if label == "" {
			label = failure.ConnectionID
		}
		rows = append(rows, topologyDisplayRow{kind: "Collection error", label: label, status: string(failure.State) + " · " + errorLine(failure.Message), connectionError: &failure})
	}
	return rows
}

func topologyPeerLabel(id string) string {
	if strings.HasPrefix(id, "unknown:") {
		return "unknown peer"
	}
	return id
}

func topologyCandidateLabels(candidates []string, labels map[string]string) []string {
	if len(candidates) == 0 {
		return nil
	}
	out := make([]string, len(candidates))
	for i, candidate := range candidates {
		out[i] = labels[candidate]
		if out[i] == "" {
			out[i] = topologyPeerLabel(candidate)
		}
	}
	return out
}

// An open registration may have no functioning database connection.
func topologyMonitoringState(n *topology.Node) string {
	if !n.Open {
		return "disconnected"
	}
	available, failed := false, false
	for _, result := range n.Results {
		switch result.State {
		case topology.ResultObserved, topology.ResultNoRows, topology.ResultHidden:
			available = true
		case topology.ResultFailed, topology.ResultTimedOut, topology.ResultCanceled, topology.ResultClosed:
			failed = true
		}
	}
	if failed {
		if available {
			return "partial collection"
		}
		return "unavailable (registration open)"
	}
	return "connected"
}

func hasHiddenTopologyFamily(n *topology.Node) bool {
	for _, family := range []topology.Family{topology.FamilySenders, topology.FamilyReceiver, topology.FamilySubscriptions, topology.FamilyWorkers} {
		if n.Results[family].State == topology.ResultHidden {
			return true
		}
	}
	return false
}
