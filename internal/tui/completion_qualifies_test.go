package tui

import (
	"testing"

	"github.com/radix29/pgmo/pgsql"
)

// A name typed in full is the candidate's last part, however either is quoted:
// Enter after FROM "Orders" must break the line, not add the schema.
func TestQualifiesTyped(t *testing.T) {
	for _, tc := range []struct {
		typed, text string
		want        bool
	}{
		{"leads", "sales.leads", true},
		{"LEADS", "sales.leads", true},
		{`"leads"`, "sales.leads", true},
		{`"Orders"`, `sales."Orders"`, true},
		{`"Or""d"`, `sales."Or""d"`, true},
		{`"a.b"`, `sales."a.b"`, true},
		{"Orders", `sales."Orders"`, false},
		{`b`, `sales."a.b"`, false},
		{"lead", "sales.leads", false},
		{"leads", "leads", false},
		{"eads", "sales.leads", false},
	} {
		if got := qualifiesTyped(pgsql.FoldIdent(tc.typed), tc.text); got != tc.want {
			t.Errorf("qualifiesTyped(%s, %s) = %v, want %v", tc.typed, tc.text, got, tc.want)
		}
	}
}
