package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mcpFileConfig is the mcpServers part of .cursor/mcp.json, for assertions.
type mcpFileConfig struct {
	MCPServers map[string]json.RawMessage `json:"mcpServers"` //nolint:tagliatelle // Cursor's mcp.json uses camelCase
}

// writeUserFile writes content as workDir/.cursor/mcp.json and returns its path.
func writeUserFile(t *testing.T, workDir, content string) string {
	t.Helper()
	cursorDir := filepath.Join(workDir, ".cursor")
	require.NoError(t, os.MkdirAll(cursorDir, 0o755))
	path := filepath.Join(cursorDir, "mcp.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func TestWriteMCPConfigFile(t *testing.T) {
	t.Run("creates .cursor/mcp.json in work dir", func(t *testing.T) {
		workDir := t.TempDir()
		mcpJSON := `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`

		err := writeMCPConfigFile(workDir, mcpJSON)
		require.NoError(t, err)

		mcpPath := filepath.Join(workDir, ".cursor", "mcp.json")
		data, err := os.ReadFile(mcpPath)
		require.NoError(t, err)

		var parsed mcpFileConfig
		require.NoError(t, json.Unmarshal(data, &parsed))
		assert.Contains(t, parsed.MCPServers, "perles-orchestrator")
	})

	t.Run("merges with existing user config", func(t *testing.T) {
		workDir := t.TempDir()

		// Write pre-existing user config
		cursorDir := filepath.Join(workDir, ".cursor")
		require.NoError(t, os.MkdirAll(cursorDir, 0o755))
		existingConfig := `{
  "mcpServers": {
    "user-server": {"command": "my-server", "args": ["--flag"]},
    "another-server": {"url": "http://example.com/mcp"}
  }
}`
		require.NoError(t, os.WriteFile(filepath.Join(cursorDir, "mcp.json"), []byte(existingConfig), 0o644))

		// Write our MCP config
		mcpJSON := `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`
		err := writeMCPConfigFile(workDir, mcpJSON)
		require.NoError(t, err)

		// Read back and verify merge
		data, err := os.ReadFile(filepath.Join(cursorDir, "mcp.json"))
		require.NoError(t, err)

		var parsed mcpFileConfig
		require.NoError(t, json.Unmarshal(data, &parsed))

		// All three servers should be present
		assert.Len(t, parsed.MCPServers, 3)
		assert.Contains(t, parsed.MCPServers, "user-server", "existing user server should be preserved")
		assert.Contains(t, parsed.MCPServers, "another-server", "existing user server should be preserved")
		assert.Contains(t, parsed.MCPServers, "perles-orchestrator", "our server should be added")
	})

	t.Run("refuses malformed existing config and leaves it untouched", func(t *testing.T) {
		for name, content := range map[string]string{
			"invalid JSON":           "not valid json",
			"truncated object":       `{"mcpServers": {`,
			"array":                  `[1, 2]`,
			"trailing data":          `{"a": 1} {"b": 2}`,
			"mcpServers not object":  `{"mcpServers": [1]}`,
			"mcpServers is a string": `{"mcpServers": "x"}`,
		} {
			t.Run(name, func(t *testing.T) {
				workDir := t.TempDir()
				path := writeUserFile(t, workDir, content)

				err := writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`)
				require.Error(t, err)
				assert.Contains(t, err.Error(), ".cursor/mcp.json")

				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Equal(t, content, string(data), "malformed file must not be overwritten")
			})
		}
	})

	t.Run("treats an empty or whitespace-only file as missing", func(t *testing.T) {
		for name, content := range map[string]string{
			"empty":           "",
			"whitespace-only": " \n\t\r\n ",
			"BOM only":        "\xEF\xBB\xBF\n",
		} {
			t.Run(name, func(t *testing.T) {
				workDir := t.TempDir()
				path := writeUserFile(t, workDir, content)

				require.NoError(t, writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`))

				data, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, `{
  "mcpServers": {
    "perles-orchestrator": {
      "url": "http://localhost:9000/mcp"
    }
  }
}`, string(data))
			})
		}
	})

	t.Run("merges a BOM-prefixed file and writes it without the BOM", func(t *testing.T) {
		workDir := t.TempDir()
		path := writeUserFile(t, workDir, "\xEF\xBB\xBF"+`{"theme": "dark", "mcpServers": {"user": {"command": "u"}}}`)

		require.NoError(t, writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`))

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, `{
  "theme": "dark",
  "mcpServers": {
    "user": {
      "command": "u"
    },
    "perles-orchestrator": {
      "url": "http://localhost:9000/mcp"
    }
  }
}`, string(data))
	})

	t.Run("preserves user top-level scalars, objects and arrays in order", func(t *testing.T) {
		workDir := t.TempDir()
		path := writeUserFile(t, workDir, `{
  "zFirst": "kept first",
  "count": 12345678901234567890,
  "ratio": 1.50,
  "flag": false,
  "nothing": null,
  "nested": {"b": [1, {"c": "<d>"}], "a": {}},
  "list": ["x", {"y": [true, null]}, []],
  "mcpServers": {
    "user-server": {"command": "npx", "args": ["-y", "user-mcp"]},
    "perles-orchestrator": {"url": "http://localhost:1/stale"}
  },
  "after": "kept last"
}`)

		require.NoError(t, writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`))

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, `{
  "zFirst": "kept first",
  "count": 12345678901234567890,
  "ratio": 1.50,
  "flag": false,
  "nothing": null,
  "nested": {
    "b": [
      1,
      {
        "c": "<d>"
      }
    ],
    "a": {}
  },
  "list": [
    "x",
    {
      "y": [
        true,
        null
      ]
    },
    []
  ],
  "mcpServers": {
    "user-server": {
      "command": "npx",
      "args": [
        "-y",
        "user-mcp"
      ]
    },
    "perles-orchestrator": {
      "url": "http://localhost:9000/mcp"
    }
  },
  "after": "kept last"
}`, string(data))
	})

	t.Run("replaces perles entry in place and appends new ones", func(t *testing.T) {
		workDir := t.TempDir()
		path := writeUserFile(t, workDir, `{"mcpServers":{"perles-worker-1":{"url":"http://localhost:1/stale"},"user":{"url":"http://example.com"}}}`)

		require.NoError(t, writeMCPConfigFile(workDir,
			`{"mcpServers":{"perles-worker-1":{"url":"http://localhost:9000/worker/worker-1"},"perles-worker-2":{"url":"http://localhost:9000/worker/worker-2"}}}`))

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, `{
  "mcpServers": {
    "perles-worker-1": {
      "url": "http://localhost:9000/worker/worker-1"
    },
    "user": {
      "url": "http://example.com"
    },
    "perles-worker-2": {
      "url": "http://localhost:9000/worker/worker-2"
    }
  }
}`, string(data))
	})

	t.Run("adds mcpServers after user keys when the file has none or null", func(t *testing.T) {
		for name, content := range map[string]string{
			"absent": `{"theme": "dark"}`,
			"null":   `{"theme": "dark", "mcpServers": null}`,
		} {
			t.Run(name, func(t *testing.T) {
				workDir := t.TempDir()
				path := writeUserFile(t, workDir, content)

				require.NoError(t, writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`))

				data, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, `{
  "theme": "dark",
  "mcpServers": {
    "perles-orchestrator": {
      "url": "http://localhost:9000/mcp"
    }
  }
}`, string(data))
			})
		}
	})

	t.Run("repeated writes are byte-identical", func(t *testing.T) {
		workDir := t.TempDir()
		path := writeUserFile(t, workDir, `{"b": {"x": [1, 2]}, "mcpServers": {"user": {"command": "u"}}, "a": [{"k": "v"}]}`)
		coord := `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`
		worker := `{"mcpServers":{"perles-worker-1":{"url":"http://localhost:9000/worker/worker-1"}}}`

		require.NoError(t, writeMCPConfigFile(workDir, coord))
		require.NoError(t, writeMCPConfigFile(workDir, worker))
		first, err := os.ReadFile(path)
		require.NoError(t, err)

		for range 3 {
			require.NoError(t, writeMCPConfigFile(workDir, coord))
			require.NoError(t, writeMCPConfigFile(workDir, worker))
			again, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, string(first), string(again))
		}
	})

	t.Run("replaces the file atomically, keeping its mode and leaving no temp or lock files", func(t *testing.T) {
		workDir := t.TempDir()
		path := writeUserFile(t, workDir, `{"mcpServers": {}}`)
		require.NoError(t, os.Chmod(path, 0o640))

		require.NoError(t, writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`))

		entries, err := os.ReadDir(filepath.Dir(path))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "mcp.json", entries[0].Name())
		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
		}
	})

	t.Run("writes through a symlinked mcp.json", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		workDir := t.TempDir()
		target := filepath.Join(t.TempDir(), "shared-mcp.json")
		require.NoError(t, os.WriteFile(target, []byte(`{"keep": 1}`), 0o600))
		cursorDir := filepath.Join(workDir, ".cursor")
		require.NoError(t, os.MkdirAll(cursorDir, 0o755))
		link := filepath.Join(cursorDir, "mcp.json")
		require.NoError(t, os.Symlink(target, link))

		require.NoError(t, writeMCPConfigFile(workDir, `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`))

		info, err := os.Lstat(link)
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&os.ModeSymlink, "the symlink must be kept")
		data, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"keep": 1`)
		assert.Contains(t, string(data), "perles-orchestrator")
	})

	t.Run("no-op for empty workDir", func(t *testing.T) {
		err := writeMCPConfigFile("", `{"mcpServers":{}}`)
		require.NoError(t, err)
	})

	t.Run("no-op for empty mcpConfig", func(t *testing.T) {
		err := writeMCPConfigFile("/some/dir", "")
		require.NoError(t, err)
	})

	t.Run("returns error for invalid mcpConfig JSON", func(t *testing.T) {
		workDir := t.TempDir()
		err := writeMCPConfigFile(workDir, "not json")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parsing MCP config")
	})

	t.Run("worker config merges alongside coordinator", func(t *testing.T) {
		workDir := t.TempDir()

		// First write coordinator config
		coordJSON := `{"mcpServers":{"perles-orchestrator":{"url":"http://localhost:9000/mcp"}}}`
		require.NoError(t, writeMCPConfigFile(workDir, coordJSON))

		// Then write worker config to same dir
		workerJSON := `{"mcpServers":{"perles-worker":{"url":"http://localhost:9000/worker/w1"}}}`
		require.NoError(t, writeMCPConfigFile(workDir, workerJSON))

		data, err := os.ReadFile(filepath.Join(workDir, ".cursor", "mcp.json"))
		require.NoError(t, err)

		var parsed mcpFileConfig
		require.NoError(t, json.Unmarshal(data, &parsed))
		assert.Len(t, parsed.MCPServers, 2)
		assert.Contains(t, parsed.MCPServers, "perles-orchestrator")
		assert.Contains(t, parsed.MCPServers, "perles-worker")
	})
}
