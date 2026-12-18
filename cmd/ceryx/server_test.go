package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// spawnHelper lets the fake nginx daemonize. A POSIX shell starts background jobs
// with SIGQUIT ignored, and a non-interactive shell can't trap a signal ignored on
// entry, so "&" would make the fake deaf to "server stop". Started from Go instead,
// the child gets default signal handling. TestMain calls it.
func spawnHelper() {
	if os.Getenv("CERYX_TEST_SPAWN") != "1" {
		return
	}
	os.Unsetenv("CERYX_TEST_SPAWN")
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// fakeServerNginx behaves like nginx for the server commands:
//   - -t exits $FAKE_NGINX_TEST_EXIT (default 0);
//   - without "daemon off;" it forks into the background, like nginx with the ceryx
//     config;
//   - it writes its PID to $FAKE_NGINX_PID, exits on QUIT or TERM and logs HUP to
//     $FAKE_NGINX_LOG.
const fakeServerNginx = `#!/bin/sh
daemon=1
for a; do
	case "$a" in
	-t) echo "fake nginx -t" >&2; exit "${FAKE_NGINX_TEST_EXIT:-0}" ;;
	"daemon off;") daemon=0 ;;
	esac
done
if [ "$daemon" = 1 ]; then
	CERYX_TEST_SPAWN=1 "$CERYX_TEST_BIN" "$0" "$@" -g "daemon off;" </dev/null >/dev/null 2>&1
	exit 0
fi
echo $$ > "$FAKE_NGINX_PID"
trap 'exit 0' QUIT TERM
trap 'echo HUP >> "$FAKE_NGINX_LOG"' HUP
while :; do sleep 0.05; done
`

type serverEnv struct {
	pidFile, log, root string
	args               []string // flags every server command gets
	startArgs          []string // and start and restart get these too
}

func newServerEnv(t *testing.T) *serverEnv {
	dir := t.TempDir()
	e := &serverEnv{
		pidFile: filepath.Join(dir, "nginx.pid"),
		log:     filepath.Join(dir, "hup.log"),
		root:    filepath.Join(dir, "etc"),
	}
	nginx := filepath.Join(dir, "nginx")
	writeFile(t, nginx, fakeServerNginx, 0o755)
	tmpl := filepath.Join(dir, "templates")
	writeFile(t, filepath.Join(tmpl, "nginx", "nginx.conf"), "user www-data www-data;\npid "+e.pidFile+";\nerror_log {{ .Env.CERYX_LOG_LEVEL }};\n", 0o644)

	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CERYX_TEST_BIN", bin)
	t.Setenv("FAKE_NGINX_PID", e.pidFile)
	t.Setenv("FAKE_NGINX_LOG", e.log)
	t.Setenv("CERYX_AUTO_SSL_DIR", filepath.Join(dir, "auto-ssl"))
	e.args = []string{"--pid-file", e.pidFile, "--nginx", nginx}
	t.Cleanup(func() {
		if ps, _ := readPIDFile(e.pidFile); ps.running {
			syscall.Kill(ps.pid, syscall.SIGKILL)
		}
	})
	e.startArgs = []string{"--templates-dir", tmpl, "--config-root", e.root, "--db", filepath.Join(dir, "data", "db.sqlite")}
	return e
}

func (e *serverEnv) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	full := append([]string{"server"}, args...)
	full = append(full, e.args...)
	if args[0] == "start" || args[0] == "restart" {
		full = append(full, e.startArgs...)
	}
	return ceryx(t, full...)
}

func (e *serverEnv) pid(t *testing.T) int {
	t.Helper()
	ps, err := readPIDFile(e.pidFile)
	if err != nil || !ps.running {
		t.Fatalf("not running: %+v %v", ps, err)
	}
	return ps.pid
}

func hups(e *serverEnv) int {
	b, _ := os.ReadFile(e.log)
	return strings.Count(string(b), "HUP")
}

