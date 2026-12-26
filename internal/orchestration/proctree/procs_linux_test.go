package proctree

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseStat(t *testing.T) {
	state, pgrp, ok := parseStat([]byte("4242 (node) S 1 4242 4242 0 -1 4194304"))
	require.True(t, ok)
	require.Equal(t, byte('S'), state)
	require.Equal(t, 4242, pgrp)

	// comm may hold spaces and parens; the last ')' ends it.
	state, pgrp, ok = parseStat([]byte("7 (a (b) c) Z 1 99 99 0"))
	require.True(t, ok)
	require.Equal(t, byte('Z'), state)
	require.Equal(t, 99, pgrp)

	for _, bad := range []string{"", "7 node S 1 2", "7 (x)", "7 (x) S 1", "7 (x) S 1 notanumber", "7 (x) SS 1 2"} {
		_, _, ok := parseStat([]byte(bad))
		require.False(t, ok, bad)
	}
}
