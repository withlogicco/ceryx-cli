package main

import (
	"bytes"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) {
	spawnHelper()
	stdinIsTerminal = func() bool { return false } // tests never prompt
	os.Exit(m.Run())
}

// requireRoot skips a test unless it runs as root; in the Docker test stage it fails
// instead, so root-only tests can't be skipped silently.
func requireRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		return
	}
	if os.Getenv("CERYX_TEST_REQUIRE_ROOT") == "1" {
		t.Fatal("this test needs root")
	}
	t.Skip("needs root")
}

func sqlDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := openDB(path, true, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func exec1(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func scalarInt(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const insertRoute = `INSERT INTO resource (kind, key, value) VALUES ('route', 'a.com', '{"target":"app:80"}')`

func dbPath(t *testing.T) string { return filepath.Join(t.TempDir(), "data", "db.sqlite") }

func TestDBMigrate(t *testing.T) {
	path := dbPath(t)
	db := []string{"db", "migrate", "--db", path}

	code, stdout, stderr := ceryx(t, db...)
	if code != 0 || stdout != "applied 0001_initial\n" {
		t.Fatalf("new: %d %q %q", code, stdout, stderr)
	}
	conn := sqlDB(t, path)
	if v := scalarInt(t, conn, "PRAGMA user_version"); v != 1 {
		t.Errorf("version %d", v)
	}
	exec1(t, conn, insertRoute)

	if code, stdout, _ := ceryx(t, db...); code != 0 || stdout != "no migrations to apply\n" {
		t.Errorf("again: %d %q", code, stdout)
	}
	if _, stdout, _ := ceryx(t, append(db, "--list")...); stdout != "[X] 0001_initial\n" {
		t.Errorf("list: %q", stdout)
	}

	if code, _, stderr := ceryx(t, append(db, "--to", "0")...); code != exitUsage || !strings.Contains(stderr, "--yes") {
		t.Errorf("down without --yes: %d %q", code, stderr)
	}
	if code, stdout, stderr := ceryx(t, append(db, "--to", "0", "--yes")...); code != 0 || stdout != "reverted 0001_initial\n" {
		t.Errorf("down: %d %q %q", code, stdout, stderr)
	}
	if _, stdout, _ := ceryx(t, append(db, "--list", "-o", "json")...); compact(stdout) != `[{"version":1,"name":"initial","applied":false}]` {
		t.Errorf("list json: %q", stdout)
	}
	if code, stdout, _ := ceryx(t, append(db, "-o", "json")...); code != 0 || compact(stdout) != `{"from":0,"to":1,"applied":["0001_initial"],"reverted":[]}` {
		t.Errorf("up again: %d %q", code, stdout)
	}
	if n := scalarInt(t, conn, "SELECT count(*) FROM resource"); n != 0 {
		t.Errorf("%d rows survived --to 0", n)
	}
}

func TestDBMigrateExisting(t *testing.T) {
	path := dbPath(t)
	os.MkdirAll(filepath.Dir(path), 0o755)
	conn := sqlDB(t, path)
	exec1(t, conn, migrations[0].up) // what nginx creates today, unversioned
	exec1(t, conn, insertRoute)

	code, stdout, stderr := ceryx(t, "db", "migrate", "--db", path)
	if code != 0 || stdout != "no migrations to apply\n" || !strings.Contains(stderr, "marked existing schema as 0001_initial") {
		t.Errorf("%d %q %q", code, stdout, stderr)
	}
	if v := scalarInt(t, conn, "PRAGMA user_version"); v != 1 {
		t.Errorf("version %d", v)
	}
	if n := scalarInt(t, conn, "SELECT count(*) FROM resource"); n != 1 {
		t.Errorf("rows %d", n)
	}
}

func TestDBTooNew(t *testing.T) {
	path := dbPath(t)
	ceryx(t, "db", "migrate", "--db", path)
	exec1(t, sqlDB(t, path), "PRAGMA user_version = 99")
	for _, args := range [][]string{{"migrate"}, {"flush", "--yes"}} {
		code, _, stderr := ceryx(t, append(append([]string{"db"}, args...), "--db", path)...)
		if code != exitConflict || !strings.Contains(stderr, "database is at version 99, this ceryx supports up to 1") {
			t.Errorf("%v: %d %q", args, code, stderr)
		}
	}
}

func TestDBBackup(t *testing.T) {
	path := dbPath(t)
	ceryx(t, "db", "migrate", "--db", path)
	exec1(t, sqlDB(t, path), insertRoute)

	dest := filepath.Join(t.TempDir(), "b.sqlite")
	code, stdout, stderr := ceryx(t, "db", "backup", dest, "--db", path)
	if code != 0 || stdout != dest+"\n" {
		t.Fatalf("backup: %d %q %q", code, stdout, stderr)
	}
	if n := scalarInt(t, sqlDB(t, dest), "SELECT count(*) FROM resource"); n != 1 {
		t.Errorf("backup rows %d", n)
	}

	if code, _, stderr := ceryx(t, "db", "backup", dest, "--db", path); code != exitConflict {
		t.Errorf("existing: %d %q", code, stderr)
	}
	if code, stdout, _ := ceryx(t, "db", "backup", dest, "--db", path, "--force", "-o", "json"); code != 0 || !strings.Contains(stdout, `"version": 1`) || !strings.Contains(stdout, `"bytes": `) {
		t.Errorf("--force: %d %q", code, stdout)
	}

	code, stdout, _ = ceryx(t, "db", "backup", "-", "--db", path)
	if code != 0 || !strings.HasPrefix(stdout, "SQLite format 3\x00") {
		t.Errorf("stdout: %d %q", code, stdout[:min(len(stdout), 20)])
	}

	code, stdout, _ = ceryx(t, "db", "backup", "--db", path)
	if code != 0 || !strings.HasPrefix(stdout, filepath.Join(filepath.Dir(path), "backups", "db-")) {
		t.Errorf("default path: %d %q", code, stdout)
	}

	if code, _, _ := ceryx(t, "db", "backup", "--db", filepath.Join(t.TempDir(), "missing.sqlite")); code != exitNotFound {
		t.Errorf("missing db: %d", code)
	}
}

func TestDBRestore(t *testing.T) {
	path := dbPath(t)
	ceryx(t, "db", "migrate", "--db", path)
	exec1(t, sqlDB(t, path), insertRoute)
	backup := filepath.Join(t.TempDir(), "b.sqlite")
	ceryx(t, "db", "backup", backup, "--db", path)
	pid := filepath.Join(t.TempDir(), "nginx.pid")

	if code, _, _ := ceryx(t, "db", "flush", "--yes", "--db", path); code != 0 {
		t.Fatal("flush")
	}
	code, stdout, stderr := ceryx(t, "db", "restore", backup, "--db", path, "--pid-file", pid)
	if code != 0 || stdout != "restored "+path+" from "+backup+"\n" || !strings.Contains(stderr, "backed up current database to ") {
		t.Fatalf("restore: %d %q %q", code, stdout, stderr)
	}
	if n := scalarInt(t, sqlDB(t, path), "SELECT count(*) FROM resource"); n != 1 {
		t.Errorf("rows %d", n)
	}
	backups, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "db-*.sqlite"))
	if len(backups) != 1 {
		t.Fatalf("backups %v", backups)
	}
	if n := scalarInt(t, sqlDB(t, backups[0]), "SELECT count(*) FROM resource"); n != 0 {
		t.Errorf("pre-restore backup has %d rows, want the flushed 0", n)
	}

	corrupt := filepath.Join(t.TempDir(), "corrupt.sqlite")
	writeFile(t, corrupt, strings.Repeat("not a database ", 100), 0o644)
	if code, _, stderr := ceryx(t, "db", "restore", corrupt, "--db", path, "--pid-file", pid); code != exitInvalid {
		t.Errorf("corrupt: %d %q", code, stderr)
	}
	if code, _, _ := ceryx(t, "db", "restore", filepath.Join(t.TempDir(), "missing"), "--db", path, "--pid-file", pid); code != exitNotFound {
		t.Errorf("missing: %d", code)
	}

	// A live process in the PID file blocks the restore unless --force.
	writeFile(t, pid, strconv.Itoa(os.Getpid()), 0o644)
	if code, _, _ := ceryx(t, "db", "restore", backup, "--db", path, "--pid-file", pid); code != exitConflict {
		t.Errorf("running: %d", code)
	}
	code, _, stderr = ceryx(t, "db", "restore", backup, "--db", path, "--pid-file", pid, "--force")
	if code != 0 || !strings.Contains(stderr, "ceryx server reload") {
		t.Errorf("--force: %d %q", code, stderr)
	}
}

func TestDBFlush(t *testing.T) {
	path := dbPath(t)
	ceryx(t, "db", "migrate", "--db", path)
	conn := sqlDB(t, path)
	exec1(t, conn, insertRoute)

	if code, _, stderr := ceryx(t, "db", "flush", "--db", path); code != exitUsage || !strings.Contains(stderr, "--yes") {
		t.Errorf("no terminal: %d %q", code, stderr)
	}
	if n := scalarInt(t, conn, "SELECT count(*) FROM resource"); n != 1 {
		t.Errorf("flush without --yes deleted rows")
	}
	if code, stdout, _ := ceryx(t, "db", "flush", "--yes", "--db", path); code != 0 || stdout != "deleted 1 records\n" {
		t.Errorf("flush: %d %q", code, stdout)
	}
	if n := scalarInt(t, conn, "SELECT count(*) FROM resource"); n != 0 {
		t.Errorf("rows %d", n)
	}
	if v := scalarInt(t, conn, "PRAGMA user_version"); v != 1 {
		t.Errorf("version %d", v)
	}
}

func TestDBRedis(t *testing.T) {
	t.Setenv("CERYX_STORAGE_BACKEND", "redis")
	path := dbPath(t)
	for _, args := range [][]string{{"migrate"}, {"migrate", "--list"}, {"backup"}, {"backup", "-"}, {"restore", "x"}, {"flush", "--yes"}} {
		code, _, stderr := ceryx(t, append(append([]string{"db"}, args...), "--db", path)...)
		if code != exitConflict || stderr != "error: db commands support the sqlite backend only (CERYX_STORAGE_BACKEND=redis)\n" {
			t.Errorf("%v: %d %q", args, code, stderr)
		}
	}
}

func owner(t *testing.T, path string) (int, int) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid)
}

