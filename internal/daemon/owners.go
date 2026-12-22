// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"context"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// serviceUser is the account that the package creates for the service.
const serviceUser = "minecraft"

// account is who must own the files of the server.
type account struct {
	uid     int
	changed bool // the unit runs the service as another user than it should
}

// serviceAccount works out the account of a service with that uid and pid. systemd is
// SYSTEMD_EXEC_PID, which systemd sets to the PID of what it launches. Without it
// somebody runs the service by hand and chooses the account.
func serviceAccount(uid, pid int, systemd string, lookup func(name string) (uid int, ok bool)) account {
	if systemd == strconv.Itoa(pid) {
		if want, ok := lookup(serviceUser); ok && want != uid {
			return account{uid: want, changed: true}
		}
	}
	return account{uid: uid}
}

func lookupUID(name string) (int, bool) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, false
	}
	uid, err := strconv.Atoi(u.Uid)
	return uid, err == nil
}

// watchOwners looks for files of others in the server folder now and from time to
// time, because it is slow with a big world. After finding any it follows one of
// them, to notice soon that somebody has fixed it.
func (d *daemon) watchOwners() {
	d.background("owners", func() {
		for {
			addons := ""
			if _, l, err := d.installed(); err == nil {
				addons = l.AddonsDir()
			}
			n, example := countForeign(d.ops.base, d.p.ServerDir, addons, d.o.account.uid)
			if d.ops.base.Err() != nil {
				return
			}
			if d.foreign.Swap(n) != n && n > 0 {
				d.log.Print(i18n.New("en").M(d.foreignMessage(n)))
			}
			next := time.Now().Add(d.o.scanEvery)
			for time.Now().Before(next) && (n == 0 || isForeign(example, d.o.account.uid)) {
				wait := time.Until(next)
				if n > 0 {
					wait = min(wait, d.o.recheck)
				}
				select {
				case <-d.ops.base.Done():
					return
				case <-time.After(wait):
				}
			}
		}
	})
}

// countForeign returns how many files and folders in dir, and dir itself, do not
// belong to uid, and the last of them. It follows no links except dir. The
// lost+found of a disk mounted on dir is root's, and it is left out, as are the jars of root
// that the service can read in addons, the folder of mods or plugins, or that a change put aside.
func countForeign(ctx context.Context, dir, addons string, uid int) (n int64, last string) {
	return countForeignOf(ctx, dir, addons, uid, 0)
}

// countForeignOf is countForeign with root, who owns a lost+found and jars that are left out.
func countForeignOf(ctx context.Context, dir, addons string, uid, root int) (n int64, last string) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return 0, "" // there is no server yet
	}
	lost := filepath.Join(dir, "lost+found")
	filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if path == lost && e != nil && e.IsDir() && owner(path) == root {
			return fs.SkipDir
		}
		if e == nil || err != nil {
			return nil // a folder that cannot be read was already counted
		}
		if isForeign(path, uid) && !mayStay(dir, path, addons, root) {
			n, last = n+1, path
		}
		return nil
	})
	return n, last
}

// mayStay reports whether path, in the server folder dir, may belong to root: a jar of addons, or
// anything in the old files of a change, that the service can read. Nobody else may own them:
// they could rewrite what Minecraft runs.
func mayStay(dir, path, addons string, root int) bool {
	info, err := os.Lstat(path)
	if err != nil || owner(path) != root || unix.Access(path, unix.R_OK) != nil {
		return false
	}
	rel, _ := filepath.Rel(dir, path)
	parts := strings.Split(rel, string(filepath.Separator))
	jar := strings.HasSuffix(rel, ".jar") || strings.HasSuffix(rel, ".jar.disabled")
	if len(parts) == 2 && parts[0] == addons && jar && info.Mode().IsRegular() {
		return true
	}
	old, _ := filepath.Match(".mcsctl/change-*/old", filepath.Join(parts[:min(3, len(parts))]...))
	return old && (info.Mode().IsRegular() || info.IsDir())
}

// isForeign is false if there is nothing at path.
func isForeign(path string, uid int) bool {
	o := owner(path)
	return o >= 0 && o != uid
}

// owner is the account that owns path, or -1 if that is not known.
func owner(path string) int {
	info, err := os.Lstat(path)
	if err != nil {
		return -1
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// userName returns the name of an account, or its number if it has none.
func userName(uid int) string {
	id := strconv.Itoa(uid)
	if u, err := user.LookupId(id); err == nil {
		return u.Username
	}
	return id
}

func (d *daemon) foreignMessage(n int64) i18n.Message {
	name := userName(d.o.account.uid)
	owner := name
	if owner != strconv.Itoa(d.o.account.uid) {
		owner += ":" // and its group
	}
	dir := d.p.ServerDir
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		if !linkedByRoot(dir) { // Minecraft could have made it lead to files of the system
			return i18n.Message{Key: "daemon.foreign_link", Args: []string{dir, real, name}}
		}
		dir = real // chown -R does not follow a link
	}
	args := []string{name, shellQuote(owner), shellQuote(dir)}
	if n == 1 {
		return i18n.Message{Key: "daemon.foreign_file", Args: args}
	}
	return i18n.Message{Key: "daemon.foreign_files", Args: append([]string{strconv.FormatInt(n, 10)}, args...)}
}

// linkedByRoot reports whether each link on the way to path, if there are any, is root's.
func linkedByRoot(path string) bool {
	return route(path, func(step string, fi fs.FileInfo) error {
		if fi.Mode()&fs.ModeSymlink != 0 && owner(step) != 0 {
			return fs.ErrPermission
		}
		return nil
	}) == nil
}

// shellQuote writes s as a shell needs it, for the commands that people copy.
func shellQuote(s string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-:@+,", r)
	}
	if s != "" && strings.TrimFunc(s, plain) == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
