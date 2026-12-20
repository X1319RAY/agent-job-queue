package worker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// acquireLock takes an exclusive, cross-process lock by creating a file with
// O_EXCL. A lock older than staleAfter (its holder must have crashed) is broken.
func acquireLock(dir, name string, staleAfter time.Duration) (release func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, unsafeChars.ReplaceAllString(name, "_")+".lock")
	for i := 0; i < 2; i++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintf(f, "pid=%d since=%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		st, serr := os.Stat(path)
		if serr != nil || time.Since(st.ModTime()) < staleAfter {
			break
		}
		os.Remove(path) // stale
	}
	return nil, fmt.Errorf("%s is locked by another run", name)
}
