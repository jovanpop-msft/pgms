//go:build livedb

package explain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/radix29/pgmo"
)

// liveTextSetup creates, inside the test's transaction (rolled back), the
// tables the cases read: big enough to spill with a small work_mem, a
// partitioned table, a foreign key.
const liveTextSetup = `
CREATE TABLE tt_cust (id int PRIMARY KEY, region int, name text);
INSERT INTO tt_cust SELECT g, g % 7, 'c' || g FROM generate_series(1, 2000) g;
CREATE TABLE tt_ord (id int PRIMARY KEY, cust int REFERENCES tt_cust, amount numeric, note text);
INSERT INTO tt_ord SELECT g, 1 + g % 2000, g % 1000, md5(g::text) FROM generate_series(1, 300000) g;
CREATE INDEX ON tt_ord (cust);
CREATE INDEX ON tt_ord (amount);
CREATE TABLE tt_part (id int, k int, v text) PARTITION BY RANGE (k);
CREATE TABLE tt_part1 PARTITION OF tt_part FOR VALUES FROM (0) TO (50);
CREATE TABLE tt_part2 PARTITION OF tt_part FOR VALUES FROM (50) TO (100);
INSERT INTO tt_part SELECT g, g % 100, 'v' FROM generate_series(1, 1000) g;
CREATE TABLE tt_noidx (id int);
INSERT INTO tt_noidx SELECT generate_series(1, 100);
ANALYZE tt_cust, tt_ord, tt_part, tt_noidx;
SET max_parallel_workers_per_gather = 2;
SET parallel_setup_cost = 0;
SET parallel_tuple_cost = 0;
SET min_parallel_table_scan_size = 0;
`

// liveTextTrigger puts a row trigger on the partitioned table.
const liveTextTrigger = `CREATE FUNCTION tt_f() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END';
CREATE TRIGGER tt_tg AFTER INSERT OR UPDATE ON tt_part FOR EACH ROW EXECUTE FUNCTION tt_f()`

// liveTextCase is one statement, explained with options (the text between
// the parentheses, without FORMAT) under settings.
type liveTextCase struct {
	name, settings, options, sql string
	minVersion                   int
}

