package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/radix29/pgms/internal/explain"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/sqltext"
	"github.com/radix29/pgms/internal/tui/planview"
	"github.com/radix29/tuikit/controls"
)

// query_panel_plan.go is a query window's execution plans (gossms's
// query_panel_plan.go and the plan half of its query_panel_exec.go): Query
// > Estimated Execution Plan, which plans the script without running it,
// and Actual Execution Plan, the toggle under which Execute runs each
// statement EXPLAIN takes under EXPLAIN ANALYZE and rolls it back
// (internal/query's plan.go). Either fills the results area's Execution
// Plan tab, a planview.PlanView.

// showEstimatedExecutionPlan runs Query > Estimated Execution Plan and the
// toolbar's Est.Plan.
func (a *App) showEstimatedExecutionPlan() {
	a.withQueryPanel(func(qp *QueryPanel) { qp.ShowEstimatedPlan() })
}

// toggleActualExecutionPlan flips Query > Actual Execution Plan (the
// toolbar's Act.Plan) for every query window: the next Execute anywhere
// captures the plans, as gossms's toggle does.
func (a *App) toggleActualExecutionPlan() {
	a.actualPlanEnabled = !a.actualPlanEnabled
	a.setStatus("Include Actual Execution Plan: " + toggleStateWord(a.actualPlanEnabled))
}

// ShowEstimatedPlan plans the editor's selection, or the whole script if
// nothing is selected — Execute's rule — and, like it, closes the
// completion popup first.
func (p *QueryPanel) ShowEstimatedPlan() {
	p.editor.CloseCompletion()
	if sel := p.editor.SelectionText(); sel != "" {
		p.runEstimatedPlan(sel, p.selectionOrigin(sel))
		return
	}
	p.runEstimatedPlan(p.editor.Text(), query.Origin{})
}

// runEstimatedPlan is runQuery's planning counterpart, through the same
// guards and launch, so Stop and Cancel Executing Query cancel it and a
// panel closed mid-plan still has its status line cleared.
func (p *QueryPanel) runEstimatedPlan(text string, origin query.Origin) {
	if p.runRefused(text, func() { p.runEstimatedPlan(text, origin) }) {
		return
	}
	p.clearResults()
	p.runMode = ResultsModeGrid
	// No rows are read: the status line's row counter stays off.
	p.launch("the estimated execution plan", "Fetching estimated execution plan...", nil,
		func(ctx context.Context, sess *query.Session) *query.Result {
			return sess.ExplainEstimated(ctx, text, query.WithOrigin(origin))
		},
		p.setEstimatedPlan)
}

// setEstimatedPlan installs a finished plan fetch. On success the plan
// replaces Results and Messages: nothing ran, so p.result stays nil and the
// tabs are Execution Plan and Messages, the notes on what was planned and
// skipped (tabCount, resultTabs). A plan that came back is shown even if
// cancelled is set: the fetch can race the cancel and still succeed.
//
// On a failure — an error, no plan at all, a plan the viewer cannot read,
// a real cancel — res becomes p.result instead, which shows its Messages
// alone, as a failed Execute does.
func (p *QueryPanel) setEstimatedPlan(res *query.Result, cancelled bool) {
	p.clearResultData()
	p.planView = nil
	p.showResultsPane()

	failed := res.HasErrors()
	if !failed && len(res.PlanJSON) == 0 {
		res.Messages = append(res.Messages, query.Message{Text: "No statement in the script could be planned.", IsError: true})
		failed = true
	}
	var plan *explain.Plan
	var parseErr error
	if !failed {
		if plan, parseErr = explain.Parse(res.PlanJSON); parseErr != nil {
			res.Messages = append(res.Messages, query.Message{Text: "Could not read the plan: " + parseErr.Error(), IsError: true})
			failed = true
		}
	}
	selected := 0
	if failed {
		if cancelled {
			res.Messages = append(res.Messages, query.Message{Text: query.CancelledMessage, IsError: true})
		}
		p.result = res
		selected = p.messagesTabIndex()
	} else {
		p.planMessages = res.Messages
		p.planView = p.newPlanView()
		p.planView.SetPlan(plan)
	}
	p.bindResultTabs(selected)

	switch {
	case !failed:
		p.app.setStatus(fmt.Sprintf("Estimated execution plan displayed — %d statement(s) planned", len(plan.Statements)))
	case cancelled:
		p.app.setStatus("Query cancelled")
	case parseErr != nil:
		p.app.setStatus("Could not read the execution plan — see Messages")
	default:
		p.app.setStatus("Could not display the estimated execution plan — see Messages")
	}
}

