//go:build windows

package worker

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// setProcAttr starts the child in a new process group without a console window.
func setProcAttr(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x08000000 /* CREATE_NO_WINDOW */}
}

// killTree uses `taskkill /T /F`, which walks the tree from the given PID.
// UNVERIFIED on real Windows (phase 2). A Job Object would also catch
// grandchildren whose parent already exited; see docs/open-questions.md.
func killTree(p *os.Process) error {
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid)).Run(); err != nil {
		return p.Kill()
	}
	return nil
}
