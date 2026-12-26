package client

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCLIIdentity(t *testing.T) {
	require.Equal(t, ProcessIdentity{ClientType: ClientCodex, Transport: TransportCLI}, CLIIdentity(ClientCodex))
}

func TestProcessIdentity_Resolve(t *testing.T) {
	const registered ClientType = "identity-test-registered"
	RegisterClient(registered, func() HeadlessClient { return nil })
	t.Cleanup(func() { delete(clientRegistry, registered) })

	require.NoError(t, CLIIdentity(registered).Resolve())
	require.NoError(t, ProcessIdentity{ClientType: registered}.Resolve(), "an empty transport means cli")

	err := CLIIdentity("identity-test-missing").Resolve()
	require.ErrorIs(t, err, ErrUnknownClientType)
	require.ErrorContains(t, err, `client "identity-test-missing" is not available`)

	err = ProcessIdentity{ClientType: registered, Transport: "acp", AgentIdentity: "gemini"}.Resolve()
	require.ErrorContains(t, err, `transport "acp" is not supported`)
}

// typedStub is a HeadlessClient with a fixed type.
type typedStub struct{ t ClientType }

func (s typedStub) Type() ClientType { return s.t }
func (typedStub) Spawn(context.Context, Config) (HeadlessProcess, error) {
	return nil, nil
}

func TestTypeOf(t *testing.T) {
	require.Empty(t, TypeOf(nil))
	require.Equal(t, ClientCodex, TypeOf(typedStub{ClientCodex}))
}
