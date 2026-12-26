package codex

// Test-only aliases for the codex_test package, which cannot live in package codex:
// it imports internal/orchestration/mcp, and mcp depends on providers/claude.
var (
	BuildArgs        = buildArgs
	ConfigFromClient = configFromClient
)
