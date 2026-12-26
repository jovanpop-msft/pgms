//go:build livedb

package tui

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// Every change of one membership in the grid, applied and read back: the row
// ends as the grid showed it, or, where another grantor gave it too, that and
// the other's options. Run as TestLiveRoleMembershipRoundTrip.
func TestLiveRoleMembershipRoundTrip(t *testing.T) {
	if *livedb == "" {
		t.Skip("no -livedb")
	}
	o, err := pgmo.ParseConnectionString(*livedb)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	sc, err := db.Connect(ctx, config.Connection{
		Host: o.Host, Port: o.Port, Database: o.Database, User: o.User,
		Service: o.Service, SSLMode: o.SSLMode, SSLRootCert: o.SSLRootCert,
	}, db.RoleExplorer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Close)
	pool := sc.Server.Pool()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	prefix := fmt.Sprintf("pgms_test_%08x_", rand.Uint32())
	group, member, other := prefix+"group", prefix+"member", prefix+"other"
	for _, r := range []string{group, member, other} {
		exec("CREATE ROLE " + r)
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), "DROP OWNED BY "+r+"; DROP ROLE "+r); err != nil {
				t.Error(err)
			}
		})
	}
	v16 := sc.Server.Version() >= pgmo.PostgreSQL16

	// open loads the page and finds the row of the pair.
	open := func(memberOf bool) (*propsheet.ToggleGridRow, propApply, int) {
		t.Helper()
		page, want := pageRoleMembership(sc, group, false), member
		if memberOf {
			page, want = pageRoleMembership(sc, member, true), group
		}
		f, apply, err := page.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range f.Rows() {
			if g, ok := r.(*propsheet.ToggleGridRow); ok {
				for i, text := range g.Text() {
					if text[0] == want {
						return g, apply, i
					}
				}
			}
		}
		t.Fatalf("no row %s", want)
		return nil, nil, 0
	}
	states := []membershipState{{}}
	for i := range 8 {
		s := membershipState{granted: true, admin: i&1 != 0, inherit: i&2 != 0, set: i&4 != 0}
		if v16 || s.inherit && s.set { // 15 has no such option: always on
			states = append(states, s)
		}
	}
	// drive makes the row read as s through the toggles.
	drive := func(g *propsheet.ToggleGridRow, row int, s membershipState) {
		t.Helper()
		want := s.values(v16)
		for c, v := range want {
			if g.Values()[row][c] != v {
				g.Toggle(row, c)
			}
		}
		if got := membershipFromValues(g.Values()[row]); fmt.Sprint(got.values(v16)) != fmt.Sprint(want) {
			t.Fatalf("setup: the grid shows %v, want %v", got, want)
		}
	}
	revokeAll := "REVOKE " + group + " FROM " + member
	word := map[bool]string{true: "TRUE", false: "FALSE"}
	for _, memberOf := range []bool{false, true} {
		for _, was := range states {
			for _, now := range states {
				g, apply, row := open(memberOf)
				drive(g, row, was)
				if err := apply(ctx); err != nil {
					t.Fatalf("to %+v: %v", was, err)
				}
				g, apply, row = open(memberOf)
				if got := g.Values()[row]; fmt.Sprint(got) != fmt.Sprint(was.values(v16)) {
					t.Errorf("memberOf %v, set up: read %v, want %v", memberOf, got, was.values(v16))
				}
				drive(g, row, now)
				if err := apply(ctx); err != nil {
					t.Fatalf("%+v to %+v: %v", was, now, err)
				}
				g, _, row = open(memberOf)
				if got := g.Values()[row]; fmt.Sprint(got) != fmt.Sprint(now.values(v16)) {
					t.Errorf("memberOf %v, %+v to %+v: read %v", memberOf, was, now, got)
				}
			}
		}
		if _, err := pool.Exec(ctx, revokeAll); err != nil {
			t.Fatal(err)
		}
	}
	if !v16 {
		return
	}
	// Another grantor's membership: what is ticked is added, no more.
	exec("GRANT " + group + " TO " + other + " WITH ADMIN TRUE")
	for _, was := range states[1:] {
		if was.admin {
			continue // the member would hold ADMIN from its own grantor, a loop
		}
		for _, now := range states[1:] {
			tx := "SET ROLE " + other + "; GRANT " + group + " TO " + member + " WITH INHERIT " + word[was.inherit] +
				", SET " + word[was.set] + "; RESET ROLE"
			exec(tx)
			g, apply, row := open(false)
			drive(g, row, now)
			if err := apply(ctx); err != nil {
				t.Fatalf("another's %+v to %+v: %v", was, now, err)
			}
			g, _, row = open(false)
			want := membershipState{granted: true, admin: now.admin, inherit: was.inherit || now.inherit, set: was.set || now.set}
			if got := membershipFromValues(g.Values()[row]); got != want {
				t.Errorf("another's %+v to %+v: read %+v, want %+v", was, now, got, want)
			}
			exec(revokeAll)
			exec("REVOKE " + group + " FROM " + member + " GRANTED BY " + other)
		}
	}
}
