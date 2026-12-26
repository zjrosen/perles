package claude

// Test-only aliases for the claude_test package, which cannot live in package claude:
// it imports internal/orchestration/mcp, and mcp depends on providers/claude.
var (
	BuildArgs        = buildArgs
	ConfigFromClient = configFromClient
)
