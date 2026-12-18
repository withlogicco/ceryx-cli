package main

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func dbCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "db",
		Short: "Migrate, back up, restore and flush the SQLite database",
		Long: `Migrate, back up, restore and flush the SQLite database at --db.

The db commands support the sqlite storage backend only.`,
		RunE: group,
	}
	cmd.PersistentFlags().StringVar(&c.db, "db", env("CERYX_SQLITE_PATH"), "SQLite database file (env CERYX_SQLITE_PATH)")

	var to int
	var list, yes bool
	migrate := &cobra.Command{
		Use:   "migrate",
		Short: "Create the database or apply pending schema migrations",
		Long: `Create the database if it is missing and apply every pending migration. It is safe
to run any number of times.

A database created by an earlier ceryx (version 0 with the resource table) is
marked as 0001_initial without running it.

--to N migrates up or down to version N; --to 0 removes the schema. Going down
asks for confirmation in a terminal, and needs --yes otherwise. Until ceryx stops
creating the schema itself, restarting nginx after --to 0 creates the table again.`,
		Args: nargs(0),
		RunE: c.sqliteOnly(func(cmd *cobra.Command, _ []string) error {
			if list {
				return c.migrateList()
			}
			target := latestVersion()
			if cmd.Flags().Changed("to") {
				if to < 0 || to > latestVersion() {
					return usageError{fmt.Errorf("--to must be between 0 and %d", latestVersion())}
				}
				target = to
			}
			res, err := c.migrate(target, yes)
			if err != nil {
				return err
			}
			return c.print(res, func(w io.Writer) error {
				if len(res.Applied) == 0 && len(res.Reverted) == 0 {
					fmt.Fprintln(w, "no migrations to apply")
				}
				for _, m := range res.Applied {
					fmt.Fprintln(w, "applied", m)
				}
				for _, m := range res.Reverted {
					fmt.Fprintln(w, "reverted", m)
				}
				return nil
			})
		}),
	}
	migrate.Flags().IntVar(&to, "to", 0, "migrate up or down to this version")
	migrate.Flags().BoolVar(&list, "list", false, "list migrations and whether they are applied; change nothing")
	migrate.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask before migrating down")

	var force bool
	backup := &cobra.Command{
		Use:   "backup [PATH]",
		Short: "Write a consistent copy of the database",
		Long: `Write a consistent copy of the database with VACUUM INTO, which is safe while
nginx is running. PATH defaults to <db dir>/backups/db-<UTC time>.sqlite; "-"
writes the backup to stdout.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usageError{fmt.Errorf("accepts at most 1 arg, received %d", len(args))}
			}
			return nil
		},
		RunE: c.sqliteOnly(func(_ *cobra.Command, args []string) error {
			dest := ""
			if len(args) == 1 {
				dest = args[0]
			}
			if dest == "-" {
				return c.backupToStdout()
			}
			res, err := c.backup(dest, force)
			if err != nil {
				return err
			}
			return c.print(res, func(w io.Writer) error {
				_, err := fmt.Fprintln(w, res.Path)
				return err
			})
		}),
	}
	backup.Flags().BoolVarP(&force, "force", "f", false, "overwrite an existing file")

	var forceRestore bool
	restore := &cobra.Command{
		Use:   "restore PATH",
		Short: "Replace the database with a backup",
		Long: `Replace the database with a backup, after checking the backup's integrity and
backing up the current database to <db dir>/backups. Pending migrations are then
applied.

Refuses to run while the server is running unless --force is given. A running
nginx keeps reading the replaced database until it reloads, so run
'ceryx server reload' afterwards.`,
		Args: nargs(1),
		RunE: c.sqliteOnly(func(_ *cobra.Command, args []string) error {
			res, err := c.restore(args[0], forceRestore)
			if err != nil {
				return err
			}
			return c.print(res, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "restored %s from %s\n", res.Path, res.From)
				return err
			})
		}),
	}
	restore.Flags().BoolVarP(&forceRestore, "force", "f", false, "restore even while the server is running")
	c.pidFileFlag(restore.Flags())

	var yesFlush bool
	flush := &cobra.Command{
		Use:   "flush",
		Short: "Delete every route and certificate",
		Long: `Delete every route and certificate. The schema stays. There is no automatic
backup: run 'ceryx db backup' first.

Asks for confirmation in a terminal, and needs --yes otherwise. A running server
keeps cached route settings for up to about 5 seconds; 'ceryx server reload'
clears them at once.`,
		Args: nargs(0),
		RunE: c.sqliteOnly(func(*cobra.Command, []string) error {
			n, err := c.flush(yesFlush)
			if err != nil {
				return err
			}
			return c.print(map[string]int64{"deleted": n}, func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "deleted %d records\n", n)
				return err
			})
		}),
	}
	flush.Flags().BoolVarP(&yesFlush, "yes", "y", false, "don't ask for confirmation")

	cmd.AddCommand(migrate, backup, restore, flush)
	return cmd
}

func (c *cli) pidFileFlag(f *pflag.FlagSet) {
	f.StringVar(&c.pidFile, "pid-file", env("CERYX_PID_FILE"), "nginx PID file (env CERYX_PID_FILE)")
}

// sqliteOnly wraps a db command so it refuses to run on the redis backend.
func (c *cli) sqliteOnly(run func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if env("CERYX_STORAGE_BACKEND") == "redis" {
			return exitErr{exitConflict, errors.New("db commands support the sqlite backend only (CERYX_STORAGE_BACKEND=redis)")}
		}
		return run(cmd, args)
	}
}

// confirm asks the user to type word to go ahead with action. Without a terminal
// it fails with a usage error; callers skip it when --yes is given.
func (c *cli) confirm(word, action string) error {
	if !stdinIsTerminal() {
		return usageError{fmt.Errorf("refusing to %s without --yes (no terminal)", action)}
	}
	fmt.Fprintf(c.stderr, "type %q to %s: ", word, action)
	line, _ := bufio.NewReader(c.stdin).ReadString('\n')
	if strings.TrimSpace(line) != word {
		return exitErr{exitError, errors.New("aborted")}
	}
	return nil
}

func (c *cli) progress(format string, a ...any) { fmt.Fprintf(c.stderr, format+"\n", a...) }

type migrateResult struct {
	From     int      `json:"from"`
	To       int      `json:"to"`
	Applied  []string `json:"applied"`
	Reverted []string `json:"reverted"`
}

// migrate creates the database if needed and moves it to target.
func (c *cli) migrate(target int, yes bool) (*migrateResult, error) {
	_, statErr := os.Stat(c.db)
	created := errors.Is(statErr, fs.ErrNotExist)
	if created {
		if err := prepareDir(filepath.Dir(c.db), false); err != nil {
			return nil, err
		}
	}
	db, err := openDB(c.db, true, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		db.Close()
		matchDirOwner(c.db)
	}()
	return c.migrateDB(db, target, yes)
}

func (c *cli) migrateDB(db *sql.DB, target int, yes bool) (*migrateResult, error) {
	v, unversioned, err := schemaVersion(db)
	if err != nil {
		return nil, err
	}
	if v > latestVersion() {
		return nil, errTooNew(v)
	}
	if target < v && !yes {
		if err := c.confirm("yes", fmt.Sprintf("migrate %s down from version %d to %d, deleting data", c.db, v, target)); err != nil {
			return nil, err
		}
	}
	if unversioned {
		if err := markInitial(db); err != nil {
			return nil, err
		}
		c.progress("marked existing schema as %s", migrations[0])
	}
	res := &migrateResult{From: v, To: target, Applied: []string{}, Reverted: []string{}}
	for _, m := range migrations {
		if m.Version > v && m.Version <= target {
			if err := applyMigration(db, m, true); err != nil {
				return nil, err
			}
			res.Applied = append(res.Applied, m.String())
		}
	}
	for i := len(migrations) - 1; i >= 0; i-- {
		if m := migrations[i]; m.Version <= v && m.Version > target {
			if err := applyMigration(db, m, false); err != nil {
				return nil, err
			}
			res.Reverted = append(res.Reverted, m.String())
		}
	}
	return res, nil
}

type migrationStatus struct {
	migration
	Applied bool `json:"applied"`
}

func (c *cli) migrateList() error {
	v := 0
	if _, err := os.Stat(c.db); err == nil {
		db, err := openDB(c.db, false, true)
		if err != nil {
			return err
		}
		v, _, err = schemaVersion(db)
		db.Close()
		if err != nil {
			return err
		}
	}
	list := make([]migrationStatus, len(migrations))
	for i, m := range migrations {
		list[i] = migrationStatus{m, m.Version <= v}
	}
	return c.print(list, func(w io.Writer) error {
		for _, m := range list {
			mark := " "
			if m.Applied {
				mark = "X"
			}
			fmt.Fprintf(w, "[%s] %s\n", mark, m.migration)
		}
		return nil
	})
}

type backupResult struct {
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	Version int    `json:"version"`
}

// defaultBackupPath is <db dir>/backups/db-<UTC time>.sqlite, with a -N suffix if
// a backup was already taken in the same second.
func defaultBackupPath(db string) string {
	base := filepath.Join(filepath.Dir(db), "backups", "db-"+time.Now().UTC().Format("20060102T150405Z"))
	path := base + ".sqlite"
	for i := 1; ; i++ {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return path
		}
		path = fmt.Sprintf("%s-%d.sqlite", base, i)
	}
}

// backup writes a copy of the database to dest, or to the default path if dest is "".
func (c *cli) backup(dest string, force bool) (*backupResult, error) {
	db, err := openDB(c.db, false, false)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if dest == "" {
		dest = defaultBackupPath(c.db)
	}
	if _, err := os.Stat(dest); err == nil {
		if !force {
			return nil, exitErr{exitConflict, fmt.Errorf("%s already exists; pass --force to overwrite", dest)}
		}
		if err := os.Remove(dest); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	if err := vacuumInto(db, dest); err != nil {
		return nil, fmt.Errorf("back up to %s: %w", dest, err)
	}
	v, err := userVersion(db)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(dest)
	if err != nil {
		return nil, err
	}
	return &backupResult{Path: dest, Bytes: fi.Size(), Version: v}, nil
}

func (c *cli) backupToStdout() error {
	dir, err := os.MkdirTemp("", "ceryx-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	res, err := c.backup(filepath.Join(dir, "db.sqlite"), false)
	if err != nil {
		return err
	}
	f, err := os.Open(res.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(c.stdout, f)
	return err
}

type restoreResult struct {
	Path    string `json:"path"`
	From    string `json:"from"`
	Backup  string `json:"backup,omitempty"`
	Version int    `json:"version"`
}

func (c *cli) restore(src string, force bool) (*restoreResult, error) {
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		return nil, exitErr{exitNotFound, fmt.Errorf("backup %s not found", src)}
	}
	if err := checkBackup(src); err != nil {
		return nil, err
	}

	ps, err := readPIDFile(c.pidFile)
	if err != nil {
		return nil, err
	}
	if ps.running && !force {
		return nil, exitErr{exitConflict, fmt.Errorf("the server is running (pid %d); stop it first or pass --force", ps.pid)}
	}

	res := &restoreResult{Path: c.db, From: src}
	if _, err := os.Stat(c.db); err == nil {
		b, err := c.backup("", false)
		if err != nil {
			return nil, fmt.Errorf("back up current database: %w", err)
		}
		res.Backup = b.Path
		c.progress("backed up current database to %s", b.Path)
	} else if err := prepareDir(filepath.Dir(c.db), false); err != nil {
		return nil, err
	}

	if err := replaceDB(src, c.db); err != nil {
		return nil, err
	}
	m, err := c.migrate(latestVersion(), false)
	if err != nil {
		return nil, err
	}
	res.Version = m.To
	if ps.running {
		c.progress("run 'ceryx server reload' so nginx reopens the database and clears cached routes")
	}
	return res, nil
}

// checkBackup verifies a backup's integrity and that this CLI understands its schema.
func checkBackup(src string) error {
	db, err := openDB(src, false, true)
	if err != nil {
		return exitErr{exitInvalid, fmt.Errorf("backup %s: %w", src, err)}
	}
	defer db.Close()
	if err := integrityCheck(db); err != nil {
		return exitErr{exitInvalid, fmt.Errorf("backup %s failed the integrity check: %w", src, err)}
	}
	v, _, err := schemaVersion(db)
	if err != nil {
		return exitErr{exitInvalid, fmt.Errorf("backup %s: %w", src, err)}
	}
	if v > latestVersion() {
		return errTooNew(v)
	}
	return nil
}

// replaceDB copies src next to dst, drops dst's old -wal/-shm files and renames the
// copy over dst.
func replaceDB(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	for _, p := range []string{dst + "-wal", dst + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	return matchDirOwner(dst)
}

func (c *cli) flush(yes bool) (int64, error) {
	db, err := openDB(c.db, false, false)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	v, _, err := schemaVersion(db)
	if err != nil {
		return 0, err
	}
	if v > latestVersion() {
		return 0, errTooNew(v)
	}
	if !yes {
		if err := c.confirm("flush", "delete all routes and certificates"); err != nil {
			return 0, err
		}
	}
	return flushResources(db)
}
