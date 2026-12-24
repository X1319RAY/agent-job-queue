package worker

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/X1319RAY/agent-job-queue/internal/adapter"
)

type procResult struct {
	exitCode       int
	stdout, stderr []byte
	startErr       error
}

const maxCapture = 32 << 20 // read back at most 32 MiB of each stream

// runProcess starts cmd with output going to files in logDir (so a crash still
// leaves logs), calls onStart once the process exists, and waits. When ctx ends,
// the whole process tree is killed.
func runProcess(ctx context.Context, cmd adapter.Command, env []string, logDir string, onStart func()) procResult {
	outPath, errPath := filepath.Join(logDir, "stdout.log"), filepath.Join(logDir, "stderr.log")
	stdout, err := os.Create(outPath)
	if err != nil {
		return procResult{startErr: err}
	}
	defer stdout.Close()
	stderr, err := os.Create(errPath)
	if err != nil {
		return procResult{startErr: err}
	}
	defer stderr.Close()

	c := exec.CommandContext(ctx, cmd.Args[0], cmd.Args[1:]...)
	c.Dir, c.Env = cmd.Dir, append(env, cmd.Env...)
	c.Stdin = strings.NewReader(cmd.Stdin)
	c.Stdout, c.Stderr = stdout, stderr
	setProcAttr(c)
	c.Cancel = func() error { return killTree(c.Process) }
	c.WaitDelay = 10 * time.Second
	if err := c.Start(); err != nil {
		return procResult{startErr: err}
	}
	onStart()
	waitErr := c.Wait()
	res := procResult{exitCode: 0}
	var ee *exec.ExitError
	switch {
	case errors.As(waitErr, &ee):
		res.exitCode = ee.ExitCode()
	case waitErr != nil:
		res.exitCode = -1
	}
	res.stdout = readCapped(outPath)
	res.stderr = readCapped(errPath)
	return res
}

func readCapped(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, maxCapture))
	return b
}
