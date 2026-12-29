// Package all registers every AI client provider. Import it for its side
// effects; a new provider adds its import here.
package all

import (
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/amp"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/claude"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/codex"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/cursor"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/gemini"
	_ "github.com/zjrosen/perles/internal/orchestration/client/providers/opencode"
)
