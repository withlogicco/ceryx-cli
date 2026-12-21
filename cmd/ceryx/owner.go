package main

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// nginx workers run as www-data, so files the CLI creates as root must stay writable
// by that user, as the image's entrypoint arranges.

// wwwData returns www-data's uid and gid, or ok false if the user doesn't exist.
func wwwData() (uid, gid int, ok bool) {
	u, err := user.Lookup("www-data")
	if err != nil {
		return 0, 0, false
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if g, err := user.LookupGroup("www-data"); err == nil {
		gid, err2 = strconv.Atoi(g.Gid)
	}
	return uid, gid, err1 == nil && err2 == nil
}

// prepareDir creates dir if it is missing. As root it chowns the directory to
// www-data:www-data when it was just created, or always with chownExisting.
func prepareDir(dir string, chownExisting bool) error {
	_, err := os.Stat(dir)
	created := errors.Is(err, os.ErrNotExist)
	if created {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if os.Geteuid() != 0 || !(created || chownExisting) {
		return nil
	}
	if uid, gid, ok := wwwData(); ok {
		return os.Chown(dir, uid, gid)
	}
	return nil
}

// matchDirOwner gives a database file and its -wal/-shm files the owner of their
// directory, when running as root.
func matchDirOwner(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	fi, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chown(p, int(st.Uid), int(st.Gid)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
