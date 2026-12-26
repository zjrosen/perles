package client

import "fmt"

// Transport identifies how perles talks to an agent.
type Transport string

// TransportCLI is a headless CLI run once per turn (every provider today). Sessions written
// before per-process identity existed are treated as TransportCLI.
const TransportCLI Transport = "cli"

// ProcessIdentity is the client a process was spawned with. It is recorded per process in
// the session's metadata.json at spawn, so a resume can reuse the same client even after
// the role's configured client changed: a session ref only means something to the client
// that created it.
type ProcessIdentity struct {
	// ClientType is the provider that created the process's session (claude, codex, ...).
	ClientType ClientType
	// Transport is how the provider is driven. Empty means TransportCLI.
	Transport Transport
	// AgentIdentity names the agent behind a non-CLI transport (a preset name, or a hash of
	// its command), so a changed agent is not handed another agent's session ref. It is
	// empty for TransportCLI, where ClientType already names the agent.
	AgentIdentity string
}

// CLIIdentity is the identity of a process spawned with the CLI provider clientType.
func CLIIdentity(clientType ClientType) ProcessIdentity {
	return ProcessIdentity{ClientType: clientType, Transport: TransportCLI}
}

// Resolve reports whether this perles can still resume a process with this identity. It
// returns nil when it can, else an error saying why not: the client type is not registered
// in this build, or the transport is one this build does not support.
func (id ProcessIdentity) Resolve() error {
	if id.Transport != "" && id.Transport != TransportCLI {
		return fmt.Errorf("transport %q is not supported", id.Transport)
	}
	if !IsRegistered(id.ClientType) {
		return fmt.Errorf("client %q is not available: %w", id.ClientType, ErrUnknownClientType)
	}
	return nil
}

// TypeOf returns c's type, "" for a nil client.
func TypeOf(c HeadlessClient) ClientType {
	if c == nil {
		return ""
	}
	return c.Type()
}
