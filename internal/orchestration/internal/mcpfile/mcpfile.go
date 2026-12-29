// Package mcpfile merges perles' MCP servers into the JSON settings file a CLI reads
// them from ({workDir}/.cursor/mcp.json, {workDir}/.gemini/settings.json). Every
// process of a workflow shares that file, and the user may keep settings in it.
package mcpfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/internal/atomicfile"
	"github.com/zjrosen/perles/internal/orchestration/internal/filelock"
)

// mcpServersKey is the top-level key that holds the servers.
const mcpServersKey = "mcpServers"

// utf8BOM is the byte order mark some editors put at the start of a UTF-8 file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// jsonMember is one key and its raw value in a JSON object, in document order.
type jsonMember struct {
	key   string
	value json.RawMessage
}

// workerPathPrefix starts the path of a worker endpoint (http://localhost:PORT/worker/ID).
const workerPathPrefix = "/worker/"

// ServerName returns the name of s in a shared file: a worker server is named
// perles-ID after the worker ID in its URL path, so workers don't overwrite each
// other's entry, and any other server keeps its name.
func ServerName(s client.MCPServer) (string, error) {
	if s.Name != client.WorkerServerName {
		return s.Name, nil
	}
	workerID, err := workerIDFromURL(s.URL)
	if err != nil {
		return "", err
	}
	return "perles-" + workerID, nil
}

// workerIDFromURL returns the worker ID from a worker endpoint URL
// (scheme://host/worker/ID). Everything after /worker/ is the ID, byte for byte, as
// ServersForRole inserted it: URL parsing would unescape or split an ID holding %, ? or #.
func workerIDFromURL(rawURL string) (string, error) {
	_, rest, ok := strings.Cut(rawURL, "://")
	if ok {
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			if workerID, ok := strings.CutPrefix(rest[i:], workerPathPrefix); ok && workerID != "" {
				return workerID, nil
			}
		}
	}
	return "", fmt.Errorf("worker MCP server URL %q has no %sID path", rawURL, workerPathPrefix)
}

// Merge writes the servers of configJSON ({"mcpServers":{...}}) to the file name, a
// slash-separated path such as ".cursor/mcp.json", in workDir. If the file already
// exists, the servers are merged into it: every other top-level key and every
// other server is kept with its value and in its place, a server that is already
// listed is replaced in place, and a new one is appended to mcpServers.
// Re-running with the same config leaves the file byte-identical. An empty workDir
// or configJSON is a no-op.
//
// An existing file that is empty or only whitespace is treated as missing, and a
// leading UTF-8 BOM is dropped. Any other existing file that is not a JSON object,
// or whose mcpServers is not an object (or null), is an error and is left
// untouched. The file is replaced atomically (temp file and rename), so a CLI
// never reads a partly written file, and the whole read-merge-write holds an
// advisory lock (filelock.PathFor, outside workDir), so concurrent writers, in
// this process or another, keep every server.
func Merge(workDir, name, configJSON string) error {
	if workDir == "" || configJSON == "" {
		return nil
	}

	incoming, err := decodeObject([]byte(configJSON))
	if err != nil {
		return fmt.Errorf("parsing MCP config: %w", err)
	}
	var incomingServers []jsonMember
	for _, m := range incoming {
		if m.key != mcpServersKey {
			continue
		}
		if incomingServers, err = decodeObject(m.value); err != nil {
			return fmt.Errorf("parsing MCP config: mcpServers: %w", err)
		}
	}

	path := filepath.Join(workDir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("creating the directory of %s: %w", name, err)
	}
	// Two perles processes spawning in one work dir would otherwise each read the
	// file, and the second rename would drop the first one's server.
	lockPath, err := filelock.PathFor(path)
	if err != nil {
		return fmt.Errorf("locking %s: %w", name, err)
	}
	return filelock.With(lockPath, filelock.DefaultTimeout, func() error {
		return mergeFile(path, name, incomingServers)
	})
}

// mergeFile merges servers into the file at path, called name in errors, and
// replaces it. The caller holds the lock on path.
func mergeFile(path, name string, servers []jsonMember) error {
	var existing []jsonMember
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is constructed from trusted workDir parameter
	switch {
	case err == nil:
		// Editors may save a UTF-8 BOM; the merged file is written without it.
		data = bytes.TrimPrefix(data, utf8BOM)
		// An empty or whitespace-only file (from touch or an editor) counts as no file.
		if len(bytes.TrimSpace(data)) > 0 {
			if existing, err = decodeObject(data); err != nil {
				return fmt.Errorf("parsing existing %s: %w", name, err)
			}
		}
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("reading %s: %w", name, err)
	}

	merged, err := mergeServers(existing, servers)
	if err != nil {
		return fmt.Errorf("merging into %s: %w", name, err)
	}
	out, err := encodeObject(merged)
	if err != nil {
		return fmt.Errorf("encoding merged MCP config: %w", err)
	}
	if err := atomicfile.WriteFile(path, out); err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}
	return nil
}

// mergeServers returns the top-level members of the file with servers merged
// into its mcpServers object, which is appended when the file has none.
func mergeServers(top, servers []jsonMember) ([]jsonMember, error) {
	for i, m := range top {
		if m.key != mcpServersKey {
			continue
		}
		var current []jsonMember
		if !bytes.Equal(bytes.TrimSpace(m.value), []byte("null")) {
			var err error
			if current, err = decodeObject(m.value); err != nil {
				return nil, fmt.Errorf("existing mcpServers is not an object: %w", err)
			}
		}
		value, err := encodeCompact(upsert(current, servers))
		if err != nil {
			return nil, fmt.Errorf("encoding mcpServers: %w", err)
		}
		top[i].value = value
		return top, nil
	}
	value, err := encodeCompact(servers)
	if err != nil {
		return nil, fmt.Errorf("encoding mcpServers: %w", err)
	}
	return append(top, jsonMember{key: mcpServersKey, value: value}), nil
}

// upsert replaces each member of current whose key is in updates and appends the
// rest of updates, in order.
func upsert(current, updates []jsonMember) []jsonMember {
	index := make(map[string]int, len(current))
	for i, m := range current {
		index[m.key] = i
	}
	for _, u := range updates {
		if i, ok := index[u.key]; ok {
			current[i].value = u.value
			continue
		}
		index[u.key] = len(current)
		current = append(current, u)
	}
	return current
}

// decodeObject returns the members of the JSON object in data, in document
// order. A repeated key keeps its first position and takes its last value, the
// value encoding/json would read.
func decodeObject(data []byte) ([]jsonMember, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("not a JSON object")
	}
	var members []jsonMember
	index := make(map[string]int)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("object key %v is not a string", tok)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if i, ok := index[key]; ok {
			members[i].value = value
			continue
		}
		index[key] = len(members)
		members = append(members, jsonMember{key: key, value: value})
	}
	if _, err := dec.Token(); err != nil { // the closing '}'
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("unexpected data after the JSON object")
	}
	return members, nil
}

// encodeCompact renders members as one compact JSON object.
func encodeCompact(members []jsonMember) (json.RawMessage, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		if err := json.Compact(&buf, m.value); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// encodeObject renders members as a JSON object indented by two spaces.
func encodeObject(members []jsonMember) ([]byte, error) {
	compact, err := encodeCompact(members)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, compact, "", "  "); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
