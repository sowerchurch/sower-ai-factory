package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// migrationPreflight checks only this user's conventional systemd unit directory.
// It never runs systemctl, reads unit contents as executable input, or scans globally.
func migrationPreflight(goos, xdgConfigHome, home string) error {
	if goos != "linux" {
		return nil
	}
	base := xdgConfigHome
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	dir := filepath.Join(base, "systemd", "user")
	service := filepath.Join(dir, "sower-ai-factory.service")
	timer := filepath.Join(dir, "sower-ai-factory.timer")
	_, legacy, err := inspectKnownUnit(service, true)
	if err != nil {
		return err
	}
	timerExists, _, err := inspectKnownUnit(timer, false)
	if err != nil {
		return err
	}
	if legacy || timerExists {
		return fmt.Errorf("legacy user systemd unit detected at %s or %s. This check covers only this user's conventional unit directory. Before installing/running Go, manually run: systemctl --user disable --now sower-ai-factory.timer; systemctl --user stop sower-ai-factory.service; mkdir -p %q/archive; mv %q %q %q/archive/; systemctl --user daemon-reload", service, timer, dir, service, timer, dir)
	}
	return nil
}

func inspectKnownUnit(path string, inspectLegacy bool) (exists, legacy bool, err error) {
	info, e := os.Lstat(path)
	if os.IsNotExist(e) {
		return false, false, nil
	}
	if e != nil {
		return false, false, fmt.Errorf("inspect known unit %s: %w", path, e)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, false, fmt.Errorf("refusing migration with non-regular or symlink unit file %s", path)
	}
	if !inspectLegacy {
		return true, false, nil
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return false, false, fmt.Errorf("read known unit %s: %w", path, e)
	}
	return true, strings.Contains(string(b), "sower_factory"), nil
}
