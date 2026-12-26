package integration

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
)

// testMCPServers are the MCP servers the mock session providers return.
var testMCPServers = []client.MCPServer{{Name: "perles-worker", URL: "http://localhost:1/worker/w"}}

// mockSessionProvider implements SessionProvider for testing.
type mockSessionProvider struct {
	sessionID     string
	sessionErr    error
	mcpServers    []client.MCPServer
	mcpServersErr error
	workDir       string
	clientType    client.ClientType
	clientTypeErr error
	fresh         bool
}

func (m *mockSessionProvider) GetProcessClientType(processID string) (client.ClientType, error) {
	return m.clientType, m.clientTypeErr
}

func (m *mockSessionProvider) IsFreshSession(processID string) bool {
	return m.fresh
}

func (m *mockSessionProvider) GetProcessSessionID(processID string) (string, error) {
	return m.sessionID, m.sessionErr
}

func (m *mockSessionProvider) ProcessMCPServers(processID string) ([]client.MCPServer, error) {
	return m.mcpServers, m.mcpServersErr
}

func (m *mockSessionProvider) GetWorkDir() string {
	return m.workDir
}

// slowMockSessionProvider implements SessionProvider with configurable delays for timeout testing.
type slowMockSessionProvider struct {
	sessionID  string
	mcpServers []client.MCPServer
	workDir    string
	delay      time.Duration
}

func (m *slowMockSessionProvider) GetProcessSessionID(processID string) (string, error) {
	time.Sleep(m.delay)
	return m.sessionID, nil
}

func (m *slowMockSessionProvider) ProcessMCPServers(processID string) ([]client.MCPServer, error) {
	return m.mcpServers, nil
}

func (m *slowMockSessionProvider) GetWorkDir() string {
	return m.workDir
}

func (m *slowMockSessionProvider) GetProcessClientType(processID string) (client.ClientType, error) {
	return "", nil
}

func (m *slowMockSessionProvider) IsFreshSession(processID string) bool {
	return false
}

// mockHeadlessClient implements client.HeadlessClient for testing.
type mockHeadlessClient struct {
	mock.Mock
}

func (m *mockHeadlessClient) Type() client.ClientType {
	return client.ClientMock
}

func (m *mockHeadlessClient) Spawn(ctx context.Context, cfg client.Config) (client.HeadlessProcess, error) {
	args := m.Called(ctx, cfg)
	proc := args.Get(0)
	if proc == nil {
		return nil, args.Error(1)
	}
	return proc.(client.HeadlessProcess), args.Error(1)
}

// mockHeadlessProcess implements client.HeadlessProcess for testing.
type mockHeadlessProcess struct {
	mock.Mock
}

func (m *mockHeadlessProcess) Events() <-chan client.OutputEvent {
	ch := make(chan client.OutputEvent)
	close(ch)
	return ch
}

func (m *mockHeadlessProcess) Errors() <-chan error {
	ch := make(chan error)
	close(ch)
	return ch
}

func (m *mockHeadlessProcess) SessionRef() string {
	return "mock-session"
}

func (m *mockHeadlessProcess) Status() client.ProcessStatus {
	return client.StatusRunning
}

func (m *mockHeadlessProcess) IsRunning() bool {
	return true
}

func (m *mockHeadlessProcess) WorkDir() string {
	return "/test/workdir"
}

func (m *mockHeadlessProcess) PID() int {
	return 1234
}

func (m *mockHeadlessProcess) Cancel() error {
	args := m.Called()
	return args.Error(0)
}

func (m *mockHeadlessProcess) Wait() error {
	args := m.Called()
	return args.Error(0)
}

// mockProcessResumer implements ProcessResumer for testing.
type mockProcessResumer struct {
	mock.Mock
}

func (m *mockProcessResumer) ResumeProcess(processID string, proc client.HeadlessProcess) error {
	args := m.Called(processID, proc)
	return args.Error(0)
}

