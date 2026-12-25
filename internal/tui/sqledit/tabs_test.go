package sqledit

import (
	"testing"

	"github.com/radix29/tuikit/controls/editor"
)

// Tabs in PostgreSQL's literals, quoted identifiers and COPY rows survive the
// editor; tabs laid out around them, and in comments, become spaces.
func TestConfiguredEditorKeepsDataTabs(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"code", "SELECT\t1;", "SELECT  1;"},
		{"literal", "\tSELECT\t'a\tb'\t;", "  SELECT  'a\tb'  ;"},
		{"doubled quote", "SELECT 'it''s\ta'\t|| E'\\'\t'", "SELECT 'it''s\ta'  || E'\\'\t'"},
		{"literal over lines", "SELECT '<r>\n\t<a/>\n</r>\t'\n\t, 1", "SELECT '<r>\n\t<a/>\n</r>\t'\n  , 1"},
		{"quoted identifier", "SELECT\t\"c\td\"", "SELECT  \"c\td\""},
		{"array subscript", "SELECT a[\t1]", "SELECT a[  1]"},
		{"comments", "--\tdon't\n\t/* it's\n\t*/\t1", "--  don't\n  /* it's\n  */  1"},
		{"dollar quote", "SELECT\t$$a\tb$$", "SELECT  $$a\tb$$"},
		{"routine body", "DO\t$x$\nif a:\n\tb\n$x$\tLANGUAGE plpython3u;", "DO  $x$\nif a:\n\tb\n$x$  LANGUAGE plpython3u;"},
		{"copy", "COPY\tpublic.t (a, b) FROM stdin;\n1\tdon't\n\t2\n\\.\n\tSELECT\t1;",
			"COPY  public.t (a, b) FROM stdin;\n1\tdon't\n\t2\n\\.\n  SELECT  1;"},
		{"copy from stdout, the same", "COPY t FROM stdout;\n1\t2\n\\.\n\tx", "COPY t FROM stdout;\n1\t2\n\\.\n  x"},
		{"copy with options over lines", "copy t\n\tfrom STDIN\n\twith (format csv);\n1\t2\n\\.\n\tx",
			"copy t\n  from STDIN\n  with (format csv);\n1\t2\n\\.\n  x"},
		{"two copies", "COPY t FROM stdin;\n\\.\n\n--\tb\nCOPY u FROM stdin;\n1\t2\n\\.\n",
			"COPY t FROM stdin;\n\\.\n\n--  b\nCOPY u FROM stdin;\n1\t2\n\\.\n"},
		{"code after copy's semicolon", "COPY t FROM stdin;\tSELECT 1;\n1\t2\n\\.\n\tx",
			"COPY t FROM stdin;  SELECT 1;\n1\t2\n\\.\n  x"},
		{"copy after a meta-command", "\\connect\tdb\nCOPY t FROM stdin;\n1\t2\n\\.", "\\connect  db\nCOPY t FROM stdin;\n1\t2\n\\."},
		{"meta copy", "\\copy t from stdin\n1\t2\n\\.\n\tx", "\\copy t from stdin\n1\t2\n\\.\n  x"},
		{"copy after gset", "SELECT\t1 AS a \\gset\nCOPY t FROM stdin;\n1\t2\n\\.\n\tx", "SELECT  1 AS a \\gset\nCOPY t FROM stdin;\n1\t2\n\\.\n  x"},
		{"copy sent by g", "COPY t FROM stdin \\g\n1\t2\n\\.\n\tx", "COPY t FROM stdin \\g\n1\t2\n\\.\n  x"},
		{"meta-command inside a statement", "SELECT 1,\n\\echo x\n\t2;\nCOPY t FROM stdin;\n1\t2\n\\.", "SELECT 1,\n\\echo x\n  2;\nCOPY t FROM stdin;\n1\t2\n\\."},
		{"quote left open by a meta-command", "\\echo don't\n\tSELECT 'a\tb';", "\\echo don't\n  SELECT 'a\tb';"},
		{"comment left open by a meta-command", "\\echo /*\nCOPY t FROM stdin;\n1\t2\n\\.", "\\echo /*\nCOPY t FROM stdin;\n1\t2\n\\."},
		{"escaped semicolon", "SELECT 1\\; SELECT 'a\n\tb';\n\tx", "SELECT 1\\; SELECT 'a\n\tb';\n  x"},
		{"copy after an escaped semicolon", "SELECT 1\\; COPY t FROM stdin;\n1\t2\n\\.", "SELECT 1\\; COPY t FROM stdin;\n1\t2\n\\."},
		{"copy from a file", "COPY t FROM 'stdin';\n\tSELECT 1;", "COPY t FROM 'stdin';\n  SELECT 1;"},
		{"copy to", "COPY t TO stdout;\n\tSELECT 1;", "COPY t TO stdout;\n  SELECT 1;"},
		{"not a copy", "SELECT copy FROM stdin;\n\tSELECT 1;", "SELECT copy FROM stdin;\n  SELECT 1;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loaded := editor.NewEditor(nil)
			loaded.SetIndentWidth(2)
			Configure(loaded)
			loaded.SetText(tc.in)
			if got := loaded.Text(); got != tc.want {
				t.Errorf("SetText: Text() = %q, want %q", got, tc.want)
			}
			pasted := editor.NewEditor(nil)
			pasted.SetIndentWidth(2)
			Configure(pasted)
			pasted.Paste(tc.in)
			if got := pasted.Text(); got != tc.want {
				t.Errorf("Paste: Text() = %q, want %q", got, tc.want)
			}
		})
	}
}

// A row pasted among COPY's rows is data by where it lands.
func TestPasteIntoCopyRowsKeepsTabs(t *testing.T) {
	e := editor.NewEditor(nil)
	Configure(e)
	e.SetText("COPY t FROM stdin;\n1\t2\n\\.")
	e.SelectRange(2, 0, 2, 0)
	e.Paste("3\t4\n")
	if got, want := e.Text(), "COPY t FROM stdin;\n1\t2\n3\t4\n\\."; got != want {
		t.Errorf("Text() = %q, want %q", got, want)
	}
}