func TestDBOwnership(t *testing.T) {
	requireRoot(t)
	uid, gid, ok := wwwData()
	if !ok {
		t.Fatal("www-data user missing")
	}

	// A new directory goes to www-data, and the database follows its directory.
	path := dbPath(t)
	if code, _, stderr := ceryx(t, "db", "migrate", "--db", path); code != 0 {
		t.Fatal(stderr)
	}
	for _, p := range []string{filepath.Dir(path), path} {
		if u, g := owner(t, p); u != uid || g != gid {
			t.Errorf("%s owned by %d:%d, want www-data %d:%d", p, u, g, uid, gid)
		}
	}

	// Restore into a directory owned by someone else gives the file that owner.
	backup := filepath.Join(t.TempDir(), "b.sqlite")
	ceryx(t, "db", "backup", backup, "--db", path)
	dir := t.TempDir()
	if err := os.Chown(dir, 1234, 5678); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "db.sqlite")
	if code, _, stderr := ceryx(t, "db", "restore", backup, "--db", other, "--pid-file", filepath.Join(dir, "pid")); code != 0 {
		t.Fatal(stderr)
	}
	if u, g := owner(t, other); u != 1234 || g != 5678 {
		t.Errorf("restored file owned by %d:%d", u, g)
	}
}

// Sanity check that the test binary really runs as root under Docker.
func TestRootInDocker(t *testing.T) {
	if os.Getenv("CERYX_TEST_REQUIRE_ROOT") != "1" {
		t.Skip("outside the Docker test stage")
	}
	out, err := exec.Command("id", "-u").Output()
	if err != nil || !bytes.Equal(bytes.TrimSpace(out), []byte("0")) {
		t.Fatalf("id -u: %q %v", out, err)
	}
}
