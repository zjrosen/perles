//go:build linux || darwin

package proctree

import "bytes"

// environHas reports whether a NUL-separated block of strings (an environment,
// or darwin's kern.procargs2) holds marker, which is "\x00KEY=VALUE\x00".
func environHas(block, marker []byte) bool {
	padded := make([]byte, 0, len(block)+2)
	padded = append(padded, 0)
	padded = append(padded, block...)
	padded = append(padded, 0)
	return bytes.Contains(padded, marker)
}