var liveTextCases = []liveTextCase{
	{"hash spill", "SET work_mem = '64kB'; SET max_parallel_workers_per_gather = 0", "ANALYZE, BUFFERS", `SELECT count(*) FROM tt_ord a JOIN tt_ord b ON a.id = b.id`, 0},
	{"never executed", "", "ANALYZE", `SELECT * FROM tt_cust c WHERE c.id = 0 AND EXISTS (SELECT FROM tt_ord o WHERE o.cust = c.id)`, 0},
	{"hashagg spill", "SET work_mem = '64kB'; SET enable_sort = off; SET track_io_timing = on", "ANALYZE, BUFFERS", `SELECT note, count(*) FROM tt_ord GROUP BY note`, 0},
	{"memoize2", "SET enable_hashjoin = off; SET enable_mergejoin = off; SET max_parallel_workers_per_gather = 0", "ANALYZE", `SELECT * FROM tt_cust c JOIN LATERAL (SELECT count(*) FROM tt_cust x WHERE x.region = c.region) s ON true`, 0},
	{"incremental sort", "SET max_parallel_workers_per_gather = 0", "ANALYZE", `SELECT * FROM tt_ord ORDER BY cust, amount LIMIT 50`, 0},
	{"lossy bitmap", "SET work_mem = '64kB'; SET max_parallel_workers_per_gather = 0; SET enable_seqscan = off; SET enable_indexscan = off", "ANALYZE, BUFFERS", `SELECT count(note) FROM tt_ord WHERE amount < 900`, 0},
	{"grouping sets", "", "ANALYZE, VERBOSE", `SELECT region, name, count(*) FROM tt_cust GROUP BY GROUPING SETS ((region), (name), ())`, 0},
	{"rollup sorted", "SET enable_hashagg = off", "", `SELECT region, id, count(*) FROM tt_cust GROUP BY ROLLUP (region, id)`, 0},
	{"merge", "", "ANALYZE", `MERGE INTO tt_noidx t USING (SELECT g AS id FROM generate_series(90, 110) g) s ON t.id = s.id
	  WHEN MATCHED AND s.id < 95 THEN UPDATE SET id = t.id + 1000 WHEN MATCHED AND s.id < 98 THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.id)`, 0},
	{"merge partitioned", "", "BUFFERS off, ANALYZE", `MERGE INTO tt_part t USING generate_series(1, 1010) g ON t.id = g AND t.k = g % 100
	  WHEN MATCHED AND g < 20 THEN DELETE WHEN MATCHED AND g < 30 THEN UPDATE SET v = 'w' WHEN NOT MATCHED THEN INSERT VALUES (g, g % 100, 'n')`, 0},
	{"merge one partition", "", "BUFFERS off, ANALYZE, VERBOSE", `MERGE INTO tt_part t USING (SELECT 7 AS g) s ON t.id = g AND t.k = 7 WHEN MATCHED THEN DELETE`, 0},
	{"on conflict", "", "ANALYZE", `INSERT INTO tt_cust VALUES (1, 1, 'x'), (5000, 1, 'y') ON CONFLICT (id) DO UPDATE SET name = excluded.name WHERE tt_cust.region > 0`, 0},
	{"partitioned update", "", "ANALYZE, VERBOSE, WAL", `UPDATE tt_part SET v = 'w' WHERE id < 10`, 0},
	{"window", "", "ANALYZE", `SELECT id, sum(amount) OVER (PARTITION BY cust ORDER BY id) FROM tt_ord WHERE cust < 5`, 0},
	{"verbose workers", "SET work_mem = '1MB'", "ANALYZE, VERBOSE, BUFFERS", `SELECT cust, sum(amount) FROM tt_ord GROUP BY cust ORDER BY 2 DESC`, 0},
	{"jit", "SET jit_above_cost = 0; SET jit_inline_above_cost = 0; SET jit_optimize_above_cost = 0", "ANALYZE", `SELECT sum(amount * 2) FROM tt_ord`, 0},
	{"io timing", "SET track_io_timing = on", "ANALYZE, BUFFERS", `SELECT count(*) FROM tt_ord`, 0},
	{"serialize memory", "", "ANALYZE, BUFFERS, MEMORY, SERIALIZE", `SELECT * FROM tt_cust`, 17},
	{"fk triggers", "", "ANALYZE", `INSERT INTO tt_ord VALUES (900001, 5, 1, 'x'), (900002, 6, 1, 'y')`, 0},
	{"fk triggers verbose", "", "ANALYZE, VERBOSE", `INSERT INTO tt_ord VALUES (900001, 5, 1, 'x')`, 0},
	{"routed trigger", liveTextTrigger, "ANALYZE, BUFFERS off", `INSERT INTO tt_part VALUES (1, 1, 'x')`, 0},
	{"partition triggers", liveTextTrigger, "ANALYZE, BUFFERS off", `UPDATE tt_part SET v = 'w' WHERE id < 100`, 0},
	{"one relation's trigger", liveTextTrigger, "ANALYZE, BUFFERS off", `UPDATE tt_part1 SET v = 'w' WHERE id < 100`, 0},
	{"disabled", "SET enable_seqscan = off", "", `SELECT * FROM tt_noidx`, 18},
	{"cte material", "SET enable_hashjoin = off; SET enable_mergejoin = off", "ANALYZE", `WITH x AS MATERIALIZED (SELECT * FROM tt_cust WHERE region = 1)
	  SELECT * FROM x a JOIN x b ON a.id < b.id WHERE a.id < 30`, 0},
	{"setops", "", "ANALYZE", `SELECT region FROM tt_cust EXCEPT SELECT 3 UNION SELECT v FROM (VALUES (8)) t(v) INTERSECT SELECT 8`, 0},
	{"misc scans", "", "ANALYZE, VERBOSE", `SELECT * FROM tt_cust WHERE ctid = '(0,1)' UNION ALL SELECT * FROM tt_cust WHERE ctid < '(1,0)' AND false
	  UNION ALL SELECT g, 0, 'f' FROM generate_series(1, 3) g`, 0},
	{"lock rows", "", "ANALYZE", `SELECT * FROM tt_cust WHERE id < 5 ORDER BY id FOR UPDATE`, 0},
	{"estimated settings", "SET random_page_cost = 1.5", "SETTINGS, VERBOSE", `SELECT * FROM tt_part WHERE k = 7`, 0},
	{"timing off", "", "ANALYZE, TIMING off, BUFFERS", `SELECT c.name, count(*) FROM tt_cust c JOIN tt_ord o ON o.cust = c.id GROUP BY c.name`, 0},
	{"tablesample", "", "ANALYZE, VERBOSE", `SELECT * FROM tt_cust TABLESAMPLE bernoulli (10) REPEATABLE (1) WHERE region < 9
	  UNION ALL SELECT * FROM tt_cust TABLESAMPLE system (50)`, 0},
	{"subplans", "", "ANALYZE", `SELECT c.id, (SELECT max(amount) FROM tt_ord o WHERE o.cust = c.id) FROM tt_cust c
	  WHERE c.region = (SELECT min(region) FROM tt_cust) AND EXISTS (SELECT 1 FROM tt_ord o2 WHERE o2.cust = c.id AND o2.amount > 990)`, 0},
	{"rule notify", "CREATE RULE r AS ON UPDATE TO tt_noidx DO ALSO NOTIFY pgms_w76", "", `UPDATE tt_noidx SET id = 1`, 0},
	{"create as existing", "", "", `CREATE TABLE IF NOT EXISTS tt_noidx AS SELECT 1`, 0},
	{"utility", "CREATE MATERIALIZED VIEW tt_mv AS SELECT 1", "", `REFRESH MATERIALIZED VIEW tt_mv`, 0},
}

