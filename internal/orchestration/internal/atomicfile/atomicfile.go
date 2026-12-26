// Package atomicfile replaces files atomically, so a reader never sees a partly
// written file.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// On Windows a rename fails while another process has the target open, so it is
// retried every renameRetryDelay for up to renameRetryTimeout.
const (
	renameRetryDelay   = 5 * time.Millisecond
	renameRetryTimeout = 2 * time.Second
)

// WriteFile replaces path with data through a temp file in the same directory
// renamed over it. A symlinked path is resolved first, so the link's target is
// replaced and the link kept, and an existing file keeps its permission bits
// (new files get 0600). The temp file is removed if any step fails.
func WriteFile(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode().Perm()
		}
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp.*")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tempPath := temp.Name()
	fail := func(format string, err error) error {
		_ = temp.Close()
		_ = os.Remove(tempPath) //nolint:gosec // tempPath is from os.CreateTemp
		return fmt.Errorf(format, err)
	}
	if err := temp.Chmod(mode); err != nil {
		return fail("setting temp file mode: %w", err)
	}
	if _, err := temp.Write(data); err != nil {
		return fail("writing temp file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fail("closing temp file: %w", err)
	}
	if err := rename(tempPath, path); err != nil {
		_ = os.Remove(tempPath) //nolint:gosec // tempPath is from os.CreateTemp
		return fmt.Errorf("renaming temp file: %w", err)
	}
	return nil
}

// rename renames from to to, retrying while another process has to open (see
// IsSharingError).
func rename(from, to string) error {
	deadline := time.Now().Add(renameRetryTimeout)
	for {
		err := os.Rename(from, to) //nolint:gosec // callers pass a path under a trusted work dir
		if !IsSharingError(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(renameRetryDelay)
	}
}
