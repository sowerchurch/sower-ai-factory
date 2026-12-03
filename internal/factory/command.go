package factory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
)

func (e *Engine) command(ctx context.Context, r *model.Run, name, command string) (out model.Envelope, retErr error) {
	phase, cp, replayed, err := e.enter(r, name, "code", "quality", []string{name, command})
	if err != nil {
		return model.Envelope{}, err
	}
	if replayed {
		return cp.Envelope, replay(cp)
	}
	var phaseErr error
	defer func() {
		if retErr != nil {
			phaseErr = retErr
		}
		if err := e.complete(r, phase, cp, out, retErr, phaseErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	if err = e.save(r, phase.ID, "command", "configured", map[string]string{"command": command}); err != nil {
		return model.Envelope{}, err
	}
	if _, err = e.checkTree(ctx); err != nil {
		return model.Envelope{}, err
	}
	logPath := filepath.Join(r.ArtifactDir, phase.ID+".log")
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return model.Envelope{}, err
	}
	gateRead, gateWrite, err := os.Pipe()
	if err != nil {
		file.Close()
		return model.Envelope{}, err
	}
	cmd := exec.Command("sh", "-c", `IFS= read -r gate <&3 && [ "$gate" = go ] || exit 125; exec sh -c "$1"`, "sower-command", command)
	cmd.Dir = e.cfg.ProjectDir
	cmd.Stdout = file
	cmd.Stderr = file
	cmd.ExtraFiles = []*os.File{gateRead}
	setProcessGroup(cmd)
	started := time.Now()
	if err = cmd.Start(); err != nil {
		gateRead.Close()
		gateWrite.Close()
		file.Close()
		return model.Envelope{}, err
	}
	gateRead.Close()
	identity, inspectErr := inspectSpawn(cmd.Process.Pid)
	if inspectErr != nil {
		gateWrite.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		file.Close()
		return model.Envelope{}, inspectErr
	}
	processPath, recordErr := e.recordProcess(r, phase.ID, identity)
	if recordErr == nil && ctx.Err() != nil {
		recordErr = ctx.Err()
	}
	if recordErr == nil {
		_, recordErr = fmt.Fprintln(gateWrite, "go")
	}
	if closeErr := gateWrite.Close(); recordErr == nil {
		recordErr = closeErr
	}
	if recordErr != nil {
		cleanupErr := cleanupProcess(identity)
		if cleanupErr != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		if cleanupErr == nil && processPath != "" {
			cleanupErr = os.Remove(processPath)
		}
		file.Close()
		return model.Envelope{}, errors.Join(recordErr, cleanupErr)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var result error
	var groupErr error
	select {
	case result = <-done:
	case <-ctx.Done():
		groupErr = cleanupProcess(identity)
		if groupErr != nil {
			_ = cmd.Process.Kill()
		}
		result = <-done
		result = errors.Join(ctx.Err(), groupErr, result)
	}
	if groupErr == nil {
		groupErr = cleanupProcess(identity)
	}
	if groupErr == nil {
		groupErr = os.Remove(processPath)
	}
	if groupErr != nil {
		result = errors.Join(result, groupErr)
	}
	if err = file.Close(); err != nil {
		return model.Envelope{}, err
	}
	if ctx.Err() == nil {
		if _, err = e.checkTree(ctx); err != nil {
			return model.Envelope{}, err
		}
	}
	tail, err := readTail(logPath, 32<<10)
	if err != nil {
		return model.Envelope{}, err
	}
	passed := result == nil
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	check := model.Check{Name: name, Passed: passed, Detail: tail, Artifact: logPath, Command: command, ExitCode: exitCode, DurationSeconds: time.Since(started).Seconds()}
	env := model.Envelope{Status: "success", Summary: name, Passed: &passed, Artifacts: []string{logPath}, NotesForNextAgent: tail}
	if !passed {
		env.Failures = []string{fmt.Sprintf("%s: %v\n%s", name, result, tail)}
	}
	phase.Checks = []model.Check{check}
	phase.Envelope = &env
	if result != nil {
		phaseErr = result
	}
	if ctx.Err() != nil {
		return env, ctx.Err()
	}
	if groupErr != nil {
		return env, groupErr
	}
	var exit *exec.ExitError
	if result != nil && !errors.As(result, &exit) {
		return env, result
	}
	return env, nil
}

func readTail(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	start := info.Size() - limit
	if start < 0 {
		start = 0
	}
	if _, err = f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	b, err := io.ReadAll(f)
	return string(b), err
}
