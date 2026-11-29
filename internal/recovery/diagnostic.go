package recovery

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Diagnostic provides identical, profile-aware next steps to run and setup.
func Diagnostic(runID, state, reason, profileDir, configPath string) error {
	if runID == "" {
		runID = "unknown"
	}
	if reason == "" {
		reason = "not recorded"
	}
	selector := "--profile " + shellQuote(profileDir)
	if configPath != "" && filepath.Clean(configPath) != filepath.Join(filepath.Clean(profileDir), "factory", "runtime.json") {
		selector = "--config " + shellQuote(configPath)
	}
	// Global selectors follow the subcommand; quote checkpoint-derived run IDs.
	return fmt.Errorf("run %s is %s\nReason: %s\nAutomatic retry blocked: reconcile the worker, worktree and external effects first.\nInspect:\n  sower-factory status %s --json\n  sower-factory logs %s\n  sower-factory logs %s --stderr\nAfter investigation:\n  sower-factory recover %s %s --reason %s\nRecovery preserves history; it does not undo external effects.", safeText(runID), safeText(state), safeText(reason), selector, selector, selector, selector, shellQuote("run:"+runID), shellQuote("replace with investigation details"))
}

func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func ProvenNoLaunch(v map[string]any) bool {
	runID, _ := v["run_id"].(string)
	stage, _ := v["launch_stage"].(string)
	_, hasPID := v["pid"]
	_, hasIdentity := v["identity"]
	u, hasUncertainty := v["uncertain_launch"]
	return runID != "" && v["state"] == "launch_failed" && stage == "start_failed_no_child" &&
		!hasPID && !hasIdentity && (!hasUncertainty || u == false)
}
