//go:build linux

package factory

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func inspect(pid int) (identity, error) {
	b, e := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if e != nil {
		return identity{}, e
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return identity{}, errors.New("malformed proc stat")
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return identity{}, errors.New("malformed proc stat")
	}
	pidText, _, ok := strings.Cut(s, " ")
	if !ok {
		return identity{}, errors.New("malformed proc stat PID")
	}
	p, e := strconv.Atoi(pidText)
	if e != nil || p != pid {
		return identity{}, errors.New("malformed proc stat PID")
	}
	g, e := strconv.Atoi(f[2])
	if e != nil {
		return identity{}, e
	}
	sid, e := strconv.Atoi(f[3])
	if e != nil {
		return identity{}, e
	}
	boot, be := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if be != nil || len(strings.TrimSpace(string(boot))) == 0 {
		return identity{}, errors.New("boot identity unavailable")
	}
	return identity{p, g, sid, f[19], strings.TrimSpace(string(boot))}, nil
}
func inspectSpawn(pid int) (identity, error) { return inspect(pid) }
func sameProcess(w identity) bool            { c, e := inspect(w.PID); return e == nil && c == w }
func scanGroup(w identity) (bool, error) {
	if w.Group <= 1 || w.Session <= 1 || w.Boot == "" {
		return false, errors.New("incomplete process group identity")
	}
	boot, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if e != nil {
		return false, e
	}
	if strings.TrimSpace(string(boot)) != w.Boot {
		return false, nil
	}
	ents, e := os.ReadDir("/proc")
	if e != nil {
		return false, e
	}
	for _, ent := range ents {
		pid, e := strconv.Atoi(ent.Name())
		if e != nil {
			continue
		}
		m, e := inspect(pid)
		if e != nil {
			if os.IsNotExist(e) {
				continue
			}
			return false, e
		}
		if pid == w.PID && m != w {
			return false, errors.New("process leader identity changed")
		}
		if pid == w.Session && m.Start != w.Start {
			return false, errors.New("session leader identity changed")
		}
		if m.Group == w.Group && m.Session == w.Session {
			b, be := os.ReadFile(filepath.Join("/proc", ent.Name(), "stat"))
			if be != nil {
				return false, be
			}
			s := string(b)
			i := strings.LastIndex(s, ")")
			if i < 0 {
				return false, errors.New("malformed process stat during group scan")
			}
			f := strings.Fields(s[i+1:])
			if len(f) < 20 {
				return false, errors.New("short process stat during group scan")
			}
			if f[0] != "Z" && f[0] != "X" {
				return true, nil
			}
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
	_, e := os.Stat(filepath.Join("/proc", strconv.Itoa(pid)))
	return os.IsNotExist(e)
}
