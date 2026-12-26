package gemini

// Test-only aliases for the gemini_test package, which cannot live in package gemini:
// it imports internal/orchestration/mcp, and mcp depends on providers/claude.
var (
	ConfigFromClient = configFromClient
	SetupMCPConfig   = setupMCPConfig
)
