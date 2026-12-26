//go:build !windows

package atomicfile

// IsSharingError reports whether err means that another process's use of the
// file refused the operation for now. That only happens on Windows.
func IsSharingError(error) bool { return false }
