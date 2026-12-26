//go:build windows

package atomicfile

import (
	"errors"

	"golang.org/x/sys/windows"
)

// IsSharingError reports whether err means that another process's use of the
// file refused the operation for now: opening a file while it is being
// replaced, or replacing one that is open. Windows reports the latter as
// access denied, which can also be a lasting permission error, so callers must
// bound their retries.
func IsSharingError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
