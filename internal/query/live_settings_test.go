//go:build livedb

package query

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// TestLiveSettings: Open reads the settings, Set applies one through
// set_config and reads them back, a bad value is the server's error and
// changes nothing, a script's own SET shows after the run, and Set is
// refused inside a transaction block.
func TestLiveSettings(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	st, ok := s.Settings()
	if !ok || st.StatementTimeout == "" || !slices.Contains(st.Schemas, "pg_catalog") {
		t.Fatalf("Settings = %+v, %v", st, ok)
	}
	st, err := s.Set(ctx, SettingStatementTimeout, "90s")
	if err != nil || st.StatementTimeout != "90s" {
		t.Fatalf("Set timeout = %+v, %v", st, err)
	}
	if _, err := s.Set(ctx, SettingStatementTimeout, "soon"); err == nil {
		t.Fatal("a bad timeout was accepted")
	}
	if st, _ := s.Settings(); st.StatementTimeout != "90s" {
		t.Errorf("a refused value changed the timeout to %q", st.StatementTimeout)
	}
	st, err = s.Set(ctx, SettingSearchPath, `"Odd Schema", pg_temp`)
	if err != nil || st.SearchPath != `"Odd Schema", pg_temp` {
		t.Fatalf("Set search_path = %+v, %v", st, err)
	}
	res := s.Execute(ctx, "SET search_path = public; SET statement_timeout = 0")
	if !res.SettingsRead || res.Settings.SearchPath != "public" || res.Settings.StatementTimeout != "0" ||
		!slices.Contains(res.Settings.Schemas, "public") || slices.Contains(res.Settings.Schemas, "Odd Schema") {
		t.Errorf("after the script's SET: %+v (read %v)", res.Settings, res.SettingsRead)
	}
	if len(res.Settings.TempRelations) != 0 {
		t.Errorf("TempRelations = %q before any", res.Settings.TempRelations)
	}
	res = s.Execute(ctx, `CREATE TEMP TABLE "Temp T" (a int); CREATE TEMP VIEW tv AS SELECT 1 a`)
	slices.Sort(res.Settings.TempRelations)
	if !slices.Equal(res.Settings.TempRelations, []string{"Temp T", "tv"}) {
		t.Errorf("TempRelations = %q", res.Settings.TempRelations)
	}
	s.Execute(ctx, "BEGIN")
	if _, err := s.Set(ctx, SettingStatementTimeout, "1s"); !errors.Is(err, ErrTransactionOpen) {
		t.Errorf("Set in a transaction = %v", err)
	}
	if res := s.Execute(ctx, "SELECT 1/0"); res.SettingsRead || res.Tx != TxFailed {
		t.Errorf("a failed transaction's settings were read (%v, %v)", res.SettingsRead, res.Tx)
	}
	s.Execute(ctx, "ROLLBACK")
}

// TestLiveTransactionUntouched: reading the settings after a run takes no
// snapshot before the block's first query.
func TestLiveTransactionUntouched(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	s.Execute(ctx, "BEGIN")
	res := s.Execute(ctx, "SET search_path = public")
	if !res.SettingsRead || res.Settings.SearchPath != "public" {
		t.Errorf("settings in a new block: %+v (read %v)", res.Settings, res.SettingsRead)
	}
	if res := s.Execute(ctx, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE"); res.HasErrors() || res.Tx != TxActive {
		t.Fatalf("SET TRANSACTION after BEGIN: %v, %q", res.Tx, texts(res))
	}
	// A block ended by EndTransaction leaves the next one as new.
	s.Execute(ctx, "SELECT 1")
	if err := s.EndTransaction(ctx, true); err != nil {
		t.Fatal(err)
	}
	s.Execute(ctx, "BEGIN")
	if res := s.Execute(ctx, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE"); res.HasErrors() {
		t.Errorf("SET TRANSACTION in the block after EndTransaction: %q", texts(res))
	}
	s.Execute(ctx, "ROLLBACK")
}

