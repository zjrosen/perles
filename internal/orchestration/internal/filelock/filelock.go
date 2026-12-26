// Package filelock serializes read-modify-write updates of a shared file across
// goroutines and processes with an advisory lock (flock on Unix, LockFileEx on
// Windows) on a lock file kept outside the file's directory.
package filelock

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// DefaultTimeout bounds how long With waits for a lock held by someone else, so a
// stuck holder cannot hang a spawn forever.
const DefaultTimeout = 10 * time.Second

// errLocked is returned by tryLock when another handle holds the lock.
var errLocked = errors.New("lock is held")

// retry delays between lock attempts, doubling from minRetry up to maxRetry.
const (
	minRetry = 5 * time.Millisecond
	maxRetry = 100 * time.Millisecond
)

// PathFor returns the lock file for target, creating its directory. The lock
// files live in os.UserCacheDir()/perles/locks (os.TempDir()/perles/locks when
// there is no cache dir or it can't be created), not beside target, so they never
// show up in the user's repository. The name is the SHA-256 of target's absolute,
// cleaned path with symlinks resolved (of its directory when target does not
// exist yet), so every path that names the same file maps to the same lock.
func PathFor(target string) (string, error) {
	canonical, err := canonicalPath(target)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	name := hex.EncodeToString(sum[:]) + ".lock"

	var mkdirErr error
	for _, dir := range lockDirs() {
		if mkdirErr = os.MkdirAll(dir, 0o700); mkdirErr == nil {
			return filepath.Join(dir, name), nil
		}
	}
	return "", fmt.Errorf("creating lock directory: %w", mkdirErr)
}

// lockDirs returns the directories to keep lock files in, in order of preference.
func lockDirs() []string {
	var dirs []string
	if cache, err := os.UserCacheDir(); err == nil {
		dirs = append(dirs, filepath.Join(cache, "perles", "locks"))
	}
	return append(dirs, filepath.Join(os.TempDir(), "perles", "locks"))
}

// canonicalPath returns target as an absolute path with symlinks resolved. When
// target does not exist, its directory is resolved instead and target's base name
// joined to it.
func canonicalPath(target string) (string, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("resolving lock target %s: %w", target, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(dir, filepath.Base(abs)), nil
	}
	return abs, nil
}

// With runs fn while holding an exclusive advisory lock on lockPath (from
// PathFor), which is created if missing (its directory must exist) and left in
// place afterwards: removing a lock file lets a waiter lock an unlinked inode
// while a newcomer locks a fresh one. Lock a separate file, not the one being
// updated, when the update replaces it by rename.
//
// With waits up to timeout for the lock and then returns an error naming
// lockPath without running fn. The lock is released when fn returns or panics.
func With(lockPath string, timeout time.Duration, fn func() error) error {
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // G304: callers build lockPath from a trusted work dir
	if err != nil {
		return fmt.Errorf("opening lock file %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }() // closing also drops the lock

	deadline := time.Now().Add(timeout)
	delay := minRetry
	for {
		err := tryLock(f)
		if err == nil {
			break
		}
		if !errors.Is(err, errLocked) {
			return fmt.Errorf("locking %s: %w", lockPath, err)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("timed out after %s waiting for lock file %s (held by another process?)", timeout, lockPath)
		}
		time.Sleep(min(delay, remaining))
		delay = min(2*delay, maxRetry)
	}
	defer func() { _ = unlock(f) }()

	return fn()
}
