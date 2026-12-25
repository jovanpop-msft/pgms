package tui

import (
	"testing"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

func TestActivityMonitorTitleNamesServerOnlyWhenSeveral(t *testing.T) {
	a := newTestApp()
	a.cfg.Connections = []config.Connection{{Host: "gamma", Profile: "prod"}}
	add := func(host string, port int) *ActivityMonitor {
		am := NewActivityMonitor(a, &db.ServerConn{Opts: config.Connection{Host: host, Port: port}})
		a.panels.AddPanel(am)
		return am
	}
	check := func(am *ActivityMonitor, title, preview string) {
		t.Helper()
		if got := am.Title(); got != title {
			t.Errorf("title = %q, want %q", got, title)
		}
		if got := am.ListPreview(); got != preview {
			t.Errorf("preview = %q, want %q", got, preview)
		}
	}
	one := add("alpha", 0)
	check(one, "Activity Monitor", "Activity Monitor - alpha")
	two := add("beta", 5418)
	long := add("a-very-long-host-name.example.com", 5415)
	saved := add("gamma", 0)
	check(one, "ActMon — alpha", "Activity Monitor - alpha")
	check(two, "ActMon — beta:5418", "Activity Monitor - beta:5418")
	check(long, "ActMon — a-very-long-h...:5415", "Activity Monitor - a-very-long-host-name.example.com:5415")
	check(saved, "ActMon — prod", "Activity Monitor - prod")

	for a.panels.Count() > 1 {
		a.panels.RemovePanel(a.panels.Count() - 1)
	}
	check(one, "Activity Monitor", "Activity Monitor - alpha")
}
