package explain

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/radix29/pgmo"
)

// text.go writes a plan back out as EXPLAIN (FORMAT TEXT) would have — the
// viewer's Text tab — from the JSON document alone. The JSON holds every
// figure the text does, under its own keys and in the same order, but the
// text format leaves some out (a zero "Rows Removed by Filter", a false
// "Disabled") and folds others into one line ("Sort Method: quicksort
// Memory: 25kB", "Buffers: shared hit=3 read=1"). Each case below follows
// PostgreSQL's src/backend/commands/explain.c (REL_15_STABLE …
// REL_18_STABLE); a key it does not know is written as the text format
// writes any property, "Key: value". Checked against FORMAT TEXT of the
// corpus's statements (testdata/*.txt).
//
// What the JSON does not say, the text is rebuilt from as best it can: a
// trigger's relation is named when the plan shows a second one
// (namesTriggerRelation; the server also names it when that one fired no
// trigger), and "Inner Unique" is written only on a
// VERBOSE plan, recognised by its "Output" lists.

// Text returns the plan as EXPLAIN (FORMAT TEXT) would have written it, one
// statement after another, a blank line between them.
func (p *Plan) Text() string {
	parts := make([]string, len(p.Statements))
	for i, st := range p.Statements {
		parts[i] = st.Text()
	}
	return strings.Join(parts, "\n")
}

// Text returns the statement as EXPLAIN (FORMAT TEXT) would have written
// it: the node tree, then what EXPLAIN reports about the statement.
func (s *Statement) Text() string {
	w := &textWriter{}
	props := s.Properties
	// auto_explain's Query Text comes before the plan, everything else after.
	if v, ok := props.Get("Query Text"); ok {
		w.line(0, "Query Text: "+valueText(v))
	}
	// The text of a utility statement's entry (ExplainOneUtility); it has
	// none for a CREATE … AS of a relation that exists.
	switch s.Utility {
	case "Notify":
		w.line(0, "NOTIFY")
	case "Utility Statement":
		w.line(0, "Utility statements have no plan structure")
	}
	if s.Root != nil {
		w.verbose = isVerbose(s.Root)
		w.node(s.Root, 0)
	}
	for _, kv := range props {
		switch kv.Key {
		case "Query Text":
		case "Settings":
			w.settings(kv.Value)
		case "Planning":
			// Written only when it has a line: the JSON has the group,
			// its counts zero, where the text has nothing to say.
			obj, _ := kv.Value.(pgmo.PlanProperties)
			sub := &textWriter{verbose: w.verbose}
			sub.groupProps(obj, 1)
			if sub.b.Len() > 0 {
				w.line(0, "Planning:")
				w.b.WriteString(sub.b.String())
			}
		case "Triggers":
			w.triggers(s, kv.Value)
		case "JIT":
			w.jit(kv.Value, 0)
		case "Serialization":
			w.serialization(kv.Value)
		default:
			w.property(kv, 0)
		}
	}
	return w.b.String()
}

// textWriter accumulates the text, a line at a time.
type textWriter struct {
	b       strings.Builder
	verbose bool
}

// line writes one line at indent (two spaces a level).
func (w *textWriter) line(indent int, s string) {
	w.b.WriteString(strings.Repeat("  ", indent))
	w.b.WriteString(s)
	w.b.WriteByte('\n')
}

// isVerbose reports whether the plan was explained with VERBOSE: a node
// lists its Output.
func isVerbose(n *Node) bool {
	if _, ok := n.Properties.Get("Output"); ok {
		return true
	}
	for _, c := range n.Children {
		if isVerbose(c) {
			return true
		}
	}
	return false
}

