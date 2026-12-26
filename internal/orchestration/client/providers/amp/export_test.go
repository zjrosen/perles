package amp

// Test-only aliases for the amp_test package, which cannot live in package amp:
// it imports internal/orchestration/mcp, and mcp depends on providers/claude.
var (
	BuildArgs        = buildArgs
	ConfigFromClient = configFromClient
)
