package tui

import (
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// The status bar's one line of a failed connect says why, however many tries
// pgx made (sslmode=prefer makes two).
func TestErrorLine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close() // refuses from here on
	for _, hosts := range []string{"127.0.0.1", "127.0.0.1,localhost"} {
		_, err := pgconn.Connect(t.Context(), "host="+hosts+" port="+port+" user=u dbname=d sslmode=prefer")
		if err == nil {
			t.Fatal("connected to a closed port")
		}
		if got := errorLine("pgmo: connect: " + err.Error()); !strings.Contains(got, "refused") || strings.Contains(got, "\n") {
			t.Errorf("%s: %q of %q", hosts, got, err)
		}
		if got := (&ReplicationDashboard{err: err}).note(); !strings.Contains(got, "refused") || strings.Contains(got, "\n") {
			t.Errorf("%s: the dashboard's note is %q", hosts, got)
		}
	}
	for msg, want := range map[string]string{"\n a: b\n c": "a: b", "x": "x", "": ""} {
		if got := errorLine(msg); got != want {
			t.Errorf("%q: %q, want %q", msg, got, want)
		}
	}
}