// node writes n and its subtree, n's line at indent (ExplainNode's
// es->indent on entry).
func (w *textWriter) node(n *Node, indent int) {
	if n.SubplanName != "" {
		w.line(indent, n.SubplanName)
		indent++
	}
	var head strings.Builder
	head.WriteString(strings.Repeat("  ", indent))
	if indent > 0 {
		head.WriteString("->  ")
		indent += 2
	}
	head.WriteString(n.Label())
	props := n.Properties
	if _, ok := props.Get("Startup Cost"); ok {
		head.WriteString("  (cost=" + numText(props, "Startup Cost") + ".." + numText(props, "Total Cost") +
			" rows=" + numText(props, "Plan Rows") + " width=" + numText(props, "Plan Width") + ")")
	}
	if n.Analyzed {
		if n.ActualLoops == 0 {
			head.WriteString(" (never executed)")
		} else {
			head.WriteString(" (" + actualText(props) + ")")
		}
	}
	w.b.WriteString(head.String())
	w.b.WriteByte('\n')
	indent++
	w.nodeProps(n, props, indent)
	for _, c := range n.Children {
		w.node(c, indent)
	}
}

// actualText is "actual time=a..b rows=r loops=l" ("time" left out without
// TIMING), from a node's or a worker's keys.
func actualText(props pgmo.PlanProperties) string {
	s := "actual "
	if _, ok := props.Get("Actual Startup Time"); ok {
		s += "time=" + numText(props, "Actual Startup Time") + ".." + numText(props, "Actual Total Time") + " "
	}
	return s + "rows=" + numText(props, "Actual Rows") + " loops=" + numText(props, "Actual Loops")
}

// headerKeys are the keys the node's first line holds (Label, the costs and
// the actual figures), or that the text format does not write at all.
var headerKeys = map[string]bool{
	"Node Type": true, "Strategy": true, "Partial Mode": true, "Operation": true,
	"Parent Relationship": true, "Subplan Name": true, "Custom Plan Provider": true,
	"Parallel Aware": true, "Async Capable": true, "Relation Name": true, "Schema": true,
	"Alias": true, "Index Name": true, "Scan Direction": true, "Function Name": true,
	"Table Function Name": true, "CTE Name": true, "Tuplestore Name": true, "Join Type": true,
	"Command": true, "Startup Cost": true, "Total Cost": true, "Plan Rows": true,
	"Plan Width": true, "Actual Startup Time": true, "Actual Total Time": true,
	"Actual Rows": true, "Actual Loops": true, "Worker Number": true,
}

// Key groups the text format writes on one line.
var (
	bufferKeys = []string{
		"Shared Hit Blocks", "Shared Read Blocks", "Shared Dirtied Blocks", "Shared Written Blocks",
		"Local Hit Blocks", "Local Read Blocks", "Local Dirtied Blocks", "Local Written Blocks",
		"Temp Read Blocks", "Temp Written Blocks",
	}
	ioTimingKeys = []string{
		"I/O Read Time", "I/O Write Time", // 15, 16: shared
		"Shared I/O Read Time", "Shared I/O Write Time",
		"Local I/O Read Time", "Local I/O Write Time",
		"Temp I/O Read Time", "Temp I/O Write Time",
	}
	walKeys        = []string{"WAL Records", "WAL FPI", "WAL Bytes", "WAL Buffers Full"}
	sortKeys       = []string{"Sort Method", "Sort Space Used", "Sort Space Type"}
	hashKeys       = []string{"Hash Buckets", "Original Hash Buckets", "Hash Batches", "Original Hash Batches", "Peak Memory Usage"}
	hashAggKeys    = []string{"Planned Partitions", "HashAgg Batches", "Peak Memory Usage", "Disk Usage"}
	memoizeKeys    = []string{"Cache Hits", "Cache Misses", "Cache Evictions", "Cache Overflows", "Peak Memory Usage"}
	heapBlockKeys  = []string{"Exact Heap Blocks", "Lossy Heap Blocks"}
	storageKeys    = []string{"Storage", "Maximum Storage"}
	samplingKeys   = []string{"Sampling Method", "Sampling Parameters", "Repeatable Seed"}
	mergeTupleKeys = []string{"Tuples Inserted", "Tuples Updated", "Tuples Deleted", "Tuples Skipped"}
)

