//go:build windows

package atomicfile_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/zjrosen/perles/internal/orchestration/internal/atomicfile"
)

// A reader that has the file open without sharing deletes refuses the rename;
// WriteFile waits for it to finish.
func TestWriteFile_RetriesWhileTheTargetIsOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o600))
	name, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	require.NoError(t, err)

	// Control: the open handle does refuse a rename, with an error that is retried.
	other := filepath.Join(filepath.Dir(path), "other")
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o600))
	renameErr := os.Rename(other, path)

	closed := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { closed <- windows.CloseHandle(h) })
	writeErr := atomicfile.WriteFile(path, []byte("new"))
	require.NoError(t, <-closed)

	require.True(t, atomicfile.IsSharingError(renameErr), "rename over an open file: %v", renameErr)
	require.NoError(t, writeErr)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "new", string(data))
}
