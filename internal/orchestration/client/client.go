package client

import (
	"context"
	"fmt"
)

// ClientType identifies the headless client provider.
type ClientType string

// The built-in providers. A new provider defines its type in its own package.
const (
	// ClientClaude is the Claude Code CLI client.
	ClientClaude ClientType = "claude"
	// ClientAmp is the Amp CLI client.
	ClientAmp ClientType = "amp"
	// ClientCodex is the OpenAI Codex CLI client.
	ClientCodex ClientType = "codex"
	// ClientGemini is the Gemini CLI client.
	ClientGemini ClientType = "gemini"
	// ClientOpenCode is the OpenCode CLI client.
	ClientOpenCode ClientType = "opencode"
	// ClientCursor is the Cursor Agent CLI client.
	ClientCursor ClientType = "cursor"
	// ClientMock is a mock client for testing.
	ClientMock ClientType = "mock"
)

// HeadlessClient is a factory for spawning headless AI processes.
// Implementations handle the provider-specific details of process creation
// and configuration.
type HeadlessClient interface {
	// Type returns the client type identifier.
	Type() ClientType

	// Spawn creates and starts a headless process.
	// If cfg.SessionID is set, resumes an existing session.
	// If cfg.SessionID is empty, creates a new session.
	// Context is used for cancellation and timeout control.
	Spawn(ctx context.Context, cfg Config) (HeadlessProcess, error)
}

// ErrUnknownClientType is returned when an unknown client type is requested.
var ErrUnknownClientType = fmt.Errorf("unknown client type")

// clientRegistry holds what each provider package registered.
var clientRegistry = make(map[ClientType]registration)

// RegisterClient registers a provider: the factory of its client and, through
// options, its config keys. Provider packages call it from init(); see the
// package documentation for adding a provider.
func RegisterClient(clientType ClientType, factory func() HeadlessClient, opts ...RegisterOption) {
	r := registration{factory: factory}
	for _, opt := range opts {
		opt(&r)
	}
	clientRegistry[clientType] = r
}

// NewClient creates a HeadlessClient for the given type.
// Returns ErrUnknownClientType if the type is not registered.
func NewClient(clientType ClientType) (HeadlessClient, error) {
	r, ok := clientRegistry[clientType]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownClientType, clientType)
	}
	return r.factory(), nil
}

// IsRegistered returns true if the given client type has been registered.
func IsRegistered(clientType ClientType) bool {
	_, ok := clientRegistry[clientType]
	return ok
}
