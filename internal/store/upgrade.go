package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// copyName is where the copy made before an upgrade from schema version v goes: next to the
// database, wannlos.db -> wannlos-before-upgrade-v9.db.
func copyName(path string, v any) string {
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s-before-upgrade-v%v%s", strings.TrimSuffix(path, ext), v, ext)
}

// beforeUpgrade runs before anything is written to the database. It refuses one that a newer
// version has upgraded, and copies one that is about to be upgraded. Only the latest copy is kept.
func beforeUpgrade(ctx context.Context, db *sql.DB, path string) error {
	var v, tables int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > schemaVersion {
		return fmt.Errorf("%s was written by a newer version of Wannlos (database version %d, this one knows %d): run the newer version, or go back to the copy it made before upgrading", path, v, schemaVersion)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type='table'`).Scan(&tables); err != nil {
		return err
	}
	if v == schemaVersion || tables == 0 {
		return nil
	}
	to := copyName(path, v)
	tmp := to + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("copy the database before the upgrade: %w", err)
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("copy the database before the upgrade (is the disk full?): %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return fmt.Errorf("copy the database before the upgrade: %w", err)
	}
	if err := os.Rename(tmp, to); err != nil {
		return fmt.Errorf("copy the database before the upgrade: %w", err)
	}
	slog.Info("database copied before the upgrade", "copy", to, "from", v, "to", schemaVersion)
	old, _ := filepath.Glob(copyName(path, "*"))
	for _, f := range old {
		if f != to {
			os.Remove(f)
		}
	}
	return nil
}