// TestLiveAutocommitOff: a statement opens a block that stays open, a
// statement the server refuses in one (VACUUM) is sent without, and
// transaction control is sent as typed.
func TestLiveAutocommitOff(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	off := WithAutocommit(false)
	if res := s.Execute(ctx, "VACUUM pg_catalog.pg_am", off); res.HasErrors() || res.Tx != TxIdle {
		t.Fatalf("VACUUM: %v, %v", texts(res), res.Tx)
	}
	res := s.Execute(ctx, "CREATE TEMP TABLE ac (a int); INSERT INTO ac VALUES (1)", off)
	if res.HasErrors() || res.Tx != TxActive {
		t.Fatalf("autocommit off left %v: %v", res.Tx, texts(res))
	}
	if got := texts(res); !slices.Equal(got, []string{"CREATE TABLE", "INSERT 0 1"}) {
		t.Errorf("messages = %q, want no BEGIN of pgMS's own", got)
	}
	if res := s.Execute(ctx, "ROLLBACK", off); res.Tx != TxIdle {
		t.Fatalf("ROLLBACK left %v", res.Tx)
	}
	if res := s.Execute(ctx, "SELECT count(*) FROM pg_class WHERE relname = 'ac'", off); res.Tx != TxActive ||
		len(res.Sets) != 1 || res.Sets[0].Rows[0][0] != "0" {
		t.Errorf("the rolled-back table survived, or the SELECT opened no block: %v", res.Tx)
	}
	s.Execute(ctx, "COMMIT", off)
	if res := s.Execute(ctx, "SELECT 1"); res.Tx != TxIdle {
		t.Errorf("autocommit on opened a block: %v", res.Tx)
	}
}

// A settings read that times out inside a transaction block, one with no query
// yet included, leaves the block open: a search_path of many schemas makes the
// read outlast the script's own statement_timeout.
func TestLiveSettingsReadSparesTransaction(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	res := s.Execute(ctx, `SELECT length(pg_catalog.set_config('search_path',
 (SELECT string_agg('nosuch_' || g, ',') FROM pg_catalog.generate_series(1, 100000) g), false));
BEGIN; SET LOCAL statement_timeout = '1ms'`)
	if res.Tx != TxActive || res.SettingsRead || res.SessionLost || res.HasErrors() {
		t.Fatalf("tx %v, settings read %v, lost %v: %q", res.Tx, res.SettingsRead, res.SessionLost, texts(res))
	}
	if err := s.EndTransaction(ctx, false); err != nil || s.State().Tx != TxIdle {
		t.Fatalf("rollback: %v, tx %v", err, s.State().Tx)
	}
}

// TestLiveClientEncodingKept: a script changing client_encoding, as pg_dump's
// do, does not change what the text after it means, in a transaction block or
// out of one; the run says so.
func TestLiveClientEncodingKept(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	const note = "client_encoding stays UTF8, the encoding pgMS sends and reads text in."
	for _, script := range []string{
		"SET client_encoding = 'LATIN1'; SELECT 'é', length('é')",
		"BEGIN; SET LOCAL client_encoding = 'LATIN1'; SELECT 'é', length('é'); COMMIT",
		"SELECT set_config('client_encoding', 'LATIN1', false); SELECT 'é', length('é')",
	} {
		res := s.Execute(ctx, script)
		last := res.Sets[len(res.Sets)-1]
		if res.HasErrors() || !slices.Equal(last.Rows[0], []string{"é", "1"}) || !slices.Contains(texts(res), note) {
			t.Errorf("%s: %q, %q", script, last.Rows, texts(res))
		}
	}
	if res := s.Execute(ctx, "SET client_encoding = 'UTF8'"); slices.Contains(texts(res), note) {
		t.Errorf("an unchanged encoding is reported: %q", texts(res))
	}
}

// TestLiveSettingsAfterDiscard: DISCARD ALL and DEALLOCATE ALL drop what the
// settings read may have prepared; it is still answered.
func TestLiveSettingsAfterDiscard(t *testing.T) {
	s := liveSession(t)
	ctx := context.Background()
	for _, script := range []string{"SELECT 1", "DISCARD ALL", "DEALLOCATE ALL", "SELECT 1", "BEGIN; SELECT 1; DEALLOCATE ALL", "SELECT 1", "COMMIT"} {
		if res := s.Execute(ctx, script); !res.SettingsRead || res.HasErrors() {
			t.Errorf("%s: settings read %v, %q", script, res.SettingsRead, texts(res))
		}
	}
	if res := s.Execute(ctx, "SELECT name FROM pg_prepared_statements"); len(res.Sets[0].Rows) != 0 {
		t.Errorf("pgMS's own statements are prepared in the session: %q", res.Sets[0].Rows)
	}
}