// eventually polls cond for up to 2 seconds; signal handling is asynchronous.
func eventually(cond func() bool) bool {
	for i := 0; i < 40; i++ {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func TestServer(t *testing.T) {
	e := newServerEnv(t)

	if code, stdout, _ := e.run(t, "status"); code != exitNotFound || stdout != "not running\n" {
		t.Errorf("status before start: %d %q", code, stdout)
	}

	code, stdout, stderr := e.run(t, "start", "--detach")
	if code != 0 || !strings.HasPrefix(stdout, "started (pid ") {
		t.Fatalf("start: %d %q %q", code, stdout, stderr)
	}
	pid := e.pid(t)
	if !strings.Contains(stderr, "applied 0001_initial") {
		t.Errorf("start did not migrate: %q", stderr)
	}
	if conf := readText(t, filepath.Join(e.root, "nginx", "nginx.conf")); !strings.Contains(conf, "error_log info;") {
		t.Errorf("start did not render: %q", conf)
	}

	code, stdout, _ = e.run(t, "status")
	if code != 0 || stdout != "running (pid "+strconv.Itoa(pid)+")\n" {
		t.Errorf("status: %d %q", code, stdout)
	}
	if _, stdout, _ := e.run(t, "status", "-o", "json"); compact(stdout) != `{"running":true,"pid":`+strconv.Itoa(pid)+`,"pid_file":"`+e.pidFile+`"}` {
		t.Errorf("status json: %q", stdout)
	}
	if code, _, stderr := e.run(t, "start", "--detach"); code != exitConflict {
		t.Errorf("start again: %d %q", code, stderr)
	}

	if code, stdout, stderr := e.run(t, "reload"); code != 0 || stdout != "reloaded (pid "+strconv.Itoa(pid)+")\n" {
		t.Errorf("reload: %d %q %q", code, stdout, stderr)
	}
	if !eventually(func() bool { return hups(e) == 1 }) {
		t.Errorf("HUPs: %d", hups(e))
	}

	t.Setenv("FAKE_NGINX_TEST_EXIT", "1")
	if code, _, stderr := e.run(t, "reload"); code != exitInvalid || !strings.Contains(stderr, "fake nginx -t") {
		t.Errorf("reload with failing -t: %d %q", code, stderr)
	}
	time.Sleep(200 * time.Millisecond)
	if hups(e) != 1 {
		t.Errorf("failed reload sent HUP")
	}
	os.Unsetenv("FAKE_NGINX_TEST_EXIT")

	if code, stdout, stderr := e.run(t, "stop"); code != 0 || stdout != "stopped (pid "+strconv.Itoa(pid)+")\n" {
		t.Fatalf("stop: %d %q %q", code, stdout, stderr)
	}
	if alive(pid) {
		t.Error("still alive after stop")
	}
	// The fake leaves its PID file behind, as a crashed nginx would.
	if code, stdout, _ := e.run(t, "status"); code != exitNotFound || stdout != "not running (stale pid file "+e.pidFile+")\n" {
		t.Errorf("status after stop: %d %q", code, stdout)
	}
	if code, _, _ := e.run(t, "stop"); code != exitNotFound {
		t.Errorf("stop when stopped: %d", code)
	}
	if code, _, _ := e.run(t, "reload"); code != exitNotFound {
		t.Errorf("reload when stopped: %d", code)
	}
}

func TestServerKillAndRestart(t *testing.T) {
	e := newServerEnv(t)

	// restart starts a stopped server.
	if code, stdout, stderr := e.run(t, "restart"); code != 0 || !strings.HasPrefix(stdout, "started (pid ") {
		t.Fatalf("restart stopped: %d %q %q", code, stdout, stderr)
	}
	first := e.pid(t)
	if code, _, stderr := e.run(t, "restart", "--no-db-migrate"); code != 0 {
		t.Fatalf("restart: %d %q", code, stderr)
	}
	second := e.pid(t)
	if second == first || alive(first) {
		t.Errorf("restart kept pid %d (now %d)", first, second)
	}

	if code, _, _ := e.run(t, "kill", "--signal", "nope"); code != exitUsage {
		t.Errorf("bad signal: %d", code)
	}
	if code, stdout, stderr := e.run(t, "kill", "--signal", "KILL"); code != 0 || !strings.HasPrefix(stdout, "killed (pid ") {
		t.Fatalf("kill: %d %q %q", code, stdout, stderr)
	}
	if alive(second) {
		t.Error("alive after kill")
	}
	if code, _, _ := e.run(t, "kill"); code != exitNotFound {
		t.Errorf("kill when stopped: %d", code)
	}
}

func TestServerStalePIDFile(t *testing.T) {
	e := newServerEnv(t)
	// A PID that no longer exists: a short-lived child we have reaped.
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, e.pidFile, strconv.Itoa(cmd.Process.Pid)+"\n", 0o644)
	if code, stdout, _ := e.run(t, "status"); code != exitNotFound || !strings.Contains(stdout, "stale pid file") {
		t.Errorf("status: %d %q", code, stdout)
	}
	// start goes ahead despite the stale file.
	if code, _, stderr := e.run(t, "start", "--detach"); code != 0 {
		t.Errorf("start over stale pid file: %d %q", code, stderr)
	}
}

func TestServerPIDDirectiveMismatch(t *testing.T) {
	e := newServerEnv(t)
	other := filepath.Join(t.TempDir(), "other.pid")
	code, _, stderr := ceryx(t, append([]string{"server", "start", "--detach", "--pid-file", other, "--nginx", e.args[3]}, e.startArgs...)...)
	if code != exitUsage || !strings.Contains(stderr, "the PID path is set by the ceryx config") {
		t.Errorf("%d %q", code, stderr)
	}
	if _, err := os.Stat(e.pidFile); err == nil {
		t.Error("nginx started anyway")
	}
}

func TestServerRedisSkipsMigrate(t *testing.T) {
	t.Setenv("CERYX_STORAGE_BACKEND", "redis")
	e := newServerEnv(t)
	code, _, stderr := e.run(t, "start", "--detach")
	if code != 0 || !strings.Contains(stderr, "skipping db migrate (redis backend)") {
		t.Errorf("%d %q", code, stderr)
	}
}

func TestServerStartPreparesDirs(t *testing.T) {
	requireRoot(t)
	e := newServerEnv(t)
	uid, gid, _ := wwwData()
	sslDir := os.Getenv("CERYX_AUTO_SSL_DIR")
	if err := os.MkdirAll(sslDir, 0o755); err != nil { // existing dirs are chowned too
		t.Fatal(err)
	}
	if code, _, stderr := e.run(t, "start", "--detach"); code != 0 {
		t.Fatalf("%d %q", code, stderr)
	}
	for _, dir := range []string{sslDir, filepath.Dir(e.startArgs[5])} {
		if u, g := owner(t, dir); u != uid || g != gid {
			t.Errorf("%s owned by %d:%d", dir, u, g)
		}
	}
}
