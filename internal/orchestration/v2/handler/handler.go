// Package handler provides the CommandHandler interface
// and result builder helpers for the v2 orchestration architecture.
package handler

import (
	"context"

	"github.com/zjrosen/perles/internal/orchestration/v2/command"
	"github.com/zjrosen/perles/internal/orchestration/v2/types"
)

// CommandHandler is an alias for types.CommandHandler.
// See types.CommandHandler for documentation.
type CommandHandler = types.CommandHandler

// HandlerFunc is an alias for types.HandlerFunc.
// See types.HandlerFunc for documentation.
type HandlerFunc = types.HandlerFunc

// ===========================================================================
// Message Delivery Interface
// ===========================================================================

// MessageDeliverer is responsible for delivering messages to processes.
// Implementations handle the actual delivery mechanism (e.g., AI resume, MCP callback).
type MessageDeliverer interface {
	// Deliver sends a message to a process.
	// Returns an error if delivery fails.
	Deliver(ctx context.Context, processID, content string) error
}

// ===========================================================================
// Result Builder Helpers
// ===========================================================================

// SuccessResult creates a successful CommandResult with optional data.
func SuccessResult(data any) *command.CommandResult {
	return &command.CommandResult{
		Success: true,
		Data:    data,
	}
}

// SuccessWithEvents creates a successful CommandResult with events to emit.
func SuccessWithEvents(data any, events ...any) *command.CommandResult {
	return &command.CommandResult{
		Success: true,
		Data:    data,
		Events:  events,
	}
}

// SuccessWithFollowUp creates a successful CommandResult with follow-up commands.
func SuccessWithFollowUp(data any, followUp ...command.Command) *command.CommandResult {
	return &command.CommandResult{
		Success:  true,
		Data:     data,
		FollowUp: followUp,
	}
}

// SuccessWithEventsAndFollowUp creates a successful CommandResult with both events and follow-up commands.
func SuccessWithEventsAndFollowUp(data any, events []any, followUp []command.Command) *command.CommandResult {
	return &command.CommandResult{
		Success:  true,
		Data:     data,
		Events:   events,
		FollowUp: followUp,
	}
}
