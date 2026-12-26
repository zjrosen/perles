package proctree_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Pdeathsig (Linux) fires when the OS thread that forked a CLI exits. Go only
// ends a thread when a goroutine that called runtime.LockOSThread exits, so a
// LockOSThread in non-Windows production code could SIGKILL a healthy CLI
// (golang/go#27505). This test fails if one appears.
func TestNoLockOSThreadInProductionCode(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	root := filepath.Join(filepath.Dir(file), "..", "..", "..") // the module root
	_, err := os.Stat(filepath.Join(root, "go.mod"))
	require.NoError(t, err, "module root not found from %s", file)

	var found []string
	for _, dir := range []string{"cmd", "internal", "main.go"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := d.Name()
			if d.IsDir() {
				if name == "node_modules" || name == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
				strings.HasSuffix(name, "_windows.go") {
				return nil
			}
			data, err := os.ReadFile(path) //nolint:gosec // walking the repository
			if err != nil {
				return err
			}
			if strings.Contains(string(data), "LockOSThread(") {
				found = append(found, path)
			}
			return nil
		})
		require.NoError(t, err)
	}
	require.Empty(t, found, "LockOSThread in production code breaks the Linux Pdeathsig backstop")
}
