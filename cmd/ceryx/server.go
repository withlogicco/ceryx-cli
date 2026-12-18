package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type startOptions struct {
	noConfigRender, noDBMigrate, detach bool
}

func serverCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Start, stop, reload and check the nginx server",
		Long: `Start, stop, reload and check the Ceryx nginx server through its PID file.

Starting nginx needs root, as in the container.`,
		RunE: group,
	}
	c.pidFileFlag(cmd.PersistentFlags())
	c.nginxFlag(cmd.PersistentFlags())

	var opts startOptions
	start := &cobra.Command{
		Use:   "start",
		Short: "Render the config, migrate the database and start nginx",
		Long: `Start the server, replacing the ceryx image's entrypoint:

  1. fail with exit 4 if the server is already running
  2. render the config, as 'ceryx config render' (skip with --no-config-render)
  3. migrate the database, as 'ceryx db migrate' (skip with --no-db-migrate;
     skipped on the redis backend)
  4. create the database and auto-SSL directories, owned by www-data
  5. set CERYX_LOG_LEVEL from CERYX_DEBUG
  6. start nginx

In the foreground (the default) the CLI process is replaced by nginx, so in a
container nginx is PID 1 and receives signals directly. --detach lets nginx fork
into the background and waits for its PID file.

The PID file path is set by the ceryx nginx.conf ("pid /run/nginx.pid;"); start
exits 2 if --pid-file doesn't match it.`,
		Args: nargs(0),
		RunE: func(*cobra.Command, []string) error { return c.start(opts) },
	}
	startFlags(c, start.Flags(), &opts)

	status := &cobra.Command{
		Use:   "status",
		Short: "Show whether the server is running (exit 3 if not)",
		Args:  nargs(0),
		RunE:  func(*cobra.Command, []string) error { return c.status() },
	}

	var stopTimeout time.Duration
	stop := &cobra.Command{
		Use:   "stop",
		Short: "Stop the server gracefully (SIGQUIT) and wait for it to exit",
		Long: `Send SIGQUIT, nginx's graceful shutdown, and wait until the process exits. On
timeout it exits 1 without escalating; use 'ceryx server kill' then.`,
		Args: nargs(0),
		RunE: func(*cobra.Command, []string) error {
			pid, err := c.stop(stopTimeout)
			if err != nil {
				return err
			}
			return c.printStatus(false, pid, "stopped (pid %d)\n")
		},
	}
	stop.Flags().DurationVar(&stopTimeout, "timeout", 30*time.Second, "how long to wait for nginx to exit")

	var killSignal string
	var killTimeout time.Duration
	kill := &cobra.Command{
		Use:   "kill",
		Short: "Stop the server fast (SIGTERM by default) and wait for it to exit",
		Args:  nargs(0),
		RunE: func(*cobra.Command, []string) error {
			sig, err := parseSignal(killSignal)
			if err != nil {
				return err
			}
			pid, err := c.signalAndWait(sig, killTimeout, "ceryx server kill --signal KILL")
			if err != nil {
				return err
			}
			return c.printStatus(false, pid, "killed (pid %d)\n")
		},
	}
	kill.Flags().StringVar(&killSignal, "signal", "TERM", "signal to send, e.g. TERM, QUIT or KILL")
	kill.Flags().DurationVar(&killTimeout, "timeout", 10*time.Second, "how long to wait for nginx to exit")

	var renderFirst bool
	reload := &cobra.Command{
		Use:   "reload",
		Short: "Check the config with nginx -t and reload it (SIGHUP)",
		Long: `Check the config with nginx -t and send SIGHUP. With --config-render the config is
rendered first, as 'ceryx config render', and rolled back if the check fails. A
failed check exits 6 and sends no signal.`,
		Args: nargs(0),
		RunE: func(*cobra.Command, []string) error { return c.reload(renderFirst) },
	}
	reload.Flags().BoolVar(&renderFirst, "config-render", false, "render the config first")
	c.renderFlags(reload.Flags())

	var restartTimeout time.Duration
	restart := &cobra.Command{
		Use:   "restart",
		Short: "Stop the server and start it again in the background",
		Long: `Run 'ceryx server stop', then 'ceryx server start --detach' with the same flags.
It always detaches: restarting the server that is PID 1 in a container ends the
container.`,
		Args: nargs(0),
		RunE: func(*cobra.Command, []string) error {
			if _, err := c.stop(restartTimeout); err != nil && exitCode(err) != exitNotFound {
				return err
			}
			opts.detach = true
			return c.start(opts)
		},
	}
	startFlags(c, restart.Flags(), &opts)
	restart.Flags().MarkHidden("detach")
	restart.Flags().DurationVar(&restartTimeout, "timeout", 30*time.Second, "how long to wait for nginx to stop")

	cmd.AddCommand(start, status, stop, kill, reload, restart)
	return cmd
}

