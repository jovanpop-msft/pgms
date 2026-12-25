package explain

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/textutil"
	"github.com/radix29/pgmo"
)

// warnings.go derives Node.Warnings: what a reader of the plan should look
// at first. Two are the statement's — the node that took the most time and
// the worst row estimate — and two the node's own: a sequential scan that
// read a large relation, and a sort or hash that spilled to disk.

// LargeScanRows is the number of rows from which a sequential scan is
// flagged: what it read, its filter's removals included, on an analyzed
// plan; what the planner expects it to return on an estimated one, which
// does not say how many its filter removes.
const LargeScanRows = 100_000

// BadEstimateFactor is how many times off a row estimate must be (either
// way, Node.EstimateFactor) for the worst one to be flagged.
const BadEstimateFactor = 10

// deriveWarnings fills each node's Warnings, once its figures are derived.
func (s *Statement) deriveWarnings() {
	nodes := s.Nodes()
	if most, share := mostTime(nodes); most != nil {
		most.Warnings = append(most.Warnings,
			fmt.Sprintf("Most time: %s (%.0f%% of the plan's)", FormatDuration(most.ExclusiveTime), share*100))
	}
	if worst := s.Rank(RankByEstimate)[0]; worst.EstimateFactor() >= BadEstimateFactor {
		r, _ := worst.EstimateRatio()
		way := "under"
		if r < 1 {
			way = "over"
		}
		worst.Warnings = append(worst.Warnings, fmt.Sprintf("Worst row estimate: %s× %sestimated (%s rows planned, %s per loop)",
			FormatCount(int64(math.Round(worst.EstimateFactor()))), way,
			FormatCount(int64(math.Round(worst.PlanRows))), FormatCount(int64(math.Round(worst.ActualRows)))))
	}
	for _, n := range nodes {
		if w := n.largeScan(); w != "" {
			n.Warnings = append(n.Warnings, w)
		}
		n.Warnings = append(n.Warnings, n.spills()...)
	}
}

// mostTime returns the node with the most own time on a timed plan of more
// than one node, and its share of the time every node took; nil when there
// is none.
func mostTime(nodes []*Node) (*Node, float64) {
	if len(nodes) < 2 || !nodes[0].Timed() {
		return nil, 0
	}
	var most *Node
	var total time.Duration
	for _, n := range nodes {
		total += n.ExclusiveTime
		if most == nil || n.ExclusiveTime > most.ExclusiveTime {
			most = n
		}
	}
	if total <= 0 || most.ExclusiveTime <= 0 {
		return nil, 0
	}
	return most, float64(most.ExclusiveTime) / float64(total)
}

// TimeShare returns the node's own time as a fraction of the time every
// node of the statement took, and false on a plan not timed.
func (s *Statement) TimeShare(n *Node) (float64, bool) {
	if s.Root == nil || !s.Root.Timed() {
		return 0, false
	}
	var total time.Duration
	for _, m := range s.Nodes() {
		total += m.ExclusiveTime
	}
	if total <= 0 {
		return 0, true
	}
	return float64(n.ExclusiveTime) / float64(total), true
}

// largeScan is the warning for a sequential scan of LargeScanRows or more,
// "" for any other node.
func (n *Node) largeScan() string {
	if n.NodeType != "Seq Scan" {
		return ""
	}
	if n.Analyzed {
		removed, _ := n.Properties.Get("Rows Removed by Filter")
		read := int64(math.Round((n.ActualRows + numberOf(removed)) * float64(n.ActualLoops)))
		if read >= LargeScanRows {
			return "Sequential scan of a large relation: " + FormatCount(read) + " rows read"
		}
		return ""
	}
	if rows := int64(math.Round(n.PlanRows)); rows >= LargeScanRows {
		return "Sequential scan of a large relation: " + FormatCount(rows) + " rows expected"
	}
	return ""
}

// spills are the warnings for a sort, a hash or a hashed aggregate that
// spilled to disk, in the node or in any of its workers.
func (n *Node) spills() []string {
	var out []string
	check := func(props pgmo.PlanProperties) {
		if t, _ := props.Get("Sort Space Type"); t == "Disk" {
			used, _ := props.Get("Sort Space Used")
			out = append(out, "Sort spilled to disk: "+valueText(used)+" kB")
		}
		for _, g := range []string{"Full-sort Groups", "Pre-sorted Groups"} {
			v, _ := props.Get(g)
			gp, _ := v.(pgmo.PlanProperties)
			if d, ok := gp.Get("Sort Space Disk"); ok {
				dp, _ := d.(pgmo.PlanProperties)
				peak, _ := dp.Get("Peak Sort Space Used")
				out = append(out, "Sort spilled to disk: "+valueText(peak)+" kB at peak")
			}
		}
		if v, ok := props.Get("Hash Batches"); ok && numberOf(v) > 1 {
			out = append(out, "Hash spilled to disk: "+valueText(v)+" batches")
		}
		if v, ok := props.Get("HashAgg Batches"); ok && numberOf(v) > 1 {
			disk, _ := props.Get("Disk Usage")
			out = append(out, "Hash aggregate spilled to disk: "+valueText(v)+" batches, "+valueText(disk)+" kB")
		}
	}
	check(n.Properties)
	if v, ok := n.Properties.Get("Workers"); ok {
		list, _ := v.([]any)
		for _, w := range list {
			wp, _ := w.(pgmo.PlanProperties)
			check(wp)
		}
	}
	// One spill reported once: a sort's workers spill as its leader does.
	seen := map[string]bool{}
	uniq := out[:0]
	for _, s := range out {
		key, _, _ := strings.Cut(s, ":")
		if !seen[key] {
			seen[key] = true
			uniq = append(uniq, s)
		}
	}
	return uniq
}

// FormatCount writes a count with thousands separators: 1,234,567.
func FormatCount(n int64) string { return textutil.Thousands(n) }

// FormatDuration writes a node's time in milliseconds, three decimals as
// EXPLAIN writes them: "12.345 ms".
func FormatDuration(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 3, 64) + " ms"
}
