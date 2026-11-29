//go:build darwin

package runner

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"syscall"
	"time"
)

func inspect(pid int) (identity, error) {
	k, e := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if e != nil {
		return identity{}, e
	}
	if k.Proc.P_pid != int32(pid) {
		return identity{}, errors.New("process identity mismatch")
	}
	pg, e := unix.Getpgid(pid)
	if e != nil {
		return identity{}, e
	}
	sid, e := unix.Getsid(pid)
	if e != nil {
		return identity{}, e
	}
	st := k.Proc.P_starttime
	start := fmt.Sprintf("%d:%d", st.Sec, st.Usec)
	boot, e := unix.SysctlTimeval("kern.boottime")
	if e != nil {
		return identity{}, e
	}
	return identity{pid, pg, sid, start, fmt.Sprintf("%d:%d", boot.Sec, boot.Usec)}, nil
}

// inspectSpawn may use the launch contract only for a child successfully
// started by this runner with Setsid: true. If it has already exited, Darwin
// may retain its kinfo record as a zombie while Getpgid/Getsid return ESRCH.
// The parent-owned unreaped child and successful setsid launch prove PGID=SID=PID.
func inspectSpawn(pid int) (identity, error) {
	id, e := inspectSpawnWith(pid,
		func() (*unix.KinfoProc, error) { return unix.SysctlKinfoProc("kern.proc.pid", pid) },
		func() (int, error) { return unix.Getpgid(pid) },
		func() (int, error) { return unix.Getsid(pid) })
	if e != nil {
		return identity{}, e
	}
	boot, e := unix.SysctlTimeval("kern.boottime")
	if e != nil {
		return identity{}, e
	}
	id.Boot = fmt.Sprintf("%d:%d", boot.Sec, boot.Usec)
	return id, nil
}

func inspectSpawnWith(pid int, lookup func() (*unix.KinfoProc, error), getpgid, getsid func() (int, error)) (identity, error) {
	k, e := lookup()
	if e != nil {
		return identity{}, e
	}
	pg, pe := getpgid()
	sid, se := getsid()
	if pe == unix.ESRCH || se == unix.ESRCH {
		// The initial kinfo snapshot may predate exit. Re-read after lookup
		// failures before applying the launch-proven identity to a zombie.
		k, e = lookup()
		if e != nil {
			return identity{}, e
		}
	}
	if k == nil {
		return identity{}, errors.New("process identity unavailable")
	}
	return spawnIdentityFromSnapshot(pid, *k, pg, sid, pe, se)
}

func spawnIdentityFromSnapshot(pid int, k unix.KinfoProc, pg, sid int, pe, se error) (identity, error) {
	if k.Proc.P_pid != int32(pid) {
		return identity{}, errors.New("process identity mismatch")
	}
	if pe == nil && se == nil {
		st := k.Proc.P_starttime
		return identity{PID: pid, Group: pg, Session: sid, Start: fmt.Sprintf("%d:%d", st.Sec, st.Usec)}, nil
	}
	if (pe != nil && pe != unix.ESRCH) || (se != nil && se != unix.ESRCH) || (pe == nil && pg != pid) || (se == nil && sid != pid) || (pe == nil && se == nil) || k.Proc.P_stat != 5 {
		return identity{}, errors.New("spawned process group/session unavailable")
	}
	st := k.Proc.P_starttime
	return identity{PID: pid, Group: pid, Session: pid, Start: fmt.Sprintf("%d:%d", st.Sec, st.Usec)}, nil
}
func sameProcess(w identity) bool { c, e := inspect(w.PID); return e == nil && c == w }
func scanGroup(w identity) (bool, error) {
	if w.Group <= 1 || w.Session <= 1 || w.Boot == "" {
		return false, errors.New("incomplete process group identity")
	}
	boot, e := unix.SysctlTimeval("kern.boottime")
	if e != nil {
		return false, e
	}
	if fmt.Sprintf("%d:%d", boot.Sec, boot.Usec) != w.Boot {
		return false, nil
	}
	ps, e := unix.SysctlKinfoProcSlice("kern.proc.all")
	if e != nil {
		return false, e
	}
	for _, k := range ps {
		pid := int(k.Proc.P_pid)
		pg, e := unix.Getpgid(pid)
		if e != nil {
			if e == unix.ESRCH {
				continue
			}
			return false, e
		}
		sid, e := unix.Getsid(pid)
		if e != nil {
			if e == unix.ESRCH {
				continue
			}
			return false, e
		}
		if pid == w.PID {
			current, ie := inspect(pid)
			if ie != nil || current != w {
				return false, errors.New("process leader identity changed")
			}
		}
		if pid == w.Session {
			current, ie := inspect(pid)
			if ie != nil || current.Start != w.Start {
				return false, errors.New("session leader identity changed")
			}
		}
		if pg == w.Group && sid == w.Session && k.Proc.P_stat != 5 {
			return true, nil
		}
	}
	return false, nil
}
func groupAlive(w identity) bool { alive, e := scanGroup(w); return alive || e != nil }
func terminateGroup(w identity) error {
	alive, e := processGroupScan(w)
	if e != nil {
		return e
	}
	if !alive {
		return nil
	}
	if e = signalProcessGroup(w.Group, syscall.SIGTERM); e != nil && e != syscall.ESRCH {
		return e
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		alive, e = processGroupScan(w)
		if e != nil {
			return e
		}
		if !alive {
			return nil
		}
		time.Sleep(40 * time.Millisecond)
	}
	alive, e = processGroupScan(w)
	if e != nil {
		return e
	}
	if !alive {
		return nil
	}
	return signalProcessGroup(w.Group, syscall.SIGKILL)
}
func pidAlive(pid int) bool          { _, e := inspect(pid); return e == nil }
func chmodPrivate(path string) error { return os.Chmod(path, 0600) }
func pidDefinitelyGone(pid int) bool {
	_, e := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return e == unix.ESRCH
}
