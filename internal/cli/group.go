// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	groupName = "minecraft"
	// sgVar marks a process that was already relaunched.
	sgVar = "MCSCTL_SG"
)

// minecraftGroup is the usual app.group.
func minecraftGroup() (listed, active bool) {
	g, err := user.LookupGroup(groupName)
	if err != nil {
		return false, false
	}
	u, err := user.Current()
	if err != nil {
		return false, false
	}
	ids, err := u.GroupIds()
	if err != nil {
		return false, false
	}
	mine, err := os.Getgroups()
	if err != nil {
		return false, false
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return false, false
	}
	return slices.Contains(ids, g.Gid), slices.Contains(append(mine, os.Getegid()), gid)
}

// canRelaunch reports whether relaunch may help, and the program that it uses.
func (a *app) canRelaunch() (sg string, ok bool) {
	if os.Getenv(sgVar) != "" {
		return "", false
	}
	if listed, active := a.group(); !listed || active {
		return "", false
	}
	sg, err := exec.LookPath("sg")
	return sg, err == nil
}

// relaunch replaces this process with the same command in the minecraft group,
// for who has joined it but has not logged in again since. It returns if that
// would not help or cannot be done.
func (a *app) relaunch(args []string) {
	sg, ok := a.canRelaunch()
	if !ok {
		return
	}
	self, err := os.Executable()
	if err != nil {
		return
	}
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, sgVar+"=") })
	command := "exec " + quote(append([]string{self}, args...))
	syscall.Exec(sg, []string{"sg", groupName, "-c", command}, append(env, sgVar+"=1"))
}

// quote joins args in a way that sh splits again into the same ones.
func quote(args []string) string {
	quoted := make([]string, len(args))
	for i, s := range args {
		quoted[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}