// zeroSuppressed are the counts the text format leaves out when zero
// (show_instrumentation_count, ExplainMissingMembers).
var zeroSuppressed = map[string]bool{
	"Rows Removed by Filter": true, "Rows Removed by Join Filter": true,
	"Rows Removed by Index Recheck": true, "Rows Removed by Conflict Filter": true,
	"Subplans Removed": true,
}

// nodeProps writes a node's (or a worker's) properties at indent, in
// document order, a group on the line its first key would have taken.
func (w *textWriter) nodeProps(n *Node, props pgmo.PlanProperties, indent int) {
	done := map[string]bool{}
	group := func(keys []string, write func()) {
		for _, k := range keys {
			done[k] = true
		}
		write()
	}
	has := func(key string) bool { _, ok := props.Get(key); return ok }
	merge := has("Tuples Skipped")
	for _, kv := range props {
		if done[kv.Key] || headerKeys[kv.Key] {
			continue
		}
		switch {
		case in(kv.Key, bufferKeys):
			group(bufferKeys, func() { w.buffers(props, indent) })
		case in(kv.Key, ioTimingKeys):
			group(ioTimingKeys, func() { w.ioTimings(props, indent) })
		case in(kv.Key, walKeys):
			group(walKeys, func() { w.wal(props, indent) })
		case in(kv.Key, sortKeys):
			group(sortKeys, func() {
				w.line(indent, "Sort Method: "+strText(props, "Sort Method")+"  "+
					strText(props, "Sort Space Type")+": "+numText(props, "Sort Space Used")+"kB")
			})
		case in(kv.Key, heapBlockKeys):
			group(heapBlockKeys, func() {
				s := counts(props, [][2]string{{"Exact Heap Blocks", "exact"}, {"Lossy Heap Blocks", "lossy"}})
				if s != "" {
					w.line(indent, "Heap Blocks:"+s)
				}
			})
		case in(kv.Key, storageKeys):
			group(storageKeys, func() {
				w.line(indent, "Storage: "+strText(props, "Storage")+"  Maximum Storage: "+numText(props, "Maximum Storage")+"kB")
			})
		case kv.Key == "Hash Buckets" || kv.Key == "Original Hash Buckets" || kv.Key == "Hash Batches" || kv.Key == "Original Hash Batches":
			group(hashKeys, func() { w.hash(props, indent) })
		case kv.Key == "Planned Partitions" || kv.Key == "HashAgg Batches":
			group(hashAggKeys, func() { w.hashAgg(props, indent) })
		case kv.Key == "Cache Hits":
			group(memoizeKeys, func() {
				w.line(indent, "Hits: "+numText(props, "Cache Hits")+"  Misses: "+numText(props, "Cache Misses")+
					"  Evictions: "+numText(props, "Cache Evictions")+"  Overflows: "+numText(props, "Cache Overflows")+
					"  Memory Usage: "+numText(props, "Peak Memory Usage")+"kB")
			})
		case merge && in(kv.Key, mergeTupleKeys):
			group(mergeTupleKeys, func() {
				s := counts(props, [][2]string{{"Tuples Inserted", "inserted"}, {"Tuples Updated", "updated"},
					{"Tuples Deleted", "deleted"}, {"Tuples Skipped", "skipped"}})
				if s != "" {
					w.line(indent, "Tuples:"+s)
				}
			})
		case in(kv.Key, samplingKeys):
			group(samplingKeys, func() { w.sampling(props, indent) })
		case kv.Key == "Full-sort Groups" || kv.Key == "Pre-sorted Groups":
			w.sortGroups(strings.TrimSuffix(kv.Key, " Groups"), kv.Value, indent)
		case kv.Key == "Grouping Sets":
			w.groupingSets(kv.Value, indent)
		case kv.Key == "Target Tables":
			w.targetTables(n, kv.Value, indent)
		case kv.Key == "Workers":
			w.workers(n, kv.Value, indent)
		case kv.Key == "JIT":
			w.jit(kv.Value, indent)
		case kv.Key == "Disabled" || kv.Key == "Single Copy":
			if kv.Value == true {
				w.property(kv, indent)
			}
		case kv.Key == "Inner Unique":
			if kv.Value == true && w.verbose {
				w.property(kv, indent)
			}
		case zeroSuppressed[kv.Key]:
			if numberOf(kv.Value) > 0 {
				w.property(kv, indent)
			}
		default:
			w.property(kv, indent)
		}
	}
}

