package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
)

func (e *Engine) recordProcess(r *model.Run, phase string, process identity) (string, error) {
	path := filepath.Join(r.ArtifactDir, phase+"-process.json")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	err = json.NewEncoder(f).Encode(process)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return path, err
	}
	dir, err := os.Open(r.ArtifactDir)
	if err != nil {
		return path, err
	}
	err = dir.Sync()
	closeErr := dir.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return path, err
	}
	if err = e.save(r, phase, "command", "process-recorded", process); err != nil {
		return path, err
	}
	return path, nil
}

// Only launch-proven identities are eligible for group signals, including after a restart.
func stopRecorded(process identity) error {
	if process.PID <= 1 || process.Group != process.PID || process.Session != process.PID || process.Start == "" || process.Boot == "" {
		return errors.New("invalid recorded process identity")
	}
	if err := terminateGroup(process); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		alive, err := processGroupScan(process)
		if err != nil {
			return err
		}
		if !alive {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("process group did not settle")
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func (e *Engine) settleCommands(r *model.Run) error {
	dir := filepath.Join(e.st.Dir(), "runs", r.ID)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "-process.json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(path)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		if !info.Mode().IsRegular() || info.Size() > 4096 {
			result = errors.Join(result, fmt.Errorf("invalid command record %s", path))
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		var process identity
		if err = json.Unmarshal(data, &process); err != nil {
			result = errors.Join(result, err)
			continue
		}
		if err = stopRecorded(process); err != nil {
			result = errors.Join(result, fmt.Errorf("settle %s: %w", entry.Name(), err))
			continue
		}
		if err = os.Remove(path); err != nil {
			result = errors.Join(result, err)
		}
	}
	return result
}

// Context is deliberately independent of the run deadline during cleanup.
func cleanupProcess(process identity) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- stopRecorded(process) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