func startFlags(c *cli, f *pflag.FlagSet, opts *startOptions) {
	f.BoolVar(&opts.noConfigRender, "no-config-render", false, "don't render the config first")
	f.BoolVar(&opts.noDBMigrate, "no-db-migrate", false, "don't migrate the database first")
	f.BoolVarP(&opts.detach, "detach", "d", false, "run nginx in the background")
	c.renderFlags(f)
	f.StringVar(&c.db, "db", env("CERYX_SQLITE_PATH"), "SQLite database file (env CERYX_SQLITE_PATH)")
}

type serverStatus struct {
	Running bool   `json:"running"`
	PID     int    `json:"pid,omitempty"`
	PIDFile string `json:"pid_file"`
}

func (c *cli) printStatus(running bool, pid int, text string) error {
	return c.print(serverStatus{running, pid, c.pidFile}, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, text, pid)
		return err
	})
}

var errNotRunning = exitErr{exitNotFound, errors.New("not running")}

// running returns the server's PID, or errNotRunning.
func (c *cli) running() (int, error) {
	ps, err := readPIDFile(c.pidFile)
	if err != nil {
		return 0, err
	}
	if !ps.running {
		return 0, errNotRunning
	}
	return ps.pid, nil
}

func (c *cli) status() error {
	ps, err := readPIDFile(c.pidFile)
	if err != nil {
		return err
	}
	if ps.running {
		return c.printStatus(true, ps.pid, "running (pid %d)\n")
	}
	text := "not running\n"
	if ps.stale {
		text = "not running (stale pid file " + c.pidFile + ")\n"
	}
	if err := c.print(serverStatus{PIDFile: c.pidFile}, func(w io.Writer) error {
		_, err := io.WriteString(w, text)
		return err
	}); err != nil {
		return err
	}
	return quietErr{errNotRunning} // the status line above already says so
}

func (c *cli) stop(timeout time.Duration) (int, error) {
	return c.signalAndWait(syscall.SIGQUIT, timeout, "ceryx server kill")
}

// signalAndWait sends sig to the server and waits for it to exit.
func (c *cli) signalAndWait(sig syscall.Signal, timeout time.Duration, hint string) (int, error) {
	pid, err := c.running()
	if err != nil {
		return 0, err
	}
	if err := syscall.Kill(pid, sig); err != nil {
		return 0, fmt.Errorf("signal pid %d: %w", pid, err)
	}
	deadline := time.Now().Add(timeout)
	for alive(pid) {
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("still running after %s; use '%s'", timeout, hint)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return pid, nil
}

var signals = map[string]syscall.Signal{
	"HUP": syscall.SIGHUP, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT, "KILL": syscall.SIGKILL,
	"TERM": syscall.SIGTERM, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2, "WINCH": syscall.SIGWINCH,
}

// parseSignal accepts names with or without SIG, in any case.
func parseSignal(name string) (syscall.Signal, error) {
	if sig, ok := signals[strings.TrimPrefix(strings.ToUpper(name), "SIG")]; ok {
		return sig, nil
	}
	return 0, usageError{fmt.Errorf("unknown signal %q", name)}
}

func (c *cli) nginxPath() (string, error) {
	path, err := exec.LookPath(c.nginx)
	if err != nil {
		return "", exitErr{exitNotFound, fmt.Errorf("nginx binary %s not found", c.nginx)}
	}
	return path, nil
}

func (c *cli) reload(render bool) error {
	pid, err := c.running()
	if err != nil {
		return err
	}
	if render {
		if _, err := c.renderConfig(false, false); err != nil {
			return err
		}
	}
	nginx, err := c.nginxPath()
	if err != nil {
		return err
	}
	if out, err := c.nginxTest(nginx); err != nil {
		return exitErr{exitInvalid, fmt.Errorf("nginx -t failed; not reloading:\n%s", strings.TrimSpace(string(out)))}
	}
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		return fmt.Errorf("signal pid %d: %w", pid, err)
	}
	return c.printStatus(true, pid, "reloaded (pid %d)\n")
}

