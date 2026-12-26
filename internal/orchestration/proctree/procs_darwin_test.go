package proctree

import (
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/require"
)

func procargs(argc int32, exec string, pad int, strs ...string) []byte {
	buf := binary.NativeEndian.AppendUint32(nil, uint32(argc)) //nolint:gosec // test data
	buf = append(buf, exec...)
	buf = append(buf, make([]byte, 1+pad)...)
	for _, s := range strs {
		buf = append(buf, s...)
		buf = append(buf, 0)
	}
	return buf
}

func TestProcargsEnv(t *testing.T) {
	marker := []byte("\x00" + ownerEnvFor(42) + "\x00")

	inEnv := procargs(2, "/bin/agent", 3, "agent", "-x", "HOME=/h", ownerEnvFor(42), "Z=1")
	require.True(t, environHas(procargsEnv(inEnv), marker))

	// The marker only in argv (or as the exec path) is not a match.
	inArgv := procargs(2, "/bin/agent", 0, "agent", ownerEnvFor(42), "HOME=/h")
	require.False(t, environHas(procargsEnv(inArgv), marker))
	asExec := procargs(0, ownerEnvFor(42), 2, "HOME=/h")
	require.False(t, environHas(procargsEnv(asExec), marker))

	// The first and last environment entries match too.
	first := procargs(1, "/bin/a", 1, "a", ownerEnvFor(42))
	require.True(t, environHas(procargsEnv(first), marker))

	for _, bad := range [][]byte{nil, {1, 0}, procargs(-1, "/x", 0), procargs(3, "/x", 0, "only-one")} {
		require.False(t, environHas(procargsEnv(bad), marker))
	}
	require.Nil(t, procargsEnv(binary.NativeEndian.AppendUint32(nil, 1)), "no NUL after the exec path")
}
