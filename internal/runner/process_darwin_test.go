//go:build darwin

package runner

import (
	"errors"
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
		{"pg-success-session-esrch", pid, 0, nil, unix.ESRCH, true},
		{"pg-esrch-session-success", 0, pid, unix.ESRCH, nil, true},
		{"successful-pg-mismatch", pid + 1, 0, nil, unix.ESRCH, false},
		{"successful-session-mismatch", 0, pid + 1, unix.ESRCH, nil, false},
		{"mixed-esrch-other", 0, 0, unix.ESRCH, syscall.EPERM, false},
		{"other-error", 0, 0, syscall.EPERM, syscall.EPERM, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := inspectSpawnWith(pid, func() (*unix.KinfoProc, error) {
				calls++
				k := kinfo(5)
				return &k, nil
			}, func() (int, error) { return tc.pg, tc.pgErr }, func() (int, error) { return tc.sid, tc.sidErr })
			if (err == nil) != tc.wantOK {
				t.Fatalf("unexpected acceptance: err=%v", err)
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
	_, err = inspectSpawnWith(pid, func() (*unix.KinfoProc, error) {
		k := kinfo(5)
		return &k, nil
	}, func() (int, error) { return 0, unix.ESRCH }, func() (int, error) { return 0, errors.New("unexpected") })
	if err == nil {
		t.Fatal("unexpected lookup error accepted")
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
