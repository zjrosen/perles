package cursor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// mcpServersKey is the top-level key of .cursor/mcp.json that holds the servers.
const mcpServersKey = "mcpServers"

// utf8BOM is the byte order mark some editors put at the start of a UTF-8 file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// jsonMember is one key and its raw value in a JSON object, in document order.
type jsonMember struct {
	key   string
	value json.RawMessage
}

// writeMCPConfigFile writes the MCP server configuration to .cursor/mcp.json
// in the given work directory. If the file already exists, the perles servers
// in mcpConfigJSON are merged into it: every other top-level key and every
// other server is kept with its value and in its place, a perles server that is
// already listed is replaced in place, and a new one is appended to mcpServers.
// Re-running with the same config leaves the file byte-identical.
//
// An existing file that is empty or only whitespace is treated as missing, and a
// leading UTF-8 BOM is dropped. Any other existing file that is not a JSON object, or whose mcpServers is not an
// object (or null), is an error and is left untouched, as Gemini's
// settings.json merge does. The file is replaced atomically (temp file and
// rename), so cursor-agent never reads a partly written file.
func writeMCPConfigFile(workDir, mcpConfigJSON string) error {
	if workDir == "" || mcpConfigJSON == "" {
		return nil
	}

	incoming, err := decodeObject([]byte(mcpConfigJSON))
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

	cursorDir := filepath.Join(workDir, ".cursor")
	mcpPath := filepath.Join(cursorDir, "mcp.json")

	var existing []jsonMember
	data, err := os.ReadFile(mcpPath) //nolint:gosec // G304: mcpPath is constructed from trusted workDir parameter
	switch {
	case err == nil:
		// Editors may save a UTF-8 BOM; the merged file is written without it.
		data = bytes.TrimPrefix(data, utf8BOM)
		// An empty or whitespace-only file (from touch or an editor) counts as no file.
		if len(bytes.TrimSpace(data)) > 0 {
			if existing, err = decodeObject(data); err != nil {
				return fmt.Errorf("parsing existing .cursor/mcp.json: %w", err)
			}
		}
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("reading .cursor/mcp.json: %w", err)
	}

	merged, err := mergeServers(existing, incomingServers)
	if err != nil {
		return err
	}
	out, err := encodeObject(merged)
	if err != nil {
		return fmt.Errorf("encoding merged MCP config: %w", err)
	}

	if err := os.MkdirAll(cursorDir, 0o750); err != nil {
		return fmt.Errorf("creating .cursor directory: %w", err)
	}
	if err := writeFileAtomic(mcpPath, out); err != nil {
		return fmt.Errorf("writing .cursor/mcp.json: %w", err)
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
				return nil, fmt.Errorf("existing .cursor/mcp.json mcpServers is not an object: %w", err)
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

// writeFileAtomic replaces path with data through a temp file renamed over it.
// A symlinked path is resolved first, so the link's target is replaced and the
// link kept, and an existing file keeps its permission bits (new files get 0600).
func writeFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode().Perm()
		}
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".mcp.json.tmp.*")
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
	if err := os.Rename(tempPath, path); err != nil { //nolint:gosec // both paths are under the trusted workDir
		_ = os.Remove(tempPath) //nolint:gosec // tempPath is from os.CreateTemp
		return fmt.Errorf("renaming temp file: %w", err)
	}
	return nil
}