func TestProcessSessionDeliverer_Deliver_Success(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test/workdir",
	}

	mockClient := &mockHeadlessClient{}
	mockProc := &mockHeadlessProcess{}
	mockResumer := &mockProcessResumer{}

	// Expect Spawn to be called with correct config
	mockClient.On("Spawn", mock.Anything, mock.MatchedBy(func(cfg client.Config) bool {
		return cfg.SessionID == "session-123" &&
			cfg.WorkDir == "/test/workdir" &&
			reflect.DeepEqual(cfg.MCPServers, testMCPServers) &&
			cfg.Prompt == "Hello worker!" &&
			cfg.SkipPermissions == true
	})).Return(mockProc, nil)

	// Expect ResumeProcess to be called
	mockResumer.On("ResumeProcess", "worker-1", mockProc).Return(nil)

	// Create deliverer with the real implementation
	extensions := map[string]any{"claude.model": "haiku"}
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, // coordinator client
		mockClient, // worker client (same for this test)
		mockClient, // observer client (same for this test)
		mockResumer,
		extensions, // coordinator extensions
		extensions, // worker extensions
		extensions, // observer extensions
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello worker!")

	// Assert
	require.NoError(t, err)
	mockClient.AssertExpectations(t)
	mockResumer.AssertExpectations(t)
}

func TestProcessSessionDeliverer_Deliver_SessionNotFound(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionErr: errors.New("process not found"),
	}

	mockClient := &mockHeadlessClient{}
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		&mockProcessResumer{},
		nil, nil, nil,
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to get session for process worker-1")
}

func TestProcessSessionDeliverer_Deliver_EmptySessionID(t *testing.T) {
	// Setup - session exists but has empty ID (worker still starting)
	sessionProvider := &mockSessionProvider{
		sessionID: "", // Empty session ID
	}

	mockClient := &mockHeadlessClient{}
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		&mockProcessResumer{},
		nil, nil, nil,
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has no session ID")
}

func TestProcessSessionDeliverer_Deliver_MCPServersError(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:     "session-123",
		mcpServersErr: errors.New("invalid MCP server port 0"),
	}

	mockClient := &mockHeadlessClient{}
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		&mockProcessResumer{},
		nil, nil, nil,
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to build MCP servers for process worker-1: invalid MCP server port 0")
	mockClient.AssertNotCalled(t, "Spawn", mock.Anything, mock.Anything)
}

func TestProcessSessionDeliverer_Deliver_SpawnError(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test",
	}

	mockClient := &mockHeadlessClient{}
	mockClient.On("Spawn", mock.Anything, mock.Anything).Return(nil, errors.New("spawn failed"))

	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		&mockProcessResumer{},
		nil, nil, nil,
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to resume session")
	mockClient.AssertExpectations(t)
}

func TestProcessSessionDeliverer_Deliver_ResumeProcessError(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test",
	}

	mockClient := &mockHeadlessClient{}
	mockProc := &mockHeadlessProcess{}
	mockResumer := &mockProcessResumer{}

	mockClient.On("Spawn", mock.Anything, mock.Anything).Return(mockProc, nil)
	mockResumer.On("ResumeProcess", "worker-1", mockProc).Return(errors.New("pool resume failed"))
	mockProc.On("Cancel").Return(nil) // Should try to cancel on failure

	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		mockResumer,
		nil, nil, nil,
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to resume process")
	mockClient.AssertExpectations(t)
	mockResumer.AssertExpectations(t)
	mockProc.AssertExpectations(t)
}

func TestProcessSessionDeliverer_Deliver_ContextCancellation(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test",
	}

	// Note: We don't need to set up mockClient.On("Spawn") because
	// the function should return early when context is cancelled BEFORE spawn

	mockClient := &mockHeadlessClient{}
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		&mockProcessResumer{},
		nil, nil, nil,
		WithDeliveryTimeout(100*time.Millisecond),
	)

	// Create already cancelled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Execute
	err := deliverer.Deliver(ctx, "worker-1", "Hello")

	// Assert - should fail due to context cancellation check before spawn
	require.Error(t, err)
	assert.Equal(t, context.Canceled, err)
}

func TestProcessSessionDeliverer_Deliver_Timeout(t *testing.T) {
	// Setup - use a slow session provider to trigger timeout
	slowSessionProvider := &slowMockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test",
		delay:      100 * time.Millisecond, // Delay longer than timeout
	}

	mockClient := &mockHeadlessClient{}
	deliverer := NewProcessSessionDeliverer(
		slowSessionProvider,
		mockClient, mockClient, mockClient,
		&mockProcessResumer{},
		nil, nil, nil,
		WithDeliveryTimeout(10*time.Millisecond), // Very short timeout
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert - should fail due to timeout exceeded before spawn
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout exceeded before spawn")
}

