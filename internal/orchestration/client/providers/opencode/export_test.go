package opencode

// Test-only aliases for the opencode_test package, which cannot live in package opencode:
// it imports internal/orchestration/mcp, and mcp depends on providers/claude.
var (
	BuildEnv         = buildEnv
	ConfigFromClient = configFromClient
)
