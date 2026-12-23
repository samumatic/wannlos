package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setVersion(t *testing.T, path string, q ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range q {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestUpgradeCopiesFirst(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "w.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(context.Background(), User{Username: "sam"}, "h", true); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if fs, _ := filepath.Glob(filepath.Join(dir, "*before-upgrade*")); len(fs) != 0 {
		t.Fatalf("a new database was copied: %v", fs)
	}
	setVersion(t, path, `ALTER TABLE users DROP COLUMN session_epoch`, `PRAGMA user_version = 9`)
	older := filepath.Join(dir, "w-before-upgrade-v7.db")
	os.WriteFile(older, nil, 0o600)
	if st, err = Open(path); err != nil {
		t.Fatal(err)
	}
	u, _, err := st.UserByName(context.Background(), "sam")
	if err != nil || u.SessionEpoch != 0 {
		t.Fatalf("after the upgrade: %+v %v", u, err)
	}
	st.Close()
	c, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "w-before-upgrade-v9.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var name string
	var v int
	if err := c.QueryRow(`SELECT username FROM users`).Scan(&name); err != nil || name != "sam" {
		t.Errorf("copy: %q %v", name, err)
	}
	if c.QueryRow(`PRAGMA user_version`).Scan(&v); v != 9 {
		t.Errorf("copy has version %d", v)
	}
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Error("the older copy is still there")
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	setVersion(t, path, `PRAGMA user_version = 99`)
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Errorf("opened a newer database: %v", err)
	}
}
