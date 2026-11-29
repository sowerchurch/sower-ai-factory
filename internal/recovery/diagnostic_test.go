package recovery

import (
	"strings"
	"testing"
)

func TestDiagnosticQuotesProfileAndIncludesRunActions(t *testing.T) {
	profile := "/tmp/profile with 'quote"
	err := Diagnostic("run-7", "recovery_required", "worker uncertain", profile, "")
	for _, want := range []string{"run run-7", "recovery_required", "worker uncertain", "sower-factory status --profile '" + strings.ReplaceAll(profile, "'", "'\\''") + "' --json", "sower-factory logs --profile", "sower-factory logs --profile", "--stderr", "recover --profile", "'run:run-7' --reason", "external effects"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("diagnostic %q missing %q", err, want)
		}
	}
}

func TestProvenNoLaunchRequiresExactEmptyIdentityFreeMarker(t *testing.T) {
	base := map[string]any{"state": "launch_failed", "launch_stage": "start_failed_no_child", "run_id": "run-7"}
	if !ProvenNoLaunch(base) {
		t.Fatal("exact marker rejected")
	}
	for _, keyval := range []struct {
		k string
		v any
	}{
		{"identity", map[string]any{}}, {"pid", float64(0)}, {"uncertain_launch", "false"},
		{"uncertain_launch", true}, {"launch_stage", "spawn_pending"}, {"state", "running"},
		{"run_id", ""}, {"run_id", 7},
	} {
		v := map[string]any{"state": "launch_failed", "launch_stage": "start_failed_no_child", "run_id": "run-7"}
		v[keyval.k] = keyval.v
		if ProvenNoLaunch(v) {
			t.Fatalf("accepted marker with %s=%v", keyval.k, keyval.v)
		}
	}
}