var pidDirective = regexp.MustCompile(`(?m)^\s*pid\s+([^;\s]+)\s*;`)

// checkPIDDirective makes sure nginx.conf writes its PID where --pid-file looks.
// The ceryx config hard-codes the path, and nginx refuses a second pid directive
// from -g, so the CLI can't override it.
func (c *cli) checkPIDDirective() error {
	conf, err := os.ReadFile(c.nginxConf())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	m := pidDirective.FindSubmatch(conf)
	if m == nil || filepath.Clean(string(m[1])) == filepath.Clean(c.pidFile) {
		return nil
	}
	return usageError{fmt.Errorf("%s sets pid %s, but --pid-file is %s; the PID path is set by the ceryx config, so set --pid-file (or CERYX_PID_FILE) to %s",
		c.nginxConf(), m[1], c.pidFile, m[1])}
}

func (c *cli) start(opts startOptions) error {
	if ps, err := readPIDFile(c.pidFile); err != nil {
		return err
	} else if ps.running {
		return exitErr{exitConflict, fmt.Errorf("already running (pid %d)", ps.pid)}
	}
	nginx, err := c.nginxPath()
	if err != nil {
		return err
	}
	if !opts.noConfigRender {
		res, err := c.renderConfig(false, false)
		if err != nil {
			return err
		}
		c.progress("rendered %d config files", len(res.Files))
	}
	if err := c.checkPIDDirective(); err != nil {
		return err
	}
	sqlite := env("CERYX_STORAGE_BACKEND") != "redis"
	if !opts.noDBMigrate {
		if !sqlite {
			c.progress("skipping db migrate (redis backend)")
		} else {
			res, err := c.migrate(latestVersion(), false)
			if err != nil {
				return err
			}
			for _, m := range res.Applied {
				c.progress("applied %s", m)
			}
		}
	}
	dirs := []string{env("CERYX_AUTO_SSL_DIR")}
	if sqlite {
		dirs = append(dirs, filepath.Dir(c.db))
	}
	for _, dir := range dirs {
		if err := prepareDir(dir, true); err != nil {
			return err
		}
	}
	os.Setenv("CERYX_LOG_LEVEL", logLevel())

	args := []string{"-c", c.nginxConf()}
	if !opts.detach {
		// Replace the CLI with nginx, so it is PID 1 in a container.
		return syscall.Exec(nginx, append([]string{"nginx"}, append(args, "-g", "daemon off;")...), os.Environ())
	}
	return c.startDetached(nginx, args)
}

// startDetached runs nginx, which forks into the background because the ceryx
// config doesn't set daemon, and waits up to 10 seconds for its PID file.
func (c *cli) startDetached(nginx string, args []string) error {
	// Output goes to a file, not a pipe: the daemon may keep stderr open, and
	// waiting on a pipe would then block until nginx exits.
	out, err := os.CreateTemp("", "ceryx-nginx-")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	cmd := exec.Command(nginx, args...)
	cmd.Stdout, cmd.Stderr = out, out
	runErr := cmd.Run()

	deadline := time.Now().Add(10 * time.Second)
	for runErr == nil && time.Now().Before(deadline) {
		if ps, _ := readPIDFile(c.pidFile); ps.running {
			return c.printStatus(true, ps.pid, "started (pid %d)\n")
		}
		time.Sleep(50 * time.Millisecond)
	}
	output, _ := os.ReadFile(out.Name())
	msg := "nginx did not start within 10s"
	if runErr != nil {
		msg = "nginx failed to start: " + runErr.Error()
	}
	return fmt.Errorf("%s:\n%s", msg, strings.TrimSpace(string(output)))
}
