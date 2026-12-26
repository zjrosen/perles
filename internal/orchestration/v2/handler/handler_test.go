package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zjrosen/perles/internal/orchestration/v2/command"
)

// ===========================================================================
// HandlerFunc Tests
// ===========================================================================

func TestHandlerFunc_ImplementsCommandHandler(t *testing.T) {
	// Verify HandlerFunc can be used as CommandHandler
	var _ CommandHandler = HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
		return SuccessResult(nil), nil
	})
}

func TestHandlerFunc_Handle(t *testing.T) {
	called := false
	expectedData := "test-data"

	handler := HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
		called = true
		return SuccessResult(expectedData), nil
	})

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, "coordinator")
	result, err := handler.Handle(context.Background(), cmd)

	require.True(t, called, "HandlerFunc was not called")
	require.NoError(t, err)
	require.Equal(t, expectedData, result.Data)
}

func TestHandlerFunc_HandleWithError(t *testing.T) {
	expectedErr := errors.New("handler error")

	handler := HandlerFunc(func(ctx context.Context, cmd command.Command) (*command.CommandResult, error) {
		return nil, expectedErr
	})

	cmd := command.NewSpawnProcessCommand(command.SourceInternal, "coordinator")
	result, err := handler.Handle(context.Background(), cmd)

	require.Equal(t, expectedErr, err)
	require.Nil(t, result)
}

// ===========================================================================
// Result Builder Tests
// ===========================================================================

func TestSuccessResult(t *testing.T) {
	data := "test-data"
	result := SuccessResult(data)

	require.True(t, result.Success, "expected Success to be true")
	require.Equal(t, data, result.Data)
	require.Nil(t, result.Error)
	require.Empty(t, result.Events)
	require.Empty(t, result.FollowUp)
}

func TestSuccessResult_NilData(t *testing.T) {
	result := SuccessResult(nil)

	require.True(t, result.Success, "expected Success to be true")
	require.Nil(t, result.Data)
}

func TestSuccessWithEvents(t *testing.T) {
	data := "event-data"
	event1 := "event1"
	event2 := struct{ Name string }{"event2"}

	result := SuccessWithEvents(data, event1, event2)

	require.True(t, result.Success, "expected Success to be true")
	require.Equal(t, data, result.Data)
	require.Len(t, result.Events, 2)
	require.Equal(t, event1, result.Events[0])
	require.Equal(t, event2, result.Events[1])
	require.Empty(t, result.FollowUp)
}

func TestSuccessWithEvents_NoEvents(t *testing.T) {
	result := SuccessWithEvents("data")

	require.True(t, result.Success, "expected Success to be true")
	require.Empty(t, result.Events)
}

func TestSuccessWithFollowUp(t *testing.T) {
	data := "followup-data"
	followUp1 := command.NewSpawnProcessCommand(command.SourceInternal, "worker")
	followUp2 := command.NewRetireProcessCommand(command.SourceInternal, "worker-1", "reason")

	result := SuccessWithFollowUp(data, followUp1, followUp2)

	require.True(t, result.Success, "expected Success to be true")
	require.Equal(t, data, result.Data)
	require.Len(t, result.FollowUp, 2)
	require.Equal(t, followUp1, result.FollowUp[0])
	require.Equal(t, followUp2, result.FollowUp[1])
	require.Empty(t, result.Events)
}

func TestSuccessWithFollowUp_NoFollowUp(t *testing.T) {
	result := SuccessWithFollowUp("data")

	require.True(t, result.Success, "expected Success to be true")
	require.Empty(t, result.FollowUp)
}

func TestSuccessWithEventsAndFollowUp(t *testing.T) {
	data := "combined-data"
	events := []any{"event1", "event2"}
	followUp := []command.Command{
		command.NewSpawnProcessCommand(command.SourceInternal, "worker"),
	}

	result := SuccessWithEventsAndFollowUp(data, events, followUp)

	require.True(t, result.Success, "expected Success to be true")
	require.Equal(t, data, result.Data)
	require.Len(t, result.Events, 2)
	require.Len(t, result.FollowUp, 1)
}
