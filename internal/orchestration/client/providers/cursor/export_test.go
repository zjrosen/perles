package cursor

// Test-only aliases for the cursor_test package, which cannot live in package cursor:
// it imports internal/orchestration/mcp, and mcp depends on providers/claude.
var (
	BuildArgs          = buildArgs
	ConfigFromClient   = configFromClient
	WriteMCPConfigFile = writeMCPConfigFile
)