// TestLiveTextMatchesFormatText explains each case in FORMAT TEXT and FORMAT
// JSON, one after the other in one transaction, and compares the text with
// Text's rendering of the JSON, its figures masked (two runs differ in their
// times and in the memory they take).
func TestLiveTextMatchesFormatText(t *testing.T) {
	if *livedb == "" {
		t.Skip("no -livedb")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	srv, err := pgmo.Connect(ctx, pgmo.ConnectionOptions{ConnString: *livedb})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	version := srv.Version().Major()
	conn, err := srv.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	outer, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Rollback(ctx)
	if _, err := outer.Exec(ctx, liveTextSetup); err != nil {
		t.Fatal(err)
	}
	for _, tc := range liveTextCases {
		if version < tc.minVersion {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			// A nested transaction (a savepoint) per case: its settings
			// end with it.
			tx, err := outer.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if tc.settings != "" {
				if _, err := tx.Exec(ctx, tc.settings); err != nil {
					t.Fatal(err)
				}
			}
			explain := func(format string) string {
				opts := "FORMAT " + format
				if tc.options != "" {
					opts = tc.options + ", " + opts
				}
				// A savepoint per run, so an ANALYZE's effects do not reach
				// the other run.
				run, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer run.Rollback(ctx)
				rows, err := run.Query(ctx, "EXPLAIN ("+opts+") "+tc.sql, pgx.QueryExecModeSimpleProtocol)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return strings.Join(lines, "\n")
			}
			// A first run warms the caches, which the next two would
			// otherwise find in different states (a read, then a hit).
			explain("JSON")
			want := explain("TEXT")
			plan, err := Parse([]byte(explain("JSON")))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.TrimSuffix(plan.Text(), "\n")
			gl := strings.Split(figures.ReplaceAllString(got, "#"), "\n")
			wl := strings.Split(figures.ReplaceAllString(want, "#"), "\n")
			for i := range max(len(gl), len(wl)) {
				var g, w string
				if i < len(gl) {
					g = gl[i]
				}
				if i < len(wl) {
					w = wl[i]
				}
				if g != w {
					t.Errorf("line %d:\n got  %q\n want %q", i+1, g, w)
					t.Logf("--- text:\n%s\n--- rendered:\n%s", want, got)
					return
				}
			}
			t.Logf("\n%s", got)
		})
	}
}
