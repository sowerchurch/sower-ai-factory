//go:build darwin

package runner

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestInspectSpawnWithExitTransitionAndMixedErrors(t *testing.T) {
	const pid = 43210
	kinfo := func(state int8) unix.KinfoProc {
		return unix.KinfoProc{Proc: unix.ExternProc{P_pid: pid, P_stat: state, P_starttime: unix.Timeval{Sec: 12, Usec: 34}}}
	}
	lookups := 0
	id, err := inspectSpawnWith(pid, func() (*unix.KinfoProc, error) {
		lookups++
		if lookups == 1 {
			k := kinfo(2)
			return &k, nil // initial snapshot saw a live child
		}
		k := kinfo(5)
		return &k, nil // it exited before group/session lookups
	}, func() (int, error) { return 0, unix.ESRCH }, func() (int, error) { return 0, unix.ESRCH })
	if err != nil || lookups != 2 || id.PID != pid || id.Group != pid || id.Session != pid || id.Start != "12:34" {
		t.Fatalf("transition identity=%+v lookups=%d err=%v", id, lookups, err)
	}
	for _, tc := range []struct {
		name   string
		pg     int
		sid    int
		pgErr  error
		sidErr error
		wantOK bool
	}{
		{"both-esrch", 0, 0, unix.ESRCH, unix.ESRCH, true},
		{"both-success-match", pid, pid, nil, nil, true},
		{"pg-success-session-esrch", pid, 0, nil, unix.ESRCH, true},
		{"pg-esrch-session-success", 0, pid, unix.ESRCH, nil, true},
		{"successful-pg-mismatch", pid + 1, 0, nil, unix.ESRCH, false},
		{"successful-session-mismatch", 0, pid + 1, unix.ESRCH, nil, false},
		{"both-success-pg-mismatch", pid + 1, pid, nil, nil, false},
		{"both-success-session-mismatch", pid, pid + 1, nil, nil, false},
		{"mixed-esrch-other", 0, 0, unix.ESRCH, syscall.EPERM, false},
		{"other-error", 0, 0, syscall.EPERM, syscall.EPERM, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			id, err := inspectSpawnWith(pid, func() (*unix.KinfoProc, error) {
				calls++
				k := kinfo(2)
				return &k, nil
			}, func() (int, error) { return tc.pg, tc.pgErr }, func() (int, error) { return tc.sid, tc.sidErr })
			if (err == nil) != tc.wantOK {
				t.Fatalf("unexpected acceptance: err=%v", err)
			}
			if tc.wantOK && (id.PID != pid || id.Group != pid || id.Session != pid || id.Start != "12:34") {
				t.Fatalf("unexpected identity: %+v", id)
			}
			wantCalls := 1
			if tc.pgErr == unix.ESRCH || tc.sidErr == unix.ESRCH {
				wantCalls = 2
			}
			if calls != wantCalls {
				t.Fatalf("lookup count=%d want %d", calls, wantCalls)
			}
		})
	}
	for _, tc := range []struct {
		name          string
		first, second func() (*unix.KinfoProc, error)
		groupErr      error
		wantLookups   int
	}{
		{"initial-nil", func() (*unix.KinfoProc, error) { return nil, nil }, nil, nil, 1},
		{"initial-mismatch", func() (*unix.KinfoProc, error) { k := kinfo(2); k.Proc.P_pid++; return &k, nil }, nil, nil, 1},
		{"initial-error", func() (*unix.KinfoProc, error) { return nil, syscall.EPERM }, nil, nil, 1},
		{"refreshed-nil", func() (*unix.KinfoProc, error) { k := kinfo(2); return &k, nil }, func() (*unix.KinfoProc, error) { return nil, nil }, unix.ESRCH, 2},
		{"refreshed-mismatch", func() (*unix.KinfoProc, error) { k := kinfo(2); return &k, nil }, func() (*unix.KinfoProc, error) { k := kinfo(2); k.Proc.P_pid++; return &k, nil }, unix.ESRCH, 2},
		{"refreshed-error", func() (*unix.KinfoProc, error) { k := kinfo(2); return &k, nil }, func() (*unix.KinfoProc, error) { return nil, syscall.EPERM }, unix.ESRCH, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, groupCalls := 0, 0
			lookup := func() (*unix.KinfoProc, error) {
				calls++
				if calls == 1 {
					return tc.first()
				}
				return tc.second()
			}
			_, err := inspectSpawnWith(pid, lookup, func() (int, error) { groupCalls++; return 0, tc.groupErr }, func() (int, error) { groupCalls++; return 0, tc.groupErr })
			if err == nil || calls != tc.wantLookups {
				t.Fatalf("err=%v lookups=%d", err, calls)
			}
			if tc.wantLookups == 1 && groupCalls != 0 {
				t.Fatalf("invalid initial snapshot called group/session lookups %d times", groupCalls)
			}
		})
	}
}

func TestInspectSpawnCapturesUnreapedImmediateExit(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Do not call Wait: the unreaped child is what makes the Darwin zombie
	// record available while getpgid/getsid reject the dead process reference.
	defer func() { _ = cmd.Wait() }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		k, err := unix.SysctlKinfoProc("kern.proc.pid", cmd.Process.Pid)
		if err == nil && k.Proc.P_stat == 5 {
			id, err := inspectSpawn(cmd.Process.Pid)
			if err != nil {
				t.Fatalf("spawn identity unavailable for zombie child: %v", err)
			}
			if id.PID != cmd.Process.Pid || id.Group != id.PID || id.Session != id.PID || id.Start == "" || id.Boot == "" {
				t.Fatalf("invalid launch-proven identity: %+v", id)
			}
			if _, err = inspect(cmd.Process.Pid); err == nil {
				t.Fatal("arbitrary inspector accepted zombie group/session identity")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("immediate child did not become an observable unreaped zombie")
}