func TestProcessSessionDeliverer_WithDeliveryTimeout(t *testing.T) {
	// Test custom timeout option
	sessionProvider := &mockSessionProvider{}
	mockClient := &mockHeadlessClient{}

	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		nil, // resumer not used in this test
		nil, nil, nil,
		WithDeliveryTimeout(5*time.Second),
	)

	assert.Equal(t, 5*time.Second, deliverer.timeout)
}

func TestDefaultDeliveryTimeout(t *testing.T) {
	// Verify default timeout is 3 seconds as specified in acceptance criteria
	assert.Equal(t, 3*time.Second, DefaultDeliveryTimeout)
}

func TestProcessSessionDeliverer_Deliver_PassesExtensions(t *testing.T) {
	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test/workdir",
	}

	mockClient := &mockHeadlessClient{}
	mockProc := &mockHeadlessProcess{}
	mockResumer := &mockProcessResumer{}

	// Extensions to test
	testExtensions := map[string]any{
		"claude.model": "haiku",
		"amp.mode":     "smart",
	}

	// Expect Spawn to be called with Extensions in config
	mockClient.On("Spawn", mock.Anything, mock.MatchedBy(func(cfg client.Config) bool {
		// Verify extensions are present
		if cfg.Extensions == nil {
			t.Log("Extensions is nil")
			return false
		}
		// Verify model is set correctly
		model, ok := cfg.Extensions["claude.model"]
		if !ok || model != "haiku" {
			t.Logf("claude.model not found or incorrect: %v", model)
			return false
		}
		// Verify amp mode is set correctly
		mode, ok := cfg.Extensions["amp.mode"]
		if !ok || mode != "smart" {
			t.Logf("amp.mode not found or incorrect: %v", mode)
			return false
		}
		return true
	})).Return(mockProc, nil)

	// Expect ResumeProcess to be called
	mockResumer.On("ResumeProcess", "worker-1", mockProc).Return(nil)

	// Create deliverer with extensions
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		mockResumer,
		testExtensions, testExtensions, testExtensions,
	)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello worker!")

	// Assert
	require.NoError(t, err)
	mockClient.AssertExpectations(t)
	mockResumer.AssertExpectations(t)
}

func TestProcessSessionDeliverer_Deliver_ExtensionsDefensiveCopy(t *testing.T) {
	// Verify that extensions are defensively copied to prevent mutation races

	// Setup
	sessionProvider := &mockSessionProvider{
		sessionID:  "session-123",
		mcpServers: testMCPServers,
		workDir:    "/test",
	}

	mockClient := &mockHeadlessClient{}
	mockProc := &mockHeadlessProcess{}
	mockResumer := &mockProcessResumer{}

	// Original extensions
	originalExtensions := map[string]any{
		"claude.model": "haiku",
	}

	// Create deliverer
	deliverer := NewProcessSessionDeliverer(
		sessionProvider,
		mockClient, mockClient, mockClient,
		mockResumer,
		originalExtensions, originalExtensions, originalExtensions,
	)

	// Mutate the original map AFTER creating deliverer
	originalExtensions["claude.model"] = "opus"
	originalExtensions["new.key"] = "should not appear"

	// Expect Spawn to be called with ORIGINAL values (defensive copy)
	mockClient.On("Spawn", mock.Anything, mock.MatchedBy(func(cfg client.Config) bool {
		model, ok := cfg.Extensions["claude.model"]
		if !ok || model != "haiku" {
			t.Logf("Expected haiku, got: %v", model)
			return false
		}
		// Should NOT have the newly added key
		if _, exists := cfg.Extensions["new.key"]; exists {
			t.Log("new.key should not exist (defensive copy failed)")
			return false
		}
		return true
	})).Return(mockProc, nil)

	mockResumer.On("ResumeProcess", "worker-1", mockProc).Return(nil)

	// Execute
	err := deliverer.Deliver(context.Background(), "worker-1", "Hello")

	// Assert
	require.NoError(t, err)
	mockClient.AssertExpectations(t)
}
