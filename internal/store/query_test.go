package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/slots"
)

func TestQueryReadOnly(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.SaveSettings(ctx, map[string]string{"GOOGLE_MAPS_API_KEY": "secret"}); err != nil {
		t.Fatal(err)
	}
	a := newUser(t, st, "alice")
	b := newUser(t, st, "bob")
	ca := newCommute(t, st, a, "Work A")
	cb := newCommute(t, st, b, "Work B")
	for _, c := range []struct {
		id int64
		d  int
	}{{ca, 3600}, {cb, 1800}} {
		if err := st.InsertSample(ctx, Sample{CommuteID: c.id, LocalDate: "2026-12-02", Slot: "07:00", Kind: "observed", Provider: "tomtom", DurationS: c.d}); err != nil {
			t.Fatal(err)
		}
	}

	res, err := st.Query(ctx, a, `WITH x AS (SELECT provider, duration_s FROM samples) SELECT provider, AVG(duration_s) / 60.0 AS m FROM x GROUP BY 1`, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != "tomtom" || res.Rows[0][1] != 60.0 {
		t.Fatalf("rows: %v", res.Rows)
	}
	if res, err := st.Query(ctx, a, `SELECT name FROM sqlite_schema WHERE type='table'`, 2); err != nil || !res.Truncated || len(res.Rows) != 2 {
		t.Fatalf("schema/truncate: %v %v", res, err)
	}
	// Each user sees only their own commutes and samples, however the query is written.
	for _, q := range []string{
		`SELECT name FROM commutes`,
		`SELECT c.name FROM samples s JOIN commutes c ON c.id = s.commute_id`,
		`WITH x AS (SELECT * FROM commutes) SELECT name FROM x`,
		`SELECT name FROM commutes WHERE id IN (SELECT commute_id FROM samples)`,
	} {
		for uid, want := range map[int64]string{a: "Work A", b: "Work B"} {
			res, err := st.Query(ctx, uid, q, 10)
			if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != want {
				t.Fatalf("user %d, %s: %v %v", uid, q, res, err)
			}
		}
	}
	if _, err := st.Query(ctx, 0, `SELECT 1`, 1); err == nil {
		t.Fatal("query without a user allowed")
	}

	for _, q := range []string{
		`SELECT value FROM settings`,
		`SELECT name FROM main.commutes`,
		`SELECT duration_s FROM main.samples`,
		`WITH x AS (SELECT * FROM main.samples) SELECT * FROM x`,
		`SELECT (SELECT COUNT(*) FROM main.commutes)`,
		// a WITH table named like one of the views is no way past them
		`WITH samples AS (SELECT * FROM main.samples) SELECT * FROM samples`,
		`WITH samples AS (SELECT value FROM settings) SELECT * FROM samples`,
		`WITH commutes AS (SELECT password_hash FROM users) SELECT * FROM commutes`,
		`WITH commutes AS (SELECT token FROM main.sessions) SELECT * FROM commutes`,
		`WITH samples AS (SELECT COUNT(*) FROM users) SELECT * FROM samples`,
		`SELECT * FROM (WITH samples AS (SELECT hash FROM api_tokens) SELECT * FROM samples)`,
		`SELECT * FROM pragma_table_info('users')`,
		`CREATE TEMP VIEW v AS SELECT * FROM main.commutes`,
		`DROP VIEW temp.commutes`,
		`SELECT * FROM users`,
		`SELECT hash FROM api_tokens`,
		`SELECT data FROM sessions`,
		`SELECT s.id FROM samples s JOIN settings k ON 1`,
		`SELECT (SELECT value FROM settings LIMIT 1)`,
		`DELETE FROM samples`,
		`UPDATE samples SET duration_s = 1`,
		`INSERT INTO commutes(name) VALUES ('x')`,
		`DROP TABLE samples`,
		`PRAGMA query_only = 0`,
		`ATTACH DATABASE ':memory:' AS m`,
		`CREATE TABLE t(x)`,
	} {
		if _, err := st.Query(ctx, a, q, 10); err == nil {
			t.Fatalf("%s: allowed", q)
		} else if !errors.Is(err, ErrQueryDenied) {
			t.Logf("%s: %v", q, err) // refused, with another error than the authorizer's
		}
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM samples`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("samples after refused writes: %d %v", n, err)
	}
}

func TestQueryLimits(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	a := newUser(t, st, "alice")
	if _, err := st.Query(ctx, a, `SELECT zeroblob(900000000)`, 1); err == nil {
		t.Error("a value of 900 MB allowed")
	}
	res, err := st.Query(ctx, a, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n LIMIT 1000) SELECT zeroblob(1000000), i FROM n`, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Rows) != maxResultBytes/1000000 {
		t.Errorf("1 GB of rows: got %d", len(res.Rows))
	}
	for _, table := range []string{"samples", "commutes", "commute_days", "roadwork_routes", "slowdowns"} { // reads no column, which SQLite asks about differently
		if _, err := st.Query(ctx, a, `SELECT COUNT(*) FROM `+table, 1); err != nil {
			t.Errorf("count %s: %v", table, err)
		}
	}
	slow, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := st.Query(slow, a, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT COUNT(*) FROM n`, 1); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("endless query: %v after %v", err, time.Since(start))
	}
	if _, err := st.Query(ctx, a, `SELECT 1`, 1); err != nil {
		t.Errorf("the query after it: %v", err)
	}
}

func TestDatabaseFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	newUser(t, st, "alice")
	for _, f := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, fi, err)
		}
	}
}

func TestTokens(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	a, b := newUser(t, st, "alice"), newUser(t, st, "bob")
	tok, err := st.CreateToken(ctx, a, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	for plain, want := range map[string]int64{tok: a, tok + "x": 0, "": 0, "cso_": 0, tok[4:]: 0} {
		if uid, err := st.CheckToken(ctx, plain); err != nil || uid != want {
			t.Fatalf("%q: %v %v", plain, uid, err)
		}
	}
	if ts, _ := st.Tokens(ctx, b); len(ts) != 0 {
		t.Fatalf("bob sees alice's tokens: %+v", ts)
	}
	ts, _ := st.Tokens(ctx, a)
	if len(ts) != 1 || ts[0].Name != "Laptop" || ts[0].LastUsed.IsZero() || ts[0].Hint != "…"+tok[len(tok)-4:] {
		t.Fatalf("tokens: %+v", ts)
	}
	var stored string
	st.db.QueryRow(`SELECT hash FROM api_tokens`).Scan(&stored)
	if stored == tok {
		t.Fatal("token stored in plain text")
	}
	if err := st.DeleteToken(ctx, b, ts[0].ID); err != nil {
		t.Fatal(err)
	}
	if uid, _ := st.CheckToken(ctx, tok); uid != a {
		t.Fatal("bob revoked alice's token")
	}
	if err := st.DeleteToken(ctx, a, ts[0].ID); err != nil {
		t.Fatal(err)
	}
	if uid, _ := st.CheckToken(ctx, tok); uid != 0 {
		t.Fatal("revoked token still valid")
	}
}

func newUser(t *testing.T, st *Store, name string) int64 {
	t.Helper()
	id, err := st.CreateUser(context.Background(), User{Username: name}, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func newCommute(t *testing.T, st *Store, uid int64, name string) int64 {
	t.Helper()
	c := Commute{UserID: uid, Name: name, Origin: "1,1", Destination: "2,2", Weekdays: []time.Weekday{time.Monday},
		Window: slots.Window{From: 7 * 60, To: 8 * 60}, Enabled: true}
	id, err := st.SaveCommute(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
