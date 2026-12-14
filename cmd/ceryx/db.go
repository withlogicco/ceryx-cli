package main

// Every SQL call lives in this file, so the driver can be swapped in one place.

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // pure Go: keeps CGO_ENABLED=0 and the cross-compiled release
)

//go:embed migrations/*.sql
var migrationFS embed.FS

type migration struct {
	Version  int    `json:"version"`
	Name     string `json:"name"`
	up, down string
}

func (m migration) String() string { return fmt.Sprintf("%04d_%s", m.Version, m.Name) }

// migrations are the embedded migrations/NNNN_name.{up,down}.sql files, in order.
var migrations = loadMigrations()

func loadMigrations() []migration {
	byVersion := map[int]*migration{}
	entries, _ := fs.ReadDir(migrationFS, "migrations")
	for _, e := range entries {
		base, dir, ok := strings.Cut(strings.TrimSuffix(e.Name(), ".sql"), ".")
		num, name, ok2 := strings.Cut(base, "_")
		v, err := strconv.Atoi(num)
		if !ok || !ok2 || err != nil || (dir != "up" && dir != "down") {
			panic("bad migration file name " + e.Name())
		}
		body, _ := migrationFS.ReadFile(path.Join("migrations", e.Name()))
		m := byVersion[v]
		if m == nil {
			m = &migration{Version: v, Name: name}
			byVersion[v] = m
		}
		if dir == "up" {
			m.up = string(body)
		} else {
			m.down = string(body)
		}
	}
	var list []migration
	for _, m := range byVersion {
		list = append(list, *m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Version < list[j].Version })
	for i, m := range list {
		if m.Version != i+1 || m.up == "" || m.down == "" {
			panic("migrations must be numbered from 1 with both up and down files: " + m.String())
		}
	}
	return list
}

func latestVersion() int { return len(migrations) }

// openDB opens the SQLite database at path. With create false a missing file is a
// not-found error instead of being created.
func openDB(path string, create, readOnly bool) (*sql.DB, error) {
	if !create {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return nil, exitErr{exitNotFound, fmt.Errorf("database %s not found", path)}
		}
	}
	// busy_timeout makes the CLI wait instead of failing while nginx holds a lock.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)"
	if readOnly {
		dsn += "&mode=ro"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, exitErr{exitUnavailable, err}
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, exitErr{exitUnavailable, fmt.Errorf("open database %s: %w", path, err)}
	}
	return db, nil
}

func userVersion(db *sql.DB) (int, error) {
	var v int
	err := db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

func hasResourceTable(db *sql.DB) (bool, error) {
	var n int
	err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'resource'").Scan(&n)
	return n > 0, err
}

// schemaVersion returns the database's version, treating a database created by
// nginx before versioning (version 0 with a resource table) as version 1.
func schemaVersion(db *sql.DB) (version int, unversioned bool, err error) {
	if version, err = userVersion(db); err != nil || version != 0 {
		return version, false, err
	}
	has, err := hasResourceTable(db)
	if has {
		return 1, true, err
	}
	return 0, false, err
}

func errTooNew(v int) error {
	return exitErr{exitConflict, fmt.Errorf("database is at version %d, this ceryx supports up to %d", v, latestVersion())}
}

// markInitial sets version 1 on a database whose schema nginx created unversioned.
func markInitial(db *sql.DB) error {
	_, err := db.Exec("PRAGMA user_version = 1")
	return err
}

// applyMigration runs one migration up or down in a transaction that also sets the
// resulting user_version.
func applyMigration(db *sql.DB, m migration, up bool) error {
	body, version := m.up, m.Version
	if !up {
		body, version = m.down, m.Version-1
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(body); err != nil {
		return fmt.Errorf("migration %s: %w", m, err)
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

// vacuumInto writes a consistent copy of the database to dest; it is safe while
// nginx is running in WAL mode.
func vacuumInto(db *sql.DB, dest string) error {
	_, err := db.Exec("VACUUM INTO ?", dest)
	return err
}

// integrityCheck runs PRAGMA integrity_check and returns an error describing any
// problem.
func integrityCheck(db *sql.DB) error {
	rows, err := db.Query("PRAGMA integrity_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		if s != "ok" {
			problems = append(problems, s)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// flushResources deletes every route and certificate and returns how many rows went.
func flushResources(db *sql.DB) (int64, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec("DELETE FROM resource")
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