// in reports whether key is one of keys.
func in(key string, keys []string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// counts is " name=value" for each key's positive value, in order.
func counts(props pgmo.PlanProperties, keys [][2]string) string {
	var s string
	for _, k := range keys {
		if v, ok := props.Get(k[0]); ok && numberOf(v) > 0 {
			s += " " + k[1] + "=" + valueText(v)
		}
	}
	return s
}

// sampling writes a Sample Scan's "Sampling: system ('10'::real) REPEATABLE
// ('0'::double precision)" (show_tablesample).
func (w *textWriter) sampling(props pgmo.PlanProperties, indent int) {
	s := "Sampling: " + strText(props, "Sampling Method") + " (" + numText(props, "Sampling Parameters") + ")"
	if seed, ok := props.Get("Repeatable Seed"); ok {
		s += " REPEATABLE (" + valueText(seed) + ")"
	}
	w.line(indent, s)
}

// buffers writes "Buffers: shared hit=… read=…, local …, temp …", the
// positive counts only (show_buffer_usage).
func (w *textWriter) buffers(props pgmo.PlanProperties, indent int) {
	var parts []string
	for _, g := range []struct {
		name string
		keys [][2]string
	}{
		{"shared", [][2]string{{"Shared Hit Blocks", "hit"}, {"Shared Read Blocks", "read"}, {"Shared Dirtied Blocks", "dirtied"}, {"Shared Written Blocks", "written"}}},
		{"local", [][2]string{{"Local Hit Blocks", "hit"}, {"Local Read Blocks", "read"}, {"Local Dirtied Blocks", "dirtied"}, {"Local Written Blocks", "written"}}},
		{"temp", [][2]string{{"Temp Read Blocks", "read"}, {"Temp Written Blocks", "written"}}},
	} {
		if s := counts(props, g.keys); s != "" {
			parts = append(parts, " "+g.name+s)
		}
	}
	if len(parts) > 0 {
		w.line(indent, "Buffers:"+strings.Join(parts, ","))
	}
}

// ioTimings writes "I/O Timings: shared read=… write=…, local …, temp …",
// the non-zero times only.
func (w *textWriter) ioTimings(props pgmo.PlanProperties, indent int) {
	var parts []string
	for _, g := range []struct {
		name string
		keys [][2]string
	}{
		{"shared", [][2]string{{"I/O Read Time", "read"}, {"I/O Write Time", "write"}, {"Shared I/O Read Time", "read"}, {"Shared I/O Write Time", "write"}}},
		{"local", [][2]string{{"Local I/O Read Time", "read"}, {"Local I/O Write Time", "write"}}},
		{"temp", [][2]string{{"Temp I/O Read Time", "read"}, {"Temp I/O Write Time", "write"}}},
	} {
		if s := counts(props, g.keys); s != "" {
			parts = append(parts, " "+g.name+s)
		}
	}
	if len(parts) > 0 {
		w.line(indent, "I/O Timings:"+strings.Join(parts, ","))
	}
}

// wal writes "WAL: records=… fpi=… bytes=… buffers full=…", the positive
// counts only.
func (w *textWriter) wal(props pgmo.PlanProperties, indent int) {
	s := counts(props, [][2]string{{"WAL Records", "records"}, {"WAL FPI", "fpi"}, {"WAL Bytes", "bytes"}, {"WAL Buffers Full", "buffers full"}})
	if s != "" {
		w.line(indent, "WAL:"+s)
	}
}

// hash writes a Hash node's "Buckets: …  Batches: …  Memory Usage: …kB",
// with the original counts when either changed (show_hash_info).
func (w *textWriter) hash(props pgmo.PlanProperties, indent int) {
	b, ob := numText(props, "Hash Buckets"), numText(props, "Original Hash Buckets")
	t, ot := numText(props, "Hash Batches"), numText(props, "Original Hash Batches")
	mem := numText(props, "Peak Memory Usage")
	if b != ob || t != ot {
		w.line(indent, "Buckets: "+b+" (originally "+ob+")  Batches: "+t+" (originally "+ot+")  Memory Usage: "+mem+"kB")
		return
	}
	w.line(indent, "Buckets: "+b+"  Batches: "+t+"  Memory Usage: "+mem+"kB")
}

// hashAgg writes a hashed aggregate's "Planned Partitions: …  Batches: …
// Memory Usage: …kB  Disk Usage: …kB", each part only when the text format
// has it (show_hashagg_info).
func (w *textWriter) hashAgg(props pgmo.PlanProperties, indent int) {
	var parts []string
	if v, ok := props.Get("Planned Partitions"); ok && numberOf(v) > 0 {
		parts = append(parts, "Planned Partitions: "+valueText(v))
	}
	if _, ok := props.Get("HashAgg Batches"); ok {
		s := "Batches: " + numText(props, "HashAgg Batches") + "  Memory Usage: " + numText(props, "Peak Memory Usage") + "kB"
		if v, _ := props.Get("HashAgg Batches"); numberOf(v) > 1 {
			s += "  Disk Usage: " + numText(props, "Disk Usage") + "kB"
		}
		parts = append(parts, s)
	}
	if len(parts) > 0 {
		w.line(indent, strings.Join(parts, "  "))
	}
}

// sortGroups writes an Incremental Sort's "Full-sort Groups: n  Sort
// Method: …  Average Memory: …kB  Peak Memory: …kB"
// (show_incremental_sort_group_info).
func (w *textWriter) sortGroups(label string, v any, indent int) {
	g, _ := v.(pgmo.PlanProperties)
	s := label + " Groups: " + numText(g, "Group Count") + "  Sort Method"
	methods, _ := g.Get("Sort Methods Used")
	list, _ := methods.([]any)
	if len(list) > 1 {
		s += "s"
	}
	s += ": " + valueText(methods)
	for _, space := range []string{"Memory", "Disk"} {
		if sp, ok := g.Get("Sort Space " + space); ok {
			p, _ := sp.(pgmo.PlanProperties)
			s += "  Average " + space + ": " + numText(p, "Average Sort Space Used") + "kB  Peak " + space + ": " +
				numText(p, "Peak Sort Space Used") + "kB"
		}
	}
	w.line(indent, s)
}

// groupingSets writes an aggregate's grouping sets: each set's Sort Key,
// then its keys one line each, "()" for the empty set (show_grouping_sets).
func (w *textWriter) groupingSets(v any, indent int) {
	sets, _ := v.([]any)
	for _, set := range sets {
		props, _ := set.(pgmo.PlanProperties)
		in := indent
		if sk, ok := props.Get("Sort Key"); ok {
			w.line(in, "Sort Key: "+valueText(sk))
			in++
		}
		for _, kv := range props {
			name, ok := strings.CutSuffix(kv.Key, " Keys")
			if !ok {
				continue
			}
			keys, _ := kv.Value.([]any)
			for _, k := range keys {
				text := valueText(k)
				if list, _ := k.([]any); len(list) == 0 {
					text = "()"
				}
				w.line(in, name+" Key: "+text)
			}
		}
	}
}

// targetTables writes a ModifyTable's targets when it has several (an
// inherited or partitioned table's): "Update on schema.part alias", as the
// node's own line names the table (show_modifytable_info).
func (w *textWriter) targetTables(n *Node, v any, indent int) {
	op := strText(n.Properties, "Operation")
	list, _ := v.([]any)
	for _, t := range list {
		props, _ := t.(pgmo.PlanProperties)
		tn := &Node{PlanNode: &pgmo.PlanNode{NodeType: "ModifyTable", Properties: props}}
		tn.RelationName, tn.Schema, tn.Alias = strText(props, "Relation Name"), strText(props, "Schema"), strText(props, "Alias")
		w.line(indent, op+strings.TrimPrefix(tn.Label(), "ModifyTable"))
	}
}

// workers writes a node's per-worker figures: each worker's first line
// after "Worker N:  ", the rest a level deeper (ExplainOpenWorker); a worker
// with nothing to show is left out.
func (w *textWriter) workers(n *Node, v any, indent int) {
	list, _ := v.([]any)
	for _, wk := range list {
		props, _ := wk.(pgmo.PlanProperties)
		sub := &textWriter{verbose: w.verbose}
		if _, ok := props.Get("Actual Loops"); ok {
			sub.line(indent+1, actualText(props))
		}
		sub.nodeProps(n, props, indent+1)
		text := sub.b.String()
		if text == "" {
			continue
		}
		// The first line takes the "Worker N:  " prefix in place of its
		// indentation.
		text = strings.TrimPrefix(text, strings.Repeat("  ", indent+1))
		w.b.WriteString(strings.Repeat("  ", indent) + "Worker " + numText(props, "Worker Number") + ":  " + text)
	}
}

// jit writes the JIT summary (ExplainPrintJIT): "JIT:", then its function
// count, options and timings a level deeper.
func (w *textWriter) jit(v any, indent int) {
	props, _ := v.(pgmo.PlanProperties)
	w.line(indent, "JIT:")
	in := indent + 1
	w.line(in, "Functions: "+numText(props, "Functions"))
	if o, ok := props.Get("Options"); ok {
		opts, _ := o.(pgmo.PlanProperties)
		parts := make([]string, len(opts))
		for i, kv := range opts {
			parts[i] = kv.Key + " " + valueText(kv.Value)
		}
		w.line(in, "Options: "+strings.Join(parts, ", "))
	}
	if t, ok := props.Get("Timing"); ok {
		timing, _ := t.(pgmo.PlanProperties)
		parts := make([]string, 0, len(timing))
		for _, kv := range timing {
			if gen, ok := kv.Value.(pgmo.PlanProperties); ok { // 17's Generation, with its Deform
				parts = append(parts, kv.Key+" "+numText(gen, "Total")+" ms (Deform "+numText(gen, "Deform")+" ms)")
				continue
			}
			parts = append(parts, kv.Key+" "+valueText(kv.Value)+" ms")
		}
		w.line(in, "Timing: "+strings.Join(parts, ", "))
	}
}

// serialization writes 17's SERIALIZE summary.
func (w *textWriter) serialization(v any) {
	props, _ := v.(pgmo.PlanProperties)
	s := "Serialization: "
	if _, ok := props.Get("Time"); ok {
		s += "time=" + numText(props, "Time") + " ms  "
	}
	w.line(0, s+"output="+numText(props, "Output Volume")+"kB  format="+strText(props, "Format"))
	w.buffers(props, 1)
}

// settings writes "Settings: name = 'value', …" (ExplainPrintSettings).
func (w *textWriter) settings(v any) {
	props, _ := v.(pgmo.PlanProperties)
	if len(props) == 0 {
		return
	}
	parts := make([]string, len(props))
	for i, kv := range props {
		if kv.Value == nil {
			parts[i] = kv.Key + " = NULL"
		} else {
			parts[i] = kv.Key + " = '" + valueText(kv.Value) + "'"
		}
	}
	w.line(0, "Settings: "+strings.Join(parts, ", "))
}

// namesTriggerRelation reports whether the text names the triggers' relations.
// The server does once it has opened a second relation: another one modified, a
// partition a row was routed to, or a relation opened for its triggers alone (a
// foreign key's other table). Of the last two the plan shows only those a
// trigger fired on.
func namesTriggerRelation(s *Statement) bool {
	var modified []string
	for _, n := range s.Nodes() {
		if n.NodeType != "ModifyTable" {
			continue
		}
		targets, _ := n.Properties.Get("Target Tables")
		list, _ := targets.([]any)
		for _, t := range list {
			props, _ := t.(pgmo.PlanProperties)
			modified = append(modified, strText(props, "Relation Name"))
		}
		if len(list) == 0 {
			modified = append(modified, strText(n.Properties, "Relation Name"))
		}
	}
	return len(modified) > 1 || slices.ContainsFunc(s.Triggers, func(t pgmo.PlanTrigger) bool {
		return t.Relation != s.Triggers[0].Relation || len(modified) == 1 && t.Relation != modified[0]
	})
}

// triggers writes a line per trigger (report_triggers): its name unless it
// is a constraint's and the plan is not VERBOSE, its relation where
// namesTriggerRelation says so, then time and calls.
func (w *textWriter) triggers(s *Statement, v any) {
	named := namesTriggerRelation(s)
	list, _ := v.([]any)
	for _, t := range list {
		props, _ := t.(pgmo.PlanProperties)
		con := strText(props, "Constraint Name")
		line := "Trigger"
		if w.verbose || con == "" {
			line += " " + strText(props, "Trigger Name")
		}
		if con != "" {
			line += " for constraint " + con
		}
		if named {
			line += " on " + strText(props, "Relation")
		}
		if _, ok := props.Get("Time"); ok {
			line += ": time=" + numText(props, "Time") + " calls=" + numText(props, "Calls")
		} else {
			line += ": calls=" + numText(props, "Calls")
		}
		w.line(0, line)
	}
}

// groupProps writes an object's keys at indent, its buffer counts and
// planning memory folded as the text format folds them.
func (w *textWriter) groupProps(props pgmo.PlanProperties, indent int) {
	done := false
	for _, kv := range props {
		switch {
		case in(kv.Key, bufferKeys):
			if !done {
				w.buffers(props, indent)
				done = true
			}
		case in(kv.Key, ioTimingKeys):
		case kv.Key == "Memory Used":
			w.line(indent, "Memory: used="+valueText(kv.Value)+"kB  allocated="+numText(props, "Memory Allocated")+"kB")
		case kv.Key == "Memory Allocated":
		default:
			w.property(kv, indent)
		}
	}
	w.ioTimings(props, indent)
}

// textUnits are the units the text format writes after a key's value.
var textUnits = map[string]string{"Planning Time": " ms", "Execution Time": " ms"}

// property writes "Key: value", as ExplainProperty does for a key with no
// text form of its own: a list's items joined by ", ", an object's keys a
// level deeper.
func (w *textWriter) property(kv pgmo.PlanProperty, indent int) {
	if obj, ok := kv.Value.(pgmo.PlanProperties); ok {
		w.line(indent, kv.Key+":")
		w.groupProps(obj, indent+1)
		return
	}
	w.line(indent, kv.Key+": "+valueText(kv.Value)+textUnits[kv.Key])
}

// PropertyText is a property's value as the text format writes it: a list's
// items joined by ", ", an object's keys as "key=value".
func PropertyText(v any) string { return valueText(v) }

// valueText is a value as the text format writes it.
func valueText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = valueText(e)
		}
		return strings.Join(parts, ", ")
	case pgmo.PlanProperties:
		parts := make([]string, len(t))
		for i, kv := range t {
			parts[i] = kv.Key + "=" + valueText(kv.Value)
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// numText is key's value as written, "" when absent.
func numText(props pgmo.PlanProperties, key string) string {
	v, _ := props.Get(key)
	return valueText(v)
}

// strText is key's string value.
func strText(props pgmo.PlanProperties, key string) string {
	v, _ := props.Get(key)
	s, _ := v.(string)
	return s
}

// numberOf is v as a number, 0 when it is not one.
func numberOf(v any) float64 {
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	f, _ := n.Float64()
	return f
}
