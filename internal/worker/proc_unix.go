//go:build !windows

package worker

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcAttr puts the child in its own process group so the whole tree can be killed.
func setProcAttr(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(p *os.Process) error {
	if err := syscall.Kill(-p.Pid, syscall.SIGKILL); err != nil {
		return p.Kill()
	}
	return nil
}