// setResultPlan installs or clears the Execution Plan tab that rides beside
// an Execute's Results when Include Actual Execution Plan was on: one plan
// per statement explained, the plan viewer's statement selector steps
// through them. A plan the viewer cannot read is reported in Messages.
func (p *QueryPanel) setResultPlan(res *query.Result) {
	p.planView = nil
	p.planMessages = nil
	if len(res.PlanJSON) == 0 {
		return
	}
	plan, err := explain.Parse(res.PlanJSON)
	if err != nil {
		res.Messages = append(res.Messages, query.Message{Text: "Could not read the actual plan: " + err.Error(), IsError: true})
		return
	}
	p.planView = p.newPlanView()
	p.planView.SetPlan(plan)
}

// newPlanView is a PlanView wired to the app's status bar and clipboard,
// whose Open Source Plan in New Panel opens the plan in a window of its own
// (PlanPanel) and whose right-click is the plan menu (the selected node's
// copy items, Save, Compare).
func (p *QueryPanel) newPlanView() *planview.PlanView {
	v := planview.New()
	v.OnStatus = p.app.setStatus
	v.OnCopyRequest = p.app.copyWithStatus
	v.OnExpand = func() {
		if plan := v.Plan(); plan != nil {
			stmt, id := v.SelectedOperator()
			pp := p.app.openParsedPlanPanel("Execution Plan — "+p.Title(), plan)
			pp.planView.SelectNode(stmt, id)
		}
	}
	v.OnContextMenu = func(x, y int, items []controls.MenuItem) { p.app.showPlanContextMenu(x, y, p, items...) }
	v.OnTextContextMenu = p.app.showClipboardMenu
	return v
}

// confirmActualPlan runs then, asking first when actual (Include Actual
// Execution Plan) is on and text holds a statement that writes: under
// EXPLAIN ANALYZE it runs, and what it changes is rolled back — not what
// the user who pressed Execute on an UPDATE may expect.
func (p *QueryPanel) confirmActualPlan(text string, actual bool, then func()) {
	verbs := writingStatements(text)
	if !actual || len(verbs) == 0 {
		then()
		return
	}
	p.app.confirmDialog().ShowConfirm("Include Actual Execution Plan",
		fmt.Sprintf("Include Actual Execution Plan is on: %s will run under EXPLAIN ANALYZE, "+
			"and what it changes will be rolled back, not kept. Its plan is shown instead of its rows.\n\n"+
			"Statements EXPLAIN cannot take (CREATE, SET, …) run as usual.\n\nRun the script?",
			strings.Join(verbs, ", ")),
		func(yes bool) {
			if yes && p.stillRunnable() {
				then()
			}
		})
}

// writingStatements is the first keywords, once each in script order, of
// the statements in text that EXPLAIN takes and that write (query.Writes).
func writingStatements(text string) []string {
	var verbs []string
	seen := map[string]bool{}
	for _, st := range sqltext.SplitStatements(text) {
		if !query.Explainable(st.Text) || !query.Writes(st.Text) {
			continue
		}
		kw := sqltext.FirstKeyword(st.Text)
		if kw == "(" {
			kw = "SELECT"
		}
		if !seen[kw] {
			seen[kw] = true
			verbs = append(verbs, kw)
		}
	}
	return verbs
}
