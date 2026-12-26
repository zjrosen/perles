package handler

import (
	"fmt"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt"
	"github.com/zjrosen/perles/internal/orchestration/v2/prompt/roles"
	"github.com/zjrosen/perles/internal/orchestration/v2/repository"
)

// FreshSessionSystemPrompt is the system prompt for a restored process whose recorded
// session cannot be resumed (D16), so its next delivery starts a new session: the role's
// default system prompt, as at spawn. A workflow's prompt overrides and a worker's agent
// type are not persisted, so the defaults are used.
func FreshSessionSystemPrompt(processID string) (string, error) {
	switch processID {
	case repository.CoordinatorID:
		systemPrompt, err := prompt.BuildCoordinatorSystemPrompt()
		if err != nil {
			return "", fmt.Errorf("building coordinator system prompt: %w", err)
		}
		return systemPrompt, nil
	case repository.ObserverID:
		return roles.ObserverSystemPrompt(), nil
	default:
		return roles.ComposeSystemPrompt(processID, roles.AgentTypeGeneric, nil), nil
	}
}

// FreshSessionNotice is prepended to the first message a fresh-session process receives,
// so the agent knows its earlier conversation is gone rather than silently missing.
func FreshSessionNotice(clientType client.ClientType) string {
	return fmt.Sprintf("[SYSTEM] Your previous session could not be resumed, so this is a new %s session "+
		"with none of your earlier conversation. Re-orient from the message below and the workflow state "+
		"(fabric_inbox, bd) before acting.\n\n", clientType)
}
