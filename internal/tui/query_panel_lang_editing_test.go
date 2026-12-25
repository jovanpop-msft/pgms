package tui

import (
	"slices"
	"testing"

	"github.com/gdamore/tcell/v3"

	"github.com/radix29/pgms/internal/format"
	"github.com/radix29/pgms/internal/query"
)

// SQL's editing rules (completion, smart indent, the "--" comment, statement
// selection) apply only while the panel holds SQL, and follow the language both
// ways (gossms a946ef1).
func TestSQLEditingRulesFollowLanguage(t *testing.T) {
	a := newTestApp()
	qp := NewQueryPanel(a, "Query 1")
	a.panels.SetActiveIndex(a.panels.AddPanel(qp))
	qp.SetBounds(0, 0, 80, 24)

	for _, lang := range []format.Language{
		format.LangSQL, format.LangXML, format.LangSQL, format.LangJSON, format.LangText,
	} {
		qp.setLanguage(lang)
		sql := lang == format.LangSQL
		e := qp.editor
		pick := func(ifSQL, otherwise string) string {
			if sql {
				return ifSQL
			}
			return otherwise
		}

		if got := qp.completion.off(); got == sql {
			t.Errorf("%v: completion off = %v", lang, got)
		}

		e.SetText("from")
		qp.HandleKey(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModNone))
		qp.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
		if got, want := e.Text(), pick("from\n    ", "from\n"); got != want {
			t.Errorf("%v: Enter after \"from\" = %q, want %q", lang, got, want)
		}

		e.SetText("<a/>")
		qp.HandleKey(tcell.NewEventKey(tcell.KeyRune, "/", tcell.ModCtrl))
		if got, want := e.Text(), pick("-- <a/>", "<a/>"); got != want {
			t.Errorf("%v: Ctrl+/ = %q, want %q", lang, got, want)
		}

		e.SetText("SELECT 1")
		qp.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl))
		if got, want := e.SelectedText(), pick("SELECT 1", ""); got != want || e.Text() != "SELECT 1" {
			t.Errorf("%v: Ctrl+Enter selected %q in %q, want %q", lang, got, e.Text(), want)
		}

		e.SetText("SELECT 1")
		if got := e.OnBlockClick(0, 0); got != sql {
			t.Errorf("%v: block click claimed = %v, want %v", lang, got, sql)
		}

		if got := a.activePanelIsSQL(); got != sql {
			t.Errorf("%v: Execute at Cursor enabled = %v, want %v", lang, got, sql)
		}
	}
}

// The editor ends a line at a lone CR and a CRLF too: split at LF alone, the
// error colour and go-to-line maps fall behind the text (gossms a6325e3).
func TestMessageLineMapsFollowEveryLineEnding(t *testing.T) {
	qp := NewQueryPanel(newTestApp(), "Query 1")
	qp.setMessages([]query.Message{
		{Text: "a\rb\r\nc\nd"},
		{Text: "boom", IsError: true, Line: 7},
	})
	if got, want := qp.messages.Text(), "a\nb\nc\nd\nboom"; got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	if got, want := qp.messageErrorLines, []bool{false, false, false, false, true}; !slices.Equal(got, want) {
		t.Errorf("messageErrorLines = %v, want %v", got, want)
	}
	if got, want := qp.messageLines, []int{0, 0, 0, 0, 7}; !slices.Equal(got, want) {
		t.Errorf("messageLines = %v, want %v", got, want)
	}
}
