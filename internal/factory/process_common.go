package factory

import (
	"os/exec"
	"syscall"
)

type identity struct {
	PID     int    `json:"pid"`
	Group   int    `json:"group"`
	Session int    `json:"session"`
	Start   string `json:"start"`
	Boot    string `json:"boot"`
}

func setProcessGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

var spawnedProcessInspector = inspectSpawn
var processGroupScan = scanGroup
var signalProcessGroup = func(group int, sig syscall.Signal) error { return syscall.Kill(-group, sig) }
