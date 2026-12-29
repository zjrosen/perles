package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/client"
	"github.com/zjrosen/perles/internal/orchestration/v2/process"
)

func TestValidateColumns_Empty(t *testing.T) {
	err := ValidateColumns(nil)
	require.NoError(t, err, "empty columns should be valid (uses defaults)")
}

func TestValidateColumns_Valid(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Todo", Query: "status = open"},
		{Name: "In Progress", Query: "status = in_progress"},
		{Name: "Done", Query: "status = closed"},
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

func TestValidateColumns_MissingQuery(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "All Issues", Query: ""}, // Missing query
	}
	err := ValidateColumns(cols)
	require.Error(t, err)
	require.Contains(t, err.Error(), "query is required")
}

func TestValidateColumns_ValidComplexQuery(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Active", Query: "status in (open, in_progress)"},
		{Name: "Done", Query: "status = closed"},
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

func TestValidateColumns_MissingName(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "", Query: "status = open"},
	}
	err := ValidateColumns(cols)
	require.Error(t, err)
	require.Contains(t, err.Error(), "column 0: name is required")
}

func TestValidateColumns_SecondColumnMissingQuery(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Good", Query: "status = open"},
		{Name: "Bad", Query: ""},
	}
	err := ValidateColumns(cols)
	require.Error(t, err)
	require.Contains(t, err.Error(), "column 1")
	require.Contains(t, err.Error(), "query is required")
}

func TestDefaultColumns(t *testing.T) {
	cols := DefaultColumns()
	require.Len(t, cols, 5)

	require.Equal(t, "Blocked", cols[0].Name)
	require.Equal(t, "status = open and blocked = true", cols[0].Query)

	require.Equal(t, "Deferred", cols[1].Name)
	require.Equal(t, "status = deferred or status = open and defer_until > now", cols[1].Query)

	require.Equal(t, "Ready", cols[2].Name)
	require.Equal(t, "status = open and ready = true", cols[2].Query)

	require.Equal(t, "In Progress", cols[3].Name)
	require.Equal(t, "status = in_progress", cols[3].Query)

	require.Equal(t, "Closed", cols[4].Name)
	require.Equal(t, "status = closed", cols[4].Query)
}

func TestDefaults(t *testing.T) {
	cfg := Defaults()

	require.Len(t, cfg.Views, 1)
	require.Equal(t, "Default", cfg.Views[0].Name)
	require.Len(t, cfg.Views[0].Columns, 5)
}

func TestDefaultViews(t *testing.T) {
	views := DefaultViews()
	require.Len(t, views, 1)
	require.Equal(t, "Default", views[0].Name)
	require.Len(t, views[0].Columns, 5)
}

func TestConfig_GetColumns(t *testing.T) {
	cfg := Defaults()
	cols := cfg.GetColumns()
	require.Len(t, cols, 5)
	require.Equal(t, "Blocked", cols[0].Name)
}

func TestConfig_GetColumns_Empty(t *testing.T) {
	cfg := Config{} // No views
	cols := cfg.GetColumns()
	// Should return defaults
	require.Len(t, cols, 5)
}

func TestConfig_GetViews(t *testing.T) {
	cfg := Config{
		Views: []ViewConfig{
			{Name: "Custom", Columns: []ColumnConfig{{Name: "Col1", Query: "status = open"}}},
		},
	}
	views := cfg.GetViews()
	require.Len(t, views, 1)
	require.Equal(t, "Custom", views[0].Name)
}

func TestConfig_GetViews_Empty(t *testing.T) {
	cfg := Config{} // No views
	views := cfg.GetViews()
	// Should return defaults
	require.Len(t, views, 1)
	require.Equal(t, "Default", views[0].Name)
	require.Len(t, views[0].Columns, 5)
}

func TestConfig_SetColumns(t *testing.T) {
	cfg := Defaults()
	newCols := []ColumnConfig{{Name: "Test", Query: "status = open"}}
	cfg.SetColumns(newCols)

	require.Len(t, cfg.Views[0].Columns, 1)
	require.Equal(t, "Test", cfg.Views[0].Columns[0].Name)
}

func TestConfig_SetColumns_NoViews(t *testing.T) {
	cfg := Config{} // No views
	newCols := []ColumnConfig{{Name: "Test", Query: "status = open"}}
	cfg.SetColumns(newCols)

	require.Len(t, cfg.Views, 1)
	require.Equal(t, "Default", cfg.Views[0].Name)
	require.Len(t, cfg.Views[0].Columns, 1)
}

func TestValidateViews_Empty(t *testing.T) {
	err := ValidateViews(nil)
	require.NoError(t, err, "empty views should be valid (uses defaults)")
}

func TestValidateViews_Valid(t *testing.T) {
	views := []ViewConfig{
		{
			Name: "Test",
			Columns: []ColumnConfig{
				{Name: "Open", Query: "status = open"},
			},
		},
	}
	err := ValidateViews(views)
	require.NoError(t, err)
}

func TestValidateViews_MissingName(t *testing.T) {
	views := []ViewConfig{
		{
			Name: "",
			Columns: []ColumnConfig{
				{Name: "Open", Query: "status = open"},
			},
		},
	}
	err := ValidateViews(views)
	require.Error(t, err)
	require.Contains(t, err.Error(), "view 0: name is required")
}

func TestValidateViews_EmptyColumns(t *testing.T) {
	// Empty columns array is valid - will show empty state UI
	views := []ViewConfig{
		{
			Name:    "Empty",
			Columns: []ColumnConfig{},
		},
	}
	err := ValidateViews(views)
	require.NoError(t, err)
}

func TestValidateViews_InvalidColumn(t *testing.T) {
	views := []ViewConfig{
		{
			Name: "Bad",
			Columns: []ColumnConfig{
				{Name: "Missing Query", Query: ""},
			},
		},
	}
	err := ValidateViews(views)
	require.Error(t, err)
	require.Contains(t, err.Error(), "query is required")
}

func TestConfig_GetColumnsForView(t *testing.T) {
	cfg := Config{
		Views: []ViewConfig{
			{Name: "View1", Columns: []ColumnConfig{{Name: "Col1", Query: "q1"}}},
			{Name: "View2", Columns: []ColumnConfig{{Name: "Col2", Query: "q2"}}},
		},
	}

	cols0 := cfg.GetColumnsForView(0)
	require.Len(t, cols0, 1)
	require.Equal(t, "Col1", cols0[0].Name)

	cols1 := cfg.GetColumnsForView(1)
	require.Len(t, cols1, 1)
	require.Equal(t, "Col2", cols1[0].Name)
}

func TestConfig_GetColumnsForView_OutOfRange(t *testing.T) {
	cfg := Config{
		Views: []ViewConfig{
			{Name: "View1", Columns: []ColumnConfig{{Name: "Col1", Query: "q1"}}},
		},
	}

	// Out of range should return defaults
	cols := cfg.GetColumnsForView(5)
	require.Len(t, cols, 5) // DefaultColumns has 5
}

func TestConfig_SetColumnsForView(t *testing.T) {
	cfg := Config{
		Views: []ViewConfig{
			{Name: "View1", Columns: []ColumnConfig{{Name: "Col1", Query: "q1"}}},
			{Name: "View2", Columns: []ColumnConfig{{Name: "Col2", Query: "q2"}}},
		},
	}

	newCols := []ColumnConfig{{Name: "Updated", Query: "updated"}}
	cfg.SetColumnsForView(1, newCols)

	// View1 unchanged
	require.Equal(t, "Col1", cfg.Views[0].Columns[0].Name)
	// View2 updated
	require.Equal(t, "Updated", cfg.Views[1].Columns[0].Name)
}

func TestConfig_SetColumnsForView_OutOfRange(t *testing.T) {
	cfg := Config{
		Views: []ViewConfig{
			{Name: "View1", Columns: []ColumnConfig{{Name: "Col1", Query: "q1"}}},
		},
	}

	newCols := []ColumnConfig{{Name: "Updated", Query: "updated"}}
	cfg.SetColumnsForView(5, newCols) // Out of range - should do nothing

	// Original unchanged
	require.Equal(t, "Col1", cfg.Views[0].Columns[0].Name)
}

// Tests for tree column type support

func TestValidateColumns_TreeType_Valid(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Dependencies", Type: "tree", IssueID: "bd-123"},
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

func TestValidateColumns_TreeType_MissingIssueID(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Dependencies", Type: "tree", IssueID: ""},
	}
	err := ValidateColumns(cols)
	require.Error(t, err)
	require.Contains(t, err.Error(), "issue_id is required for tree columns")
}

func TestValidateColumns_BQLType_Explicit(t *testing.T) {
	// Explicit type=bql should work the same as no type
	cols := []ColumnConfig{
		{Name: "Open", Type: "bql", Query: "status = open"},
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

func TestValidateColumns_BQLType_MissingQuery(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Open", Type: "bql", Query: ""},
	}
	err := ValidateColumns(cols)
	require.Error(t, err)
	require.Contains(t, err.Error(), "query is required for bql columns")
}

func TestValidateColumns_BackwardCompatibility_NoType(t *testing.T) {
	// Configs without Type field should default to bql behavior
	cols := []ColumnConfig{
		{Name: "Todo", Query: "status = open"},
		{Name: "In Progress", Query: "status = in_progress"},
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

func TestValidateColumns_InvalidType(t *testing.T) {
	cols := []ColumnConfig{
		{Name: "Bad", Type: "invalid", Query: "status = open"},
	}
	err := ValidateColumns(cols)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid type \"invalid\"")
}

func TestValidateColumns_MixedTypes(t *testing.T) {
	// Mixed bql and tree columns in the same view
	cols := []ColumnConfig{
		{Name: "Open", Type: "bql", Query: "status = open"},
		{Name: "Dependencies", Type: "tree", IssueID: "bd-123"},
		{Name: "Closed", Query: "status = closed"}, // No type = bql
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

func TestValidateColumns_TreeWithMode(t *testing.T) {
	// TreeMode field is optional (defaults in usage, not validation)
	cols := []ColumnConfig{
		{Name: "Deps Mode", Type: "tree", IssueID: "bd-123", TreeMode: "deps"},
		{Name: "Child Mode", Type: "tree", IssueID: "bd-456", TreeMode: "child"},
		{Name: "Default Mode", Type: "tree", IssueID: "bd-789"}, // No tree_mode
	}
	err := ValidateColumns(cols)
	require.NoError(t, err)
}

// Tests for orchestration config validation

func TestValidateOrchestration_Empty(t *testing.T) {
	// Empty config should be valid (uses defaults)
	err := ValidateOrchestration(OrchestrationConfig{})
	require.NoError(t, err)
}

// Turn limits: 0 disables a limit and is valid; a negative value is an error naming the key.
func TestValidateOrchestration_TurnLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg     OrchestrationConfig
		wantKey string // "" for valid
	}{
		"defaults":         {cfg: Defaults().Orchestration},
		"both zero":        {cfg: OrchestrationConfig{}},
		"both set":         {cfg: OrchestrationConfig{TurnIdleTimeout: 5 * time.Minute, TurnMaxDuration: time.Hour}},
		"negative idle":    {cfg: OrchestrationConfig{TurnIdleTimeout: -time.Second}, wantKey: "orchestration.turn_idle_timeout"},
		"negative max":     {cfg: OrchestrationConfig{TurnMaxDuration: -time.Minute}, wantKey: "orchestration.turn_max_duration"},
		"negative max too": {cfg: OrchestrationConfig{TurnIdleTimeout: time.Minute, TurnMaxDuration: -1}, wantKey: "orchestration.turn_max_duration"},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateOrchestration(tc.cfg)
			if tc.wantKey == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantKey)
			require.Contains(t, err.Error(), "must not be negative")
		})
	}
}

func TestOrchestrationConfig_TurnTimeouts(t *testing.T) {
	require.Equal(t, process.TurnTimeouts{Idle: 15 * time.Minute},
		Defaults().Orchestration.TurnTimeouts(), "defaults: 15m idle, no max")
	require.Equal(t, process.TurnTimeouts{Idle: 2 * time.Minute, Max: time.Hour},
		OrchestrationConfig{TurnIdleTimeout: 2 * time.Minute, TurnMaxDuration: time.Hour}.TurnTimeouts())
	require.Equal(t, process.TurnTimeouts{}, OrchestrationConfig{}.TurnTimeouts(), "zero disables both")
}

func TestDefaults_TurnLimits(t *testing.T) {
	orch := Defaults().Orchestration
	require.Equal(t, 15*time.Minute, orch.TurnIdleTimeout)
	require.Equal(t, DefaultTurnIdleTimeout, orch.TurnIdleTimeout)
	require.Zero(t, orch.TurnMaxDuration, "turn_max_duration is off by default")
}

func TestValidateOrchestration_ValidClaude(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "claude",
		Providers: client.Settings{
			"claude": map[string]any{"model": "sonnet"},
		},
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_ValidAmp(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "amp",
		Providers: client.Settings{
			"amp": map[string]any{"model": "opus", "mode": "smart"},
		},
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_InvalidClient(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "invalid",
	}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orchestration.client must be")
	require.Contains(t, err.Error(), "gemini") // Verify gemini is mentioned as valid option
}

func TestValidateOrchestration_ValidGemini(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "gemini",
		Providers: client.Settings{
			"gemini": map[string]any{"model": "gemini-2.5-pro"},
		},
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_ValidOpencode(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "opencode",
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_ValidClaudeModels(t *testing.T) {
	models := []string{"sonnet", "opus", "haiku"}
	for _, model := range models {
		cfg := OrchestrationConfig{
			Client: "claude",
			Providers: client.Settings{
				"claude": map[string]any{"model": model},
			},
		}
		err := ValidateOrchestration(cfg)
		require.NoError(t, err, "model %q should be valid", model)
	}
}

func TestValidateOrchestration_ValidAmpModels(t *testing.T) {
	models := []string{"opus", "sonnet"}
	for _, model := range models {
		cfg := OrchestrationConfig{
			Client: "amp",
			Providers: client.Settings{
				"amp": map[string]any{"model": model},
			},
		}
		err := ValidateOrchestration(cfg)
		require.NoError(t, err, "model %q should be valid", model)
	}
}

func TestValidateOrchestration_InvalidAmpMode(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "amp",
		Providers: client.Settings{
			"amp": map[string]any{"mode": "invalid"},
		},
	}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orchestration.amp.mode must be")
}

func TestValidateOrchestration_ValidAmpModes(t *testing.T) {
	modes := []string{"free", "rush", "smart"}
	for _, mode := range modes {
		cfg := OrchestrationConfig{
			Client: "amp",
			Providers: client.Settings{
				"amp": map[string]any{"mode": mode},
			},
		}
		err := ValidateOrchestration(cfg)
		require.NoError(t, err, "mode %q should be valid", mode)
	}
}

func TestValidateOrchestration_ValidCoordinatorClient(t *testing.T) {
	clients := []string{"claude", "amp", "codex", "gemini", "opencode", "cursor"}
	for _, c := range clients {
		t.Run(c, func(t *testing.T) {
			cfg := OrchestrationConfig{CoordinatorClient: c}
			err := ValidateOrchestration(cfg)
			require.NoError(t, err)
		})
	}
}

func TestValidateOrchestration_InvalidCoordinatorClient(t *testing.T) {
	cfg := OrchestrationConfig{CoordinatorClient: "invalid"}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orchestration.coordinator_client must be one of")
	require.Contains(t, err.Error(), "invalid")
}

func TestValidateOrchestration_ValidWorkerClient(t *testing.T) {
	clients := []string{"claude", "amp", "codex", "gemini", "opencode", "cursor"}
	for _, c := range clients {
		t.Run(c, func(t *testing.T) {
			cfg := OrchestrationConfig{WorkerClient: c}
			err := ValidateOrchestration(cfg)
			require.NoError(t, err)
		})
	}
}

func TestValidateOrchestration_InvalidWorkerClient(t *testing.T) {
	cfg := OrchestrationConfig{WorkerClient: "invalid"}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orchestration.worker_client must be one of")
	require.Contains(t, err.Error(), "invalid")
}

func TestValidateOrchestration_ValidObserverClient(t *testing.T) {
	clients := []string{"claude", "amp", "codex", "gemini", "opencode", "cursor"}
	for _, c := range clients {
		t.Run(c, func(t *testing.T) {
			cfg := OrchestrationConfig{ObserverClient: c}
			err := ValidateOrchestration(cfg)
			require.NoError(t, err)
		})
	}
}

func TestValidateOrchestration_InvalidObserverClient(t *testing.T) {
	cfg := OrchestrationConfig{ObserverClient: "invalid"}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "orchestration.observer_client must be one of")
	require.Contains(t, err.Error(), "invalid")
}

func TestValidateOrchestration_MixedClientConfigs(t *testing.T) {
	cfg := OrchestrationConfig{
		Client:            "claude",
		CoordinatorClient: "amp",
		WorkerClient:      "codex",
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_InvalidClientButValidCoordinatorWorker(t *testing.T) {
	cfg := OrchestrationConfig{
		Client:            "invalid",
		CoordinatorClient: "claude",
		WorkerClient:      "amp",
	}
	err := ValidateOrchestration(cfg)
	require.Error(t, err, "invalid Client should still fail validation")
	require.Contains(t, err.Error(), "orchestration.client")
}

func TestOrchestrationConfig_GeminiField(t *testing.T) {
	// Verify OrchestrationConfig includes Gemini field
	cfg := OrchestrationConfig{
		Client: "gemini",
		Providers: client.Settings{
			"gemini": map[string]any{
				"model": "gemini-2.5-pro",
			},
		},
	}
	require.Equal(t, "gemini-2.5-pro", cfg.Providers.String("gemini.model"))
}

func TestValidateOrchestration_ValidGeminiModels(t *testing.T) {
	models := []string{"gemini-2.5-pro", "gemini-2.5-flash"}
	for _, model := range models {
		cfg := OrchestrationConfig{
			Client: "gemini",
			Providers: client.Settings{
				"gemini": map[string]any{"model": model},
			},
		}
		err := ValidateOrchestration(cfg)
		require.NoError(t, err, "model %q should be valid", model)
	}
}

func TestOrchestrationConfig_OpenCodeField(t *testing.T) {
	// Verify OrchestrationConfig includes OpenCode field
	cfg := OrchestrationConfig{
		Client: "opencode",
		Providers: client.Settings{
			"opencode": map[string]any{
				"model": "anthropic/claude-sonnet-4",
			},
		},
	}
	require.Equal(t, "anthropic/claude-sonnet-4", cfg.Providers.String("opencode.model"))
}

func TestValidateOrchestration_ValidOpenCodeModels(t *testing.T) {
	models := []string{"anthropic/claude-opus-5-5", "anthropic/claude-sonnet-4", "openai/gpt-4o"}
	for _, model := range models {
		cfg := OrchestrationConfig{
			Client: "opencode",
			Providers: client.Settings{
				"opencode": map[string]any{"model": model},
			},
		}
		err := ValidateOrchestration(cfg)
		require.NoError(t, err, "model %q should be valid", model)
	}
}

func TestDefaults_Orchestration(t *testing.T) {
	cfg := Defaults()

	require.Empty(t, cfg.Orchestration.Client, "legacy Client field should be empty")
	require.Equal(t, "claude", cfg.Orchestration.CoordinatorClient)
	require.Equal(t, "claude", cfg.Orchestration.WorkerClient)
	require.Equal(t, "claude-opus-5-5", cfg.Orchestration.Providers.String("claude.model"))
	require.Equal(t, "opus", cfg.Orchestration.Providers.String("amp.model"))
	require.Equal(t, "smart", cfg.Orchestration.Providers.String("amp.mode"))
}

// Tests for workflow config validation

func TestValidateWorkflows_Empty(t *testing.T) {
	// Empty workflows should be valid
	err := ValidateWorkflows(nil)
	require.NoError(t, err)
}

func TestValidateWorkflows_ValidWithNameOnly(t *testing.T) {
	// Name only is valid (for disabling built-ins)
	workflows := []WorkflowConfig{
		{Name: "Debate"},
	}
	err := ValidateWorkflows(workflows)
	require.NoError(t, err)
}

func TestValidateWorkflows_ValidWithAllFields(t *testing.T) {
	enabled := true
	workflows := []WorkflowConfig{
		{
			Name:        "Code Review",
			Description: "Multi-perspective code review",
			Enabled:     &enabled,
		},
	}
	err := ValidateWorkflows(workflows)
	require.NoError(t, err)
}

func TestValidateWorkflows_MultipleWorkflows(t *testing.T) {
	enabled := false
	workflows := []WorkflowConfig{
		{Name: "Code Review"},
		{Name: "Debate", Enabled: &enabled},
		{Name: "Research", Description: "Custom research workflow"},
	}
	err := ValidateWorkflows(workflows)
	require.NoError(t, err)
}

func TestValidateOrchestration_WithValidWorkflows(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "claude",
		Workflows: []WorkflowConfig{
			{Name: "Code Review"},
		},
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

// Tests for WorkflowConfig.IsEnabled

func TestWorkflowConfig_IsEnabled_NilEnabled(t *testing.T) {
	// nil Enabled should default to true
	wf := WorkflowConfig{Name: "Test"}
	require.True(t, wf.IsEnabled())
}

func TestWorkflowConfig_IsEnabled_True(t *testing.T) {
	enabled := true
	wf := WorkflowConfig{Name: "Test", Enabled: &enabled}
	require.True(t, wf.IsEnabled())
}

func TestWorkflowConfig_IsEnabled_False(t *testing.T) {
	enabled := false
	wf := WorkflowConfig{Name: "Test", Enabled: &enabled}
	require.False(t, wf.IsEnabled())
}

// Tests for CommunityWorkflows config field

func TestConfig_CommunityWorkflows_ParsedFromYAML(t *testing.T) {
	cfg := loadConfigFromYAML(t, `
orchestration:
  community_workflows:
    - "code-review"
    - "security-audit"
`)
	require.Equal(t, []string{"code-review", "security-audit"}, cfg.Orchestration.CommunityWorkflows)
}

func TestConfig_CommunityWorkflows_EmptyList(t *testing.T) {
	cfg := loadConfigFromYAML(t, `
orchestration:
  community_workflows: []
`)
	require.NotNil(t, cfg.Orchestration.CommunityWorkflows)
	require.Empty(t, cfg.Orchestration.CommunityWorkflows)
}

func TestConfig_CommunityWorkflows_Omitted(t *testing.T) {
	cfg := loadConfigFromYAML(t, `
orchestration:
  client: "claude"
`)
	require.Nil(t, cfg.Orchestration.CommunityWorkflows)
}

func TestOrchestrationConfig_CommunityWorkflowsField(t *testing.T) {
	cfg := OrchestrationConfig{
		CommunityWorkflows: []string{"workflow-a", "workflow-b"},
	}
	require.Equal(t, []string{"workflow-a", "workflow-b"}, cfg.CommunityWorkflows)
}

func TestOrchestrationConfig_CommunityWorkflowsFieldStruct(t *testing.T) {
	cfgType := reflect.TypeOf(OrchestrationConfig{})

	field, ok := cfgType.FieldByName("CommunityWorkflows")
	require.True(t, ok, "OrchestrationConfig should have CommunityWorkflows field")
	require.Equal(t, reflect.Slice, field.Type.Kind(), "CommunityWorkflows should be a slice")
	require.Equal(t, reflect.String, field.Type.Elem().Kind(), "CommunityWorkflows should be a slice of strings")
	require.Equal(t, "community_workflows", field.Tag.Get("mapstructure"))
}

// Tests for VimMode UI config

func TestDefaults_VimModeDisabled(t *testing.T) {
	cfg := Defaults()
	require.False(t, cfg.UI.VimMode, "VimMode should be disabled by default")
}

func TestUIConfig_VimModeExplicit(t *testing.T) {
	// Test that VimMode can be explicitly set to true
	cfg := UIConfig{
		ShowCounts:    true,
		ShowStatusBar: true,
		VimMode:       true,
	}
	require.True(t, cfg.VimMode)
}

func TestUIConfig_VimModeZeroValue(t *testing.T) {
	// Test that zero value UIConfig has VimMode as false
	cfg := UIConfig{}
	require.False(t, cfg.VimMode)
}

// Tests for ThemeConfig.FlattenedColors

func TestThemeConfig_FlattenedColors_Nil(t *testing.T) {
	cfg := ThemeConfig{}
	result := cfg.FlattenedColors()
	require.NotNil(t, result)
	require.Empty(t, result)
}

func TestThemeConfig_FlattenedColors_FlatKeys(t *testing.T) {
	// Already flat keys (quoted in YAML) should pass through
	cfg := ThemeConfig{
		Colors: map[string]any{
			"text.primary": "#FF0000",
			"status.error": "#00FF00",
		},
	}
	result := cfg.FlattenedColors()
	require.Len(t, result, 2)
	require.Equal(t, "#FF0000", result["text.primary"])
	require.Equal(t, "#00FF00", result["status.error"])
}

func TestThemeConfig_FlattenedColors_NestedKeys(t *testing.T) {
	// Nested structure (natural YAML) should be flattened
	cfg := ThemeConfig{
		Colors: map[string]any{
			"text": map[string]any{
				"primary":   "#FF0000",
				"secondary": "#00FF00",
			},
			"status": map[string]any{
				"error": "#0000FF",
			},
		},
	}
	result := cfg.FlattenedColors()
	require.Len(t, result, 3)
	require.Equal(t, "#FF0000", result["text.primary"])
	require.Equal(t, "#00FF00", result["text.secondary"])
	require.Equal(t, "#0000FF", result["status.error"])
}

func TestThemeConfig_FlattenedColors_DeeplyNested(t *testing.T) {
	// Deeply nested structure (e.g., button.primary.bg)
	cfg := ThemeConfig{
		Colors: map[string]any{
			"button": map[string]any{
				"primary": map[string]any{
					"bg":    "#FF0000",
					"focus": "#00FF00",
				},
			},
		},
	}
	result := cfg.FlattenedColors()
	require.Len(t, result, 2)
	require.Equal(t, "#FF0000", result["button.primary.bg"])
	require.Equal(t, "#00FF00", result["button.primary.focus"])
}

func TestThemeConfig_FlattenedColors_Mixed(t *testing.T) {
	// Mix of flat and nested keys
	cfg := ThemeConfig{
		Colors: map[string]any{
			"spinner": "#AABBCC", // Flat (no dots)
			"text": map[string]any{
				"primary": "#FF0000",
			},
		},
	}
	result := cfg.FlattenedColors()
	require.Len(t, result, 2)
	require.Equal(t, "#AABBCC", result["spinner"])
	require.Equal(t, "#FF0000", result["text.primary"])
}

func TestThemeConfig_FlattenedColors_MapAnyAny(t *testing.T) {
	// YAML sometimes produces map[any]any - should be handled
	cfg := ThemeConfig{
		Colors: map[string]any{
			"text": map[any]any{
				"primary": "#FF0000",
			},
		},
	}
	result := cfg.FlattenedColors()
	require.Len(t, result, 1)
	require.Equal(t, "#FF0000", result["text.primary"])
}

// Tests for TracingConfig

func TestTracingConfig_Defaults(t *testing.T) {
	cfg := Defaults()
	tracing := cfg.Orchestration.Tracing

	require.False(t, tracing.Enabled, "Tracing should be disabled by default")
	require.Equal(t, "file", tracing.Exporter, "Default exporter should be 'file'")
	require.Equal(t, DefaultTracesFilePath(), tracing.FilePath, "Default FilePath should be the default traces file")
	require.Equal(t, "localhost:4317", tracing.OTLPEndpoint, "Default OTLP endpoint should be localhost:4317")
	require.Equal(t, 1.0, tracing.SampleRate, "Default sample rate should be 1.0")
}

func TestValidateTracing_Empty(t *testing.T) {
	// Empty config should be valid (disabled by default)
	err := ValidateTracing(TracingConfig{})
	require.NoError(t, err)
}

func TestValidateTracing_DisabledWithEmptyFilePath(t *testing.T) {
	// Disabled tracing with file exporter but no file path is valid
	cfg := TracingConfig{
		Enabled:  false,
		Exporter: "file",
		FilePath: "",
	}
	err := ValidateTracing(cfg)
	require.NoError(t, err)
}

func TestValidateTracing_EnabledFileExporter_RequiresFilePath(t *testing.T) {
	cfg := TracingConfig{
		Enabled:    true,
		Exporter:   "file",
		FilePath:   "",
		SampleRate: 1.0,
	}
	err := ValidateTracing(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "file_path is required when exporter is \"file\"")
}

func TestValidateTracing_EnabledFileExporter_ValidWithFilePath(t *testing.T) {
	cfg := TracingConfig{
		Enabled:    true,
		Exporter:   "file",
		FilePath:   "/tmp/traces.jsonl",
		SampleRate: 1.0,
	}
	err := ValidateTracing(cfg)
	require.NoError(t, err)
}

func TestValidateTracing_EnabledOTLPExporter_RequiresEndpoint(t *testing.T) {
	cfg := TracingConfig{
		Enabled:      true,
		Exporter:     "otlp",
		OTLPEndpoint: "",
		SampleRate:   1.0,
	}
	err := ValidateTracing(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "otlp_endpoint is required when exporter is \"otlp\"")
}

func TestValidateTracing_EnabledOTLPExporter_ValidWithEndpoint(t *testing.T) {
	cfg := TracingConfig{
		Enabled:      true,
		Exporter:     "otlp",
		OTLPEndpoint: "localhost:4317",
		SampleRate:   1.0,
	}
	err := ValidateTracing(cfg)
	require.NoError(t, err)
}

func TestValidateTracing_InvalidSampleRate_TooLow(t *testing.T) {
	cfg := TracingConfig{
		SampleRate: -0.1,
	}
	err := ValidateTracing(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "sample_rate must be between 0.0 and 1.0")
}

func TestValidateTracing_InvalidSampleRate_TooHigh(t *testing.T) {
	cfg := TracingConfig{
		SampleRate: 1.5,
	}
	err := ValidateTracing(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "sample_rate must be between 0.0 and 1.0")
}

func TestValidateTracing_ValidSampleRate_Boundaries(t *testing.T) {
	// Test boundary values
	testCases := []float64{0.0, 0.5, 1.0}
	for _, rate := range testCases {
		cfg := TracingConfig{
			SampleRate: rate,
		}
		err := ValidateTracing(cfg)
		require.NoError(t, err, "sample rate %v should be valid", rate)
	}
}

func TestValidateTracing_InvalidExporter(t *testing.T) {
	cfg := TracingConfig{
		Exporter: "invalid",
	}
	err := ValidateTracing(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exporter must be \"none\", \"file\", \"stdout\", or \"otlp\"")
}

func TestValidateTracing_ValidExporters(t *testing.T) {
	exporters := []string{"none", "file", "stdout", "otlp"}
	for _, exporter := range exporters {
		cfg := TracingConfig{
			Enabled:      false, // Disable to avoid path requirements
			Exporter:     exporter,
			SampleRate:   1.0,
			FilePath:     "/tmp/traces.jsonl", // Provide just in case
			OTLPEndpoint: "localhost:4317",
		}
		err := ValidateTracing(cfg)
		require.NoError(t, err, "exporter %q should be valid", exporter)
	}
}

func TestValidateTracing_StdoutExporter_NoPathRequired(t *testing.T) {
	cfg := TracingConfig{
		Enabled:    true,
		Exporter:   "stdout",
		SampleRate: 1.0,
	}
	err := ValidateTracing(cfg)
	require.NoError(t, err)
}

func TestValidateTracing_NoneExporter_NoPathRequired(t *testing.T) {
	cfg := TracingConfig{
		Enabled:    true,
		Exporter:   "none",
		SampleRate: 1.0,
	}
	err := ValidateTracing(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_WithValidTracing(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "claude",
		Tracing: TracingConfig{
			Enabled:    true,
			Exporter:   "file",
			FilePath:   "/tmp/traces.jsonl",
			SampleRate: 1.0,
		},
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_WithInvalidTracing(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "claude",
		Tracing: TracingConfig{
			Enabled:    true,
			Exporter:   "file",
			FilePath:   "", // Missing required file path
			SampleRate: 1.0,
		},
	}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "file_path is required")
}

func TestDefaultTracesFilePath(t *testing.T) {
	// Just verify it returns a non-empty path (actual path depends on system)
	path := DefaultTracesFilePath()
	require.NotEmpty(t, path, "DefaultTracesFilePath should return a path")
	require.Contains(t, path, "traces.jsonl", "Path should contain traces.jsonl")
	require.Contains(t, path, "perles", "Path should contain perles")
}

func TestTracingConfig_ZeroValue(t *testing.T) {
	// Test that zero value TracingConfig has expected defaults
	cfg := TracingConfig{}
	require.False(t, cfg.Enabled, "Enabled zero value should be false")
	require.Empty(t, cfg.Exporter, "Exporter zero value should be empty")
	require.Empty(t, cfg.FilePath, "FilePath zero value should be empty")
	require.Empty(t, cfg.OTLPEndpoint, "OTLPEndpoint zero value should be empty")
	require.Equal(t, 0.0, cfg.SampleRate, "SampleRate zero value should be 0.0")
}

func TestOrchestrationConfig_TracingField(t *testing.T) {
	// Verify OrchestrationConfig includes Tracing field
	cfg := OrchestrationConfig{
		Client: "claude",
		Tracing: TracingConfig{
			Enabled:    true,
			Exporter:   "stdout",
			SampleRate: 0.5,
		},
	}
	require.True(t, cfg.Tracing.Enabled)
	require.Equal(t, "stdout", cfg.Tracing.Exporter)
	require.Equal(t, 0.5, cfg.Tracing.SampleRate)
}

// Tests for SessionStorageConfig

func TestDefaultSessionStorageBaseDir(t *testing.T) {
	// Verify it returns a path containing .perles/sessions
	path := DefaultSessionStorageBaseDir()
	require.NotEmpty(t, path, "DefaultSessionStorageBaseDir should return a path")
	require.Contains(t, path, ".perles", "Path should contain .perles")
	require.Contains(t, path, "sessions", "Path should contain sessions")
}

func TestSessionStorageConfig_Defaults(t *testing.T) {
	cfg := Defaults()
	storage := cfg.Orchestration.SessionStorage

	// BaseDir should be set to the default
	require.NotEmpty(t, storage.BaseDir, "BaseDir should be set in defaults")
	require.Contains(t, storage.BaseDir, ".perles", "Default BaseDir should contain .perles")
	require.Contains(t, storage.BaseDir, "sessions", "Default BaseDir should contain sessions")

	// ApplicationName should be empty (derived at runtime)
	require.Empty(t, storage.ApplicationName, "ApplicationName should be empty in defaults")
}

func TestSessionStorageConfig_ZeroValue(t *testing.T) {
	cfg := SessionStorageConfig{}
	require.Empty(t, cfg.BaseDir, "BaseDir zero value should be empty")
	require.Empty(t, cfg.ApplicationName, "ApplicationName zero value should be empty")
}

func TestValidateSessionStorage_Empty(t *testing.T) {
	// Empty config should be valid (uses defaults)
	err := ValidateSessionStorage(SessionStorageConfig{})
	require.NoError(t, err)
}

func TestValidateSessionStorage_AbsoluteBaseDir(t *testing.T) {
	// Use a platform-appropriate absolute path
	absPath := "/home/user/.perles/sessions"
	if runtime.GOOS == "windows" {
		absPath = `C:\Users\user\.perles\sessions`
	}
	cfg := SessionStorageConfig{
		BaseDir: absPath,
	}
	err := ValidateSessionStorage(cfg)
	require.NoError(t, err)
}

func TestValidateSessionStorage_RelativeBaseDir(t *testing.T) {
	cfg := SessionStorageConfig{
		BaseDir: "relative/path/sessions",
	}
	err := ValidateSessionStorage(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must be an absolute path")
}

func TestValidateSessionStorage_WithApplicationName(t *testing.T) {
	// Use a platform-appropriate absolute path
	absPath := "/home/user/.perles/sessions"
	if runtime.GOOS == "windows" {
		absPath = `C:\Users\user\.perles\sessions`
	}
	cfg := SessionStorageConfig{
		BaseDir:         absPath,
		ApplicationName: "my-project",
	}
	err := ValidateSessionStorage(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_WithValidSessionStorage(t *testing.T) {
	// Use a platform-appropriate absolute path
	absPath := "/home/user/.perles/sessions"
	if runtime.GOOS == "windows" {
		absPath = `C:\Users\user\.perles\sessions`
	}
	cfg := OrchestrationConfig{
		Client: "claude",
		SessionStorage: SessionStorageConfig{
			BaseDir:         absPath,
			ApplicationName: "test-app",
		},
	}
	err := ValidateOrchestration(cfg)
	require.NoError(t, err)
}

func TestValidateOrchestration_WithInvalidSessionStorage(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "claude",
		SessionStorage: SessionStorageConfig{
			BaseDir: "relative/path", // Invalid: not absolute
		},
	}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must be an absolute path")
}

func TestOrchestrationConfig_SessionStorageField(t *testing.T) {
	// Verify OrchestrationConfig includes SessionStorage field
	cfg := OrchestrationConfig{
		Client: "claude",
		SessionStorage: SessionStorageConfig{
			BaseDir:         "/custom/path/sessions",
			ApplicationName: "custom-app",
		},
	}
	require.Equal(t, "/custom/path/sessions", cfg.SessionStorage.BaseDir)
	require.Equal(t, "custom-app", cfg.SessionStorage.ApplicationName)
}

func TestSessionStorageConfig_CustomBaseDirPreserved(t *testing.T) {
	// Test that a custom BaseDir is preserved (simulating config file loading)
	cfg := SessionStorageConfig{
		BaseDir: "/custom/sessions/path",
	}
	require.Equal(t, "/custom/sessions/path", cfg.BaseDir)
}

func TestSessionStorageConfig_ApplicationNameOverridePreserved(t *testing.T) {
	// Test that ApplicationName override is preserved
	cfg := SessionStorageConfig{
		BaseDir:         "/home/user/.perles/sessions",
		ApplicationName: "my-custom-app-name",
	}
	require.Equal(t, "my-custom-app-name", cfg.ApplicationName)
}

func TestConfig_OrchestrationTemplates_Unmarshal(t *testing.T) {
	cfg := loadConfigFromYAML(t, `
orchestration:
  templates:
    document_path: "docs/custom-proposals"
`)

	require.Equal(t, "docs/custom-proposals", cfg.Orchestration.Templates.DocumentPath)
}

func TestConfig_OrchestrationTemplates_Empty(t *testing.T) {
	cfg := loadConfigFromYAML(t, `
orchestration:
  client: "claude"
`)

	require.Empty(t, cfg.Orchestration.Templates.DocumentPath, "DocumentPath should be empty when not specified")
}

func TestConfig_OrchestrationTemplates_Struct(t *testing.T) {
	cfgType := reflect.TypeOf(TemplatesConfig{})

	field, ok := cfgType.FieldByName("DocumentPath")
	require.True(t, ok, "TemplatesConfig should have DocumentPath field")
	require.Equal(t, reflect.String, field.Type.Kind(), "DocumentPath should be a string")
	require.Equal(t, "document_path", field.Tag.Get("mapstructure"))
	require.Equal(t, 1, cfgType.NumField(), "TemplatesConfig should only have one field")
}

func TestToTemplateConfig_Default(t *testing.T) {
	cfg := TemplatesConfig{}

	got := cfg.ToTemplateConfig()

	require.Equal(t, map[string]string{
		"document_path": "docs/proposals",
	}, got)
}

func TestToTemplateConfig_Custom(t *testing.T) {
	cfg := TemplatesConfig{
		DocumentPath: "packages/core/docs",
	}

	got := cfg.ToTemplateConfig()

	require.Equal(t, map[string]string{
		"document_path": "packages/core/docs",
	}, got)
}

func TestToTemplateConfig_TrailingSlash(t *testing.T) {
	cfg := TemplatesConfig{
		DocumentPath: "docs/proposals/",
	}

	got := cfg.ToTemplateConfig()

	require.Equal(t, map[string]string{
		"document_path": "docs/proposals/",
	}, got)
}

func TestToTemplateConfig_AlwaysPopulated(t *testing.T) {
	cfg := TemplatesConfig{}

	got := cfg.ToTemplateConfig()

	require.NotNil(t, got)
	_, ok := got["document_path"]
	require.True(t, ok, "document_path key should always be present")
}

func TestValidateTemplates_PathTraversal(t *testing.T) {
	paths := []string{
		"../outside",
		"foo/../bar",
		"./foo/../../../etc",
	}

	for _, path := range paths {
		err := ValidateTemplates(TemplatesConfig{DocumentPath: path})
		require.Error(t, err, "expected path traversal to be rejected for %q", path)
		require.Contains(t, err.Error(), "path traversal")
	}
}

func TestValidateTemplates_AbsolutePath_Unix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix absolute paths are not detected as absolute on Windows")
	}

	paths := []string{
		"/tmp/path",
		"/etc/passwd",
	}

	for _, path := range paths {
		err := ValidateTemplates(TemplatesConfig{DocumentPath: path})
		require.Error(t, err, "expected absolute unix path to be rejected for %q", path)
		require.Contains(t, err.Error(), "must be relative")
	}
}

func TestValidateTemplates_AbsolutePath_Windows(t *testing.T) {
	paths := []string{
		`C:\path`,
		`D:\docs`,
	}

	for _, path := range paths {
		err := ValidateTemplates(TemplatesConfig{DocumentPath: path})
		require.Error(t, err, "expected absolute windows path to be rejected for %q", path)
		require.Contains(t, err.Error(), "must be relative")
	}
}

func TestValidateTemplates_EmptyPath(t *testing.T) {
	err := ValidateTemplates(TemplatesConfig{DocumentPath: ""})
	require.NoError(t, err)
}

func TestValidateTemplates_ValidPath(t *testing.T) {
	paths := []string{
		"docs/proposals",
		"packages/core/docs",
		"my-docs",
	}

	for _, path := range paths {
		err := ValidateTemplates(TemplatesConfig{DocumentPath: path})
		require.NoError(t, err, "expected path to be accepted for %q", path)
	}
}

func TestValidateTemplates_PathWithSpaces(t *testing.T) {
	err := ValidateTemplates(TemplatesConfig{DocumentPath: "docs/my proposals"})
	require.NoError(t, err)
}

func TestValidateOrchestration_WithInvalidTemplates(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "claude",
		Templates: TemplatesConfig{
			DocumentPath: "../outside",
		},
	}
	err := ValidateOrchestration(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "path traversal")
}

// Tests for SoundConfig

func TestConfig_SoundDefaults(t *testing.T) {
	cfg := Defaults()

	// Verify Sound field exists and has Events map
	require.NotNil(t, cfg.Sound.Events, "Events map should not be nil")

	// Verify all six sound events exist and are enabled by default
	require.True(t, cfg.Sound.Events["review_verdict_approve"].Enabled, "review_verdict_approve should be enabled by default")
	require.True(t, cfg.Sound.Events["review_verdict_deny"].Enabled, "review_verdict_deny should be enabled by default")
	require.True(t, cfg.Sound.Events["workflow_complete"].Enabled, "workflow_complete should be enabled by default")
	require.True(t, cfg.Sound.Events["worker_out_of_context"].Enabled, "worker_out_of_context should be enabled by default")
	require.True(t, cfg.Sound.Events["coordinator_out_of_context"].Enabled, "coordinator_out_of_context should be enabled by default")
	require.True(t, cfg.Sound.Events["user_notification"].Enabled, "user_notification should be enabled by default")
}

func TestConfig_LoadSoundConfig(t *testing.T) {
	// Test that SoundConfig can be created with explicit values
	cfg := SoundConfig{
		Events: map[string]SoundEventConfig{
			"review_verdict_approve": {Enabled: true},
			"review_verdict_deny":    {Enabled: false},
			"custom_sound":           {Enabled: true},
		},
	}

	require.True(t, cfg.Events["review_verdict_approve"].Enabled)
	require.False(t, cfg.Events["review_verdict_deny"].Enabled)
	require.True(t, cfg.Events["custom_sound"].Enabled)
}

func TestConfig_DisableSpecificSound(t *testing.T) {
	// Start with defaults (sounds enabled)
	cfg := Defaults()

	// Verify initial state - all sounds enabled by default
	require.True(t, cfg.Sound.Events["review_verdict_approve"].Enabled)
	require.True(t, cfg.Sound.Events["review_verdict_deny"].Enabled)

	// Disable one specific sound
	cfg.Sound.Events["review_verdict_approve"] = SoundEventConfig{Enabled: false}

	// Verify only the specific sound is disabled
	require.False(t, cfg.Sound.Events["review_verdict_approve"].Enabled, "review_verdict_approve should be disabled")
	require.True(t, cfg.Sound.Events["review_verdict_deny"].Enabled, "review_verdict_deny should remain enabled")
}

func TestSoundConfig_ZeroValue(t *testing.T) {
	// Test that zero value SoundConfig has nil Events
	cfg := SoundConfig{}
	require.Nil(t, cfg.Events, "Events zero value should be nil")
}

func TestSoundConfig_EmptyMap(t *testing.T) {
	// Test that SoundConfig can have an empty Events map (all sounds disabled)
	cfg := SoundConfig{
		Events: map[string]SoundEventConfig{},
	}
	require.NotNil(t, cfg.Events)
	require.Empty(t, cfg.Events)
}

func TestConfig_SoundField(t *testing.T) {
	// Verify Config includes Sound field
	cfg := Config{
		Sound: SoundConfig{
			Events: map[string]SoundEventConfig{
				"test_sound": {Enabled: true},
			},
		},
	}
	require.True(t, cfg.Sound.Events["test_sound"].Enabled)
}

// Tests for SoundEventConfig struct

func TestSoundEventConfig_WithOverrideSounds(t *testing.T) {
	// Test that SoundEventConfig can have multiple override sounds
	cfg := SoundEventConfig{
		Enabled: true,
		OverrideSounds: []string{
			"~/.config/perles/sounds/custom1.wav",
			"~/.config/perles/sounds/custom2.wav",
		},
	}
	require.True(t, cfg.Enabled)
	require.Len(t, cfg.OverrideSounds, 2)
	require.Equal(t, "~/.config/perles/sounds/custom1.wav", cfg.OverrideSounds[0])
	require.Equal(t, "~/.config/perles/sounds/custom2.wav", cfg.OverrideSounds[1])
}

func TestSoundEventConfig_DisabledWithOverrides(t *testing.T) {
	// Test that enabled=false works even with override sounds configured
	cfg := SoundEventConfig{
		Enabled:        false,
		OverrideSounds: []string{"~/.config/perles/sounds/custom.wav"},
	}
	require.False(t, cfg.Enabled)
	require.Len(t, cfg.OverrideSounds, 1)
}

func TestSoundEventConfig_EnabledNoOverrides(t *testing.T) {
	// Test that enabled=true with empty overrides uses default embedded sound
	cfg := SoundEventConfig{
		Enabled:        true,
		OverrideSounds: nil,
	}
	require.True(t, cfg.Enabled)
	require.Nil(t, cfg.OverrideSounds)
}

func TestSoundConfig_FullConfig(t *testing.T) {
	// Test complete SoundConfig with events and various override configurations
	cfg := SoundConfig{
		Events: map[string]SoundEventConfig{
			"workflow_complete": {
				Enabled: true,
				OverrideSounds: []string{
					"~/.config/perles/sounds/complete1.wav",
					"~/.config/perles/sounds/complete2.wav",
				},
			},
			"review_verdict_approve": {
				Enabled:        true,
				OverrideSounds: nil, // Uses embedded default
			},
			"review_verdict_deny": {
				Enabled: false, // Disabled entirely
			},
		},
	}

	// Verify workflow_complete
	require.True(t, cfg.Events["workflow_complete"].Enabled)
	require.Len(t, cfg.Events["workflow_complete"].OverrideSounds, 2)

	// Verify review_verdict_approve
	require.True(t, cfg.Events["review_verdict_approve"].Enabled)
	require.Nil(t, cfg.Events["review_verdict_approve"].OverrideSounds)

	// Verify review_verdict_deny
	require.False(t, cfg.Events["review_verdict_deny"].Enabled)
}

func TestDefaults_SoundEventConfigValues(t *testing.T) {
	// Verify Defaults() returns correct SoundEventConfig values for all events
	cfg := Defaults()

	// All events should exist in the map
	require.Len(t, cfg.Sound.Events, 6)

	// Check each event has correct default values
	for _, eventName := range []string{"review_verdict_approve", "review_verdict_deny", "workflow_complete", "worker_out_of_context", "coordinator_out_of_context", "user_notification"} {
		eventConfig, exists := cfg.Sound.Events[eventName]
		require.True(t, exists, "Event %q should exist in defaults", eventName)
		require.True(t, eventConfig.Enabled, "Event %q should be enabled by default", eventName)
		require.Nil(t, eventConfig.OverrideSounds, "Event %q should have nil OverrideSounds by default", eventName)
	}
}

func TestDefaults_SoundEventsEnabled(t *testing.T) {
	// Verify all 8 sound events are present and enabled by default
	cfg := Defaults()

	// Must have exactly 8 sound events
	require.Len(t, cfg.Sound.Events, 6, "Defaults should have exactly 6 sound events")

	// All expected events must be present and enabled
	expectedEvents := []string{
		"review_verdict_approve",
		"review_verdict_deny",
		"workflow_complete",
		"worker_out_of_context",
		"coordinator_out_of_context",
		"user_notification",
	}

	for _, eventName := range expectedEvents {
		eventConfig, exists := cfg.Sound.Events[eventName]
		require.True(t, exists, "Event %q must exist in Defaults()", eventName)
		require.True(t, eventConfig.Enabled, "Event %q must have Enabled=true in Defaults()", eventName)
	}
}

func TestDefaultConfigTemplate_SoundsEnabled(t *testing.T) {
	// Verify the template shows all sound events enabled
	template := DefaultConfigTemplate()

	// Template should say events are enabled by default
	require.Contains(t, template, "All events are enabled by default",
		"Template should say events are enabled by default")

	// All 6 expected events must be present with enabled: true
	expectedEvents := []string{
		"review_verdict_approve",
		"review_verdict_deny",
		"workflow_complete",
		"worker_out_of_context",
		"coordinator_out_of_context",
		"user_notification",
	}

	for _, eventName := range expectedEvents {
		// Check the event is documented (not commented out)
		require.Contains(t, template, eventName+":",
			"Template must include %q event as active config", eventName)
		require.Contains(t, template, "enabled: true",
			"Template must show enabled: true for sound events")
	}
}

// Tests for ValidateSound

func TestValidateSound_NilEvents(t *testing.T) {
	// Empty/nil config should be valid
	err := ValidateSound(SoundConfig{Events: nil})
	require.NoError(t, err)
}

func TestValidateSound_EmptyOverrideSounds(t *testing.T) {
	// Config with empty override_sounds list should pass
	cfg := SoundConfig{
		Events: map[string]SoundEventConfig{
			"chat_welcome": {
				Enabled:        true,
				OverrideSounds: []string{},
			},
		},
	}
	err := ValidateSound(cfg)
	require.NoError(t, err)
}

func TestValidateSound_ValidPathUnderSecurityBoundary(t *testing.T) {
	// Create a temp directory structure that mimics ~/.config/perles/sounds/
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, ".config", "perles", "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Create a valid WAV file (small file under 1MB)
	wavFile := filepath.Join(soundsDir, "test.wav")
	// Write minimal WAV header + some data (valid header not required for this test)
	require.NoError(t, os.WriteFile(wavFile, make([]byte, 100), 0o644))

	// Use a custom boundary for testing
	err := validateSoundPath(wavFile, "test_event", 0, soundsDir)
	require.NoError(t, err)
}

func TestValidateSound_PathOutsideSecurityBoundary(t *testing.T) {
	// Create two separate directories
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	outsideDir := filepath.Join(tempDir, "outside")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))
	require.NoError(t, os.MkdirAll(outsideDir, 0o755))

	// Create a WAV file outside the security boundary
	wavFile := filepath.Join(outsideDir, "test.wav")
	require.NoError(t, os.WriteFile(wavFile, make([]byte, 100), 0o644))

	// Validate should fail because path is outside boundary
	err := validateSoundPath(wavFile, "test_event", 0, soundsDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "path must be under")
}

func TestValidateSound_PathTraversalRejected(t *testing.T) {
	// Create directory structure
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	outsideDir := filepath.Join(tempDir, "outside")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))
	require.NoError(t, os.MkdirAll(outsideDir, 0o755))

	// Create a WAV file outside the boundary
	wavFile := filepath.Join(outsideDir, "secret.wav")
	require.NoError(t, os.WriteFile(wavFile, make([]byte, 100), 0o644))

	// Try to access via path traversal (../../../etc/passwd pattern)
	traversalPath := filepath.Join(soundsDir, "..", "outside", "secret.wav")

	err := validateSoundPath(traversalPath, "test_event", 0, soundsDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "path must be under")
}

func TestValidateSound_SymlinkOutsideBoundaryRejected(t *testing.T) {
	// Skip on Windows as symlinks require elevated privileges
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink test on Windows")
	}

	// Create directory structure
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	outsideDir := filepath.Join(tempDir, "outside")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))
	require.NoError(t, os.MkdirAll(outsideDir, 0o755))

	// Create a WAV file outside the boundary
	realFile := filepath.Join(outsideDir, "secret.wav")
	require.NoError(t, os.WriteFile(realFile, make([]byte, 100), 0o644))

	// Create a symlink inside the boundary pointing to the file outside
	symlinkPath := filepath.Join(soundsDir, "link.wav")
	require.NoError(t, os.Symlink(realFile, symlinkPath))

	// Validation should reject because the real path is outside boundary
	err := validateSoundPath(symlinkPath, "test_event", 0, soundsDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "path must be under")
}

func TestValidateSound_NonWAVExtensionRejected(t *testing.T) {
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Test various non-WAV extensions
	extensions := []string{".mp3", ".ogg", ".flac", ".m4a", ".aac", ".txt"}
	for _, ext := range extensions {
		t.Run(ext, func(t *testing.T) {
			testFile := filepath.Join(soundsDir, "test"+ext)
			require.NoError(t, os.WriteFile(testFile, make([]byte, 100), 0o644))

			err := validateSoundPath(testFile, "test_event", 0, soundsDir)
			require.Error(t, err)
			require.Contains(t, err.Error(), "only WAV format is supported")
		})
	}
}

func TestValidateSound_MissingFileRejected(t *testing.T) {
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Reference a file that doesn't exist
	missingFile := filepath.Join(soundsDir, "nonexistent.wav")

	err := validateSoundPath(missingFile, "test_event", 0, soundsDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "file not found")
}

func TestValidateSound_FileOver1MBRejected(t *testing.T) {
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Create a file larger than 1MB
	largeFile := filepath.Join(soundsDir, "large.wav")
	largeData := make([]byte, maxSoundFileSize+1)
	require.NoError(t, os.WriteFile(largeFile, largeData, 0o644))

	err := validateSoundPath(largeFile, "test_event", 0, soundsDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "file too large")
}

func TestValidateSound_CaseInsensitiveExtension(t *testing.T) {
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Test various case variations of .wav extension
	extensions := []string{".WAV", ".Wav", ".waV", ".WaV"}
	for _, ext := range extensions {
		t.Run(ext, func(t *testing.T) {
			testFile := filepath.Join(soundsDir, "test"+ext)
			require.NoError(t, os.WriteFile(testFile, make([]byte, 100), 0o644))

			err := validateSoundPath(testFile, "test_event", 0, soundsDir)
			require.NoError(t, err)
		})
	}
}

func TestValidateSound_ExactlyMaxSizePasses(t *testing.T) {
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Create a file exactly at the size limit
	maxFile := filepath.Join(soundsDir, "maxsize.wav")
	maxData := make([]byte, maxSoundFileSize)
	require.NoError(t, os.WriteFile(maxFile, maxData, 0o644))

	err := validateSoundPath(maxFile, "test_event", 0, soundsDir)
	require.NoError(t, err)
}

func TestValidateSound_IntegrationWithSoundConfig(t *testing.T) {
	// Test the full ValidateSound function with a SoundConfig
	// Events with no override sounds should always pass validation
	cfg := SoundConfig{
		Events: map[string]SoundEventConfig{
			"chat_welcome": {
				Enabled:        true,
				OverrideSounds: nil, // No overrides, uses embedded
			},
			"review_verdict_approve": {
				Enabled:        true,
				OverrideSounds: []string{}, // Empty list, uses embedded
			},
			"review_verdict_deny": {
				Enabled: false,
			},
		},
	}

	// This should pass because there are no override sounds to validate
	err := ValidateSound(cfg)
	require.NoError(t, err)
}

func TestValidateSound_MultipleEventsWithErrors(t *testing.T) {
	tempDir := t.TempDir()
	soundsDir := filepath.Join(tempDir, "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o755))

	// Create one valid and one invalid file
	validFile := filepath.Join(soundsDir, "valid.wav")
	require.NoError(t, os.WriteFile(validFile, make([]byte, 100), 0o644))

	invalidFile := filepath.Join(soundsDir, "invalid.mp3")
	require.NoError(t, os.WriteFile(invalidFile, make([]byte, 100), 0o644))

	// Test that validation catches invalid file in any event
	err := validateSoundPath(invalidFile, "chat_welcome", 0, soundsDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "only WAV format is supported")
	require.Contains(t, err.Error(), "chat_welcome")
}

func TestSoundSecurityBoundary(t *testing.T) {
	// Test that SoundSecurityBoundary returns the expected path
	boundary := SoundSecurityBoundary()

	// Should be non-empty (unless home dir is unavailable)
	if home, err := os.UserHomeDir(); err == nil {
		expected := filepath.Join(home, ".perles", "sounds")
		require.Equal(t, expected, boundary)
	}
}

// Tests for TimeoutsConfig

func TestDefaultTimeoutsConfig(t *testing.T) {
	cfg := DefaultTimeoutsConfig()

	require.Equal(t, 30*time.Second, cfg.WorktreeCreation, "WorktreeCreation should be 30s")
}

func TestTimeoutsConfig_ZeroValue(t *testing.T) {
	// Test that zero value TimeoutsConfig has expected defaults (all zero durations)
	cfg := TimeoutsConfig{}
	require.Equal(t, time.Duration(0), cfg.WorktreeCreation, "WorktreeCreation zero value should be 0")
}

func TestDefaults_Timeouts(t *testing.T) {
	cfg := Defaults()

	require.Equal(t, 30*time.Second, cfg.Orchestration.Timeouts.WorktreeCreation, "WorktreeCreation should be 30s")
}

func TestOrchestrationConfig_TimeoutsField(t *testing.T) {
	// Verify OrchestrationConfig includes Timeouts field
	cfg := OrchestrationConfig{
		Client: "claude",
		Timeouts: TimeoutsConfig{
			WorktreeCreation: 45 * time.Second,
		},
	}
	require.Equal(t, 45*time.Second, cfg.Timeouts.WorktreeCreation)
}

func TestTimeoutsConfig_PartialValues(t *testing.T) {
	// Test that partial values are preserved (no automatic defaulting in struct)
	cfg := TimeoutsConfig{
		WorktreeCreation: 45 * time.Second,
		// Other fields left as zero
	}
	require.Equal(t, 45*time.Second, cfg.WorktreeCreation)
}

func TestTimeoutsConfig_VariousDurationFormats(t *testing.T) {
	// Test that various duration formats work correctly
	testCases := []struct {
		name     string
		duration time.Duration
		expected time.Duration
	}{
		{"30 seconds", 30 * time.Second, 30 * time.Second},
		{"1 minute", 1 * time.Minute, 60 * time.Second},
		{"90 seconds", 90 * time.Second, 90 * time.Second},
		{"2 minutes", 2 * time.Minute, 120 * time.Second},
		{"500 milliseconds", 500 * time.Millisecond, 500 * time.Millisecond},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := TimeoutsConfig{
				WorktreeCreation: tc.duration,
			}
			require.Equal(t, tc.expected, cfg.WorktreeCreation)
		})
	}
}

func TestTimeoutsConfig_CustomValuesPreserved(t *testing.T) {
	// Test that custom values are preserved (simulating config file loading)
	cfg := TimeoutsConfig{
		WorktreeCreation: 45 * time.Second,
	}
	require.Equal(t, 45*time.Second, cfg.WorktreeCreation)
}

// ============================================================================
// CoordinatorClientType Tests
// ============================================================================

func TestCoordinatorClientType_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	require.Equal(t, client.ClientClaude, cfg.CoordinatorClientType(), "empty config should default to claude")
}

func TestCoordinatorClientType_OnlyClient(t *testing.T) {
	cfg := OrchestrationConfig{Client: "amp"}
	require.Equal(t, client.ClientType("amp"), cfg.CoordinatorClientType(), "should use Client when CoordinatorClient is empty")
}

func TestCoordinatorClientType_CoordinatorClientOverridesClient(t *testing.T) {
	cfg := OrchestrationConfig{
		Client:            "amp",
		CoordinatorClient: "codex",
	}
	require.Equal(t, client.ClientType("codex"), cfg.CoordinatorClientType(), "CoordinatorClient should override Client")
}

func TestCoordinatorClientType_AllClients(t *testing.T) {
	clients := []string{"claude", "amp", "codex", "gemini", "opencode", "cursor"}
	for _, c := range clients {
		t.Run(c, func(t *testing.T) {
			cfg := OrchestrationConfig{CoordinatorClient: c}
			require.Equal(t, client.ClientType(c), cfg.CoordinatorClientType())
		})
	}
}

// ============================================================================
// WorkerClientType Tests
// ============================================================================

func TestWorkerClientType_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	require.Equal(t, client.ClientClaude, cfg.WorkerClientType(), "empty config should default to claude")
}

func TestWorkerClientType_OnlyClient(t *testing.T) {
	cfg := OrchestrationConfig{Client: "amp"}
	require.Equal(t, client.ClientType("amp"), cfg.WorkerClientType(), "should use Client when WorkerClient is empty")
}

func TestWorkerClientType_WorkerClientOverridesClient(t *testing.T) {
	cfg := OrchestrationConfig{
		Client:       "amp",
		WorkerClient: "codex",
	}
	require.Equal(t, client.ClientType("codex"), cfg.WorkerClientType(), "WorkerClient should override Client")
}

func TestWorkerClientType_AllClients(t *testing.T) {
	clients := []string{"claude", "amp", "codex", "gemini", "opencode", "cursor"}
	for _, c := range clients {
		t.Run(c, func(t *testing.T) {
			cfg := OrchestrationConfig{WorkerClient: c}
			require.Equal(t, client.ClientType(c), cfg.WorkerClientType())
		})
	}
}

func TestClientType_CoordinatorAndWorkerIndependent(t *testing.T) {
	cfg := OrchestrationConfig{
		CoordinatorClient: "claude",
		WorkerClient:      "amp",
	}
	require.Equal(t, client.ClientType("claude"), cfg.CoordinatorClientType())
	require.Equal(t, client.ClientType("amp"), cfg.WorkerClientType())
}

func TestClientType_FallbackToClientForBoth(t *testing.T) {
	cfg := OrchestrationConfig{Client: "codex"}
	require.Equal(t, client.ClientType("codex"), cfg.CoordinatorClientType())
	require.Equal(t, client.ClientType("codex"), cfg.WorkerClientType())
}

// ============================================================================
// AgentProviders Tests
// ============================================================================

func TestAgentProviders_DefaultConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	providers := cfg.AgentProviders()

	require.NotNil(t, providers[client.RoleCoordinator])
	require.NotNil(t, providers[client.RoleWorker])
	require.Equal(t, client.ClientClaude, providers[client.RoleCoordinator].Type())
	require.Equal(t, client.ClientClaude, providers[client.RoleWorker].Type())
}

func TestAgentProviders_DifferentClients(t *testing.T) {
	cfg := OrchestrationConfig{
		CoordinatorClient: "claude",
		WorkerClient:      "amp",
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
			"amp":    map[string]any{"model": "sonnet", "mode": "smart"},
		},
	}
	providers := cfg.AgentProviders()

	require.Equal(t, client.ClientClaude, providers[client.RoleCoordinator].Type())
	require.Equal(t, client.ClientType("amp"), providers[client.RoleWorker].Type())
}

func TestAgentProviders_IncludesExtensions(t *testing.T) {
	cfg := OrchestrationConfig{
		CoordinatorClient: "claude",
		WorkerClient:      "claude",
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
		},
	}
	providers := cfg.AgentProviders()

	coordExt := providers[client.RoleCoordinator].Extensions()
	workerExt := providers[client.RoleWorker].Extensions()

	require.Equal(t, "opus", coordExt["claude.model"])
	require.Equal(t, "opus", workerExt["claude.model"])
}

func TestAgentProviders_WorkerUsesWorkerConfig(t *testing.T) {
	cfg := OrchestrationConfig{
		CoordinatorClient: "claude",
		WorkerClient:      "claude",
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
			"claude_worker": map[string]any{
				"model": "sonnet",
				"env":   map[string]string{"WORKER_KEY": "value"},
			},
		},
	}
	providers := cfg.AgentProviders()

	coordExt := providers[client.RoleCoordinator].Extensions()
	workerExt := providers[client.RoleWorker].Extensions()

	require.Equal(t, "opus", coordExt["claude.model"])
	require.NotContains(t, coordExt, "claude.env")

	require.Equal(t, "sonnet", workerExt["claude.model"])
	require.Equal(t, map[string]string{"WORKER_KEY": "value"}, workerExt["claude.env"])
}

func TestAgentProviders_FallbackToClient(t *testing.T) {
	cfg := OrchestrationConfig{
		Client: "gemini",
		Providers: client.Settings{
			"gemini": map[string]any{"model": "gemini-2.5-flash"},
		},
	}
	providers := cfg.AgentProviders()

	require.Equal(t, client.ClientType("gemini"), providers[client.RoleCoordinator].Type())
	require.Equal(t, client.ClientType("gemini"), providers[client.RoleWorker].Type())
	require.Equal(t, "gemini-2.5-flash", providers[client.RoleCoordinator].Extensions()["gemini.model"])
	require.Equal(t, "gemini-2.5-flash", providers[client.RoleWorker].Extensions()["gemini.model"])
}

// ============================================================================
// ProviderFor Tests (coordinator and worker)
// ============================================================================

func TestExtensionsForClient_Claude_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleCoordinator, "claude").Extensions()
	require.Empty(t, ext, "empty Claude config should return empty extensions")
}

func TestExtensionsForClient_Claude_WithModel(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "sonnet"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "claude").Extensions()
	require.Equal(t, "sonnet", ext["claude.model"])
}

func TestExtensionsForClient_Claude_WithEnv(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{
				"model": "opus",
				"env":   map[string]string{"API_KEY": "secret"},
			},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "claude").Extensions()
	require.Equal(t, "opus", ext["claude.model"])
	require.Equal(t, map[string]string{"API_KEY": "secret"}, ext["claude.env"])
}

func TestExtensionsForClient_Claude_WorkerUsesMainConfig(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
		},
	}
	ext := cfg.ProviderFor(client.RoleWorker, "claude").Extensions()
	require.Equal(t, "opus", ext["claude.model"])
}

func TestExtensionsForClient_Claude_WorkerUsesWorkerConfig(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
			"claude_worker": map[string]any{
				"model": "sonnet",
				"env":   map[string]string{"WORKER_KEY": "worker-secret"},
			},
		},
	}
	ext := cfg.ProviderFor(client.RoleWorker, "claude").Extensions()
	require.Equal(t, "sonnet", ext["claude.model"])
	require.Equal(t, map[string]string{"WORKER_KEY": "worker-secret"}, ext["claude.env"])
}

func TestExtensionsForClient_Claude_WorkerInheritsModelFromMain(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
			"claude_worker": map[string]any{
				"model": "", // Empty - should inherit from main
				"env":   map[string]string{"WORKER_KEY": "value"},
			},
		},
	}
	ext := cfg.ProviderFor(client.RoleWorker, "claude").Extensions()
	require.Equal(t, "opus", ext["claude.model"], "worker should inherit model from main claude config")
	require.Equal(t, map[string]string{"WORKER_KEY": "value"}, ext["claude.env"])
}

func TestExtensionsForClient_Claude_WorkerWithoutEnvUsesMainConfig(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{
				"model": "opus",
				"env":   map[string]string{"MAIN_KEY": "main-value"},
			},
			"claude_worker": map[string]any{
				"model": "sonnet",
				"env":   nil, // No env vars - should use main config
			},
		},
	}
	ext := cfg.ProviderFor(client.RoleWorker, "claude").Extensions()
	require.Equal(t, "opus", ext["claude.model"], "should use main claude config when worker has no env")
	require.Equal(t, map[string]string{"MAIN_KEY": "main-value"}, ext["claude.env"])
}

func TestExtensionsForClient_Claude_CoordinatorIgnoresWorkerConfig(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
			"claude_worker": map[string]any{
				"model": "sonnet",
				"env":   map[string]string{"WORKER_KEY": "worker-secret"},
			},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "claude").Extensions()
	require.Equal(t, "opus", ext["claude.model"], "coordinator should use main claude config")
	require.NotContains(t, ext, "claude.env", "coordinator should not have worker env")
}

func TestExtensionsForClient_Codex_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleCoordinator, "codex").Extensions()
	require.Empty(t, ext, "empty Codex config should return empty extensions")
}

func TestExtensionsForClient_Codex_WithModel(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"codex": map[string]any{"model": "gpt-6-sol"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "codex").Extensions()
	require.Equal(t, "gpt-6-sol", ext["codex.model"])
}

func TestExtensionsForClient_Codex_WorkerSameAsCoordinator(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"codex": map[string]any{"model": "o4-mini"},
		},
	}
	extCoord := cfg.ProviderFor(client.RoleCoordinator, "codex").Extensions()
	extWorker := cfg.ProviderFor(client.RoleWorker, "codex").Extensions()
	require.Equal(t, extCoord, extWorker, "Codex extensions should be same for coordinator and worker")
}

func TestExtensionsForClient_Amp_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleCoordinator, "amp").Extensions()
	require.Empty(t, ext, "empty Amp config should return empty extensions")
}

func TestExtensionsForClient_Amp_WithModel(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"amp": map[string]any{"model": "sonnet"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "amp").Extensions()
	require.Equal(t, "sonnet", ext["amp.model"])
}

func TestExtensionsForClient_Amp_WithMode(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"amp": map[string]any{"mode": "rush"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "amp").Extensions()
	require.Equal(t, "rush", ext["amp.mode"])
}

func TestExtensionsForClient_Amp_WithModelAndMode(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"amp": map[string]any{
				"model": "opus",
				"mode":  "smart",
			},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "amp").Extensions()
	require.Equal(t, "opus", ext["amp.model"])
	require.Equal(t, "smart", ext["amp.mode"])
}

func TestExtensionsForClient_Amp_WorkerSameAsCoordinator(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"amp": map[string]any{"model": "opus", "mode": "smart"},
		},
	}
	extCoord := cfg.ProviderFor(client.RoleCoordinator, "amp").Extensions()
	extWorker := cfg.ProviderFor(client.RoleWorker, "amp").Extensions()
	require.Equal(t, extCoord, extWorker, "Amp extensions should be same for coordinator and worker")
}

func TestExtensionsForClient_Gemini_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleCoordinator, "gemini").Extensions()
	require.Empty(t, ext, "empty Gemini config should return empty extensions")
}

func TestExtensionsForClient_Gemini_WithModel(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"gemini": map[string]any{"model": "gemini-2.5-flash"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "gemini").Extensions()
	require.Equal(t, "gemini-2.5-flash", ext["gemini.model"])
}

func TestExtensionsForClient_Gemini_WorkerSameAsCoordinator(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"gemini": map[string]any{"model": "gemini-3.8-flash"},
		},
	}
	extCoord := cfg.ProviderFor(client.RoleCoordinator, "gemini").Extensions()
	extWorker := cfg.ProviderFor(client.RoleWorker, "gemini").Extensions()
	require.Equal(t, extCoord, extWorker, "Gemini extensions should be same for coordinator and worker")
}

func TestExtensionsForClient_OpenCode_EmptyConfig(t *testing.T) {
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleCoordinator, "opencode").Extensions()
	require.Empty(t, ext, "empty OpenCode config should return empty extensions")
}

func TestExtensionsForClient_OpenCode_WithModel(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"opencode": map[string]any{"model": "opencode/glm-4.8"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "opencode").Extensions()
	require.Equal(t, "opencode/glm-4.8", ext["opencode.model"])
}

func TestExtensionsForClient_OpenCode_WorkerSameAsCoordinator(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"opencode": map[string]any{"model": "anthropic/claude-opus-5-5"},
		},
	}
	extCoord := cfg.ProviderFor(client.RoleCoordinator, "opencode").Extensions()
	extWorker := cfg.ProviderFor(client.RoleWorker, "opencode").Extensions()
	require.Equal(t, extCoord, extWorker, "OpenCode extensions should be same for coordinator and worker")
}

func TestExtensionsForClient_UnknownClient(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
			"codex":  map[string]any{"model": "gpt-6-sol"},
		},
	}
	ext := cfg.ProviderFor(client.RoleCoordinator, "unknown-client").Extensions()
	require.Empty(t, ext, "unknown client should return empty extensions")
}

func TestExtensionsForClient_ReturnsNewMap(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
		},
	}
	ext1 := cfg.ProviderFor(client.RoleCoordinator, "claude").Extensions()
	ext2 := cfg.ProviderFor(client.RoleCoordinator, "claude").Extensions()
	ext1["new-key"] = "value"
	require.NotContains(t, ext2, "new-key", "should return independent maps")
}

// ============================================================================
// KeybindingsConfig Tests
// ============================================================================

func TestKeybindingsConfig_ZeroValue(t *testing.T) {
	// Test that zero value KeybindingsConfig has empty strings
	cfg := KeybindingsConfig{}
	require.Empty(t, cfg.Search, "Search zero value should be empty")
	require.Empty(t, cfg.Dashboard, "Dashboard zero value should be empty")
}

func TestKeybindingsConfig_WithValues(t *testing.T) {
	cfg := KeybindingsConfig{
		Search:    "ctrl+k",
		Dashboard: "ctrl+d",
	}
	require.Equal(t, "ctrl+k", cfg.Search)
	require.Equal(t, "ctrl+d", cfg.Dashboard)
}

func TestUIConfig_KeybindingsField(t *testing.T) {
	// Verify UIConfig includes Keybindings field
	cfg := UIConfig{
		ShowCounts:    true,
		ShowStatusBar: true,
		VimMode:       false,
		Keybindings: KeybindingsConfig{
			Search:    "ctrl+space",
			Dashboard: "ctrl+o",
		},
	}
	require.Equal(t, "ctrl+space", cfg.Keybindings.Search)
	require.Equal(t, "ctrl+o", cfg.Keybindings.Dashboard)
}

func TestDefaults_KeybindingsEmpty(t *testing.T) {
	cfg := Defaults()
	require.Equal(t, cfg.UI.Keybindings.Search, "ctrl+space")
	require.Equal(t, cfg.UI.Keybindings.Dashboard, "ctrl+o")
}

func TestConfigUnmarshal_Keybindings(t *testing.T) {
	// Test that YAML with keybindings unmarshals correctly
	// We'll use direct struct assignment to simulate what viper would produce
	cfg := Config{
		UI: UIConfig{
			ShowCounts:    true,
			ShowStatusBar: true,
			Keybindings: KeybindingsConfig{
				Search:    "ctrl+k",
				Dashboard: "ctrl+d",
			},
		},
	}

	require.Equal(t, "ctrl+k", cfg.UI.Keybindings.Search)
	require.Equal(t, "ctrl+d", cfg.UI.Keybindings.Dashboard)
}

func TestConfigUnmarshal_NoKeybindings(t *testing.T) {
	// Test that YAML without keybindings section uses empty strings
	cfg := Config{
		UI: UIConfig{
			ShowCounts:    true,
			ShowStatusBar: true,
			// Keybindings not specified - should be zero value
		},
	}

	require.Empty(t, cfg.UI.Keybindings.Search, "Search should be empty when not specified")
	require.Empty(t, cfg.UI.Keybindings.Dashboard, "Dashboard should be empty when not specified")
}

func TestConfigUnmarshal_PartialKeybindings(t *testing.T) {
	// Test that partial keybindings work (only one specified)
	cfg := Config{
		UI: UIConfig{
			ShowCounts:    true,
			ShowStatusBar: true,
			Keybindings: KeybindingsConfig{
				Search: "ctrl+k",
				// Dashboard not specified
			},
		},
	}

	require.Equal(t, "ctrl+k", cfg.UI.Keybindings.Search)
	require.Empty(t, cfg.UI.Keybindings.Dashboard, "Dashboard should be empty when not specified")
}

func TestKeybindingsConfig_NestedInConfig(t *testing.T) {
	// Test that keybindings are properly nested in the full config hierarchy
	cfg := Config{
		UI: UIConfig{
			ShowCounts:    true,
			ShowStatusBar: true,
			MarkdownStyle: "dark",
			VimMode:       false,
			Keybindings: KeybindingsConfig{
				Search:    "alt+s",
				Dashboard: "f5",
			},
		},
	}

	require.True(t, cfg.UI.ShowCounts)
	require.Equal(t, "alt+s", cfg.UI.Keybindings.Search)
	require.Equal(t, "f5", cfg.UI.Keybindings.Dashboard)
}

func TestKeybindingsConfig_EmptyValuesNoPanic(t *testing.T) {
	// Verify nested struct with empty values doesn't cause nil pointer issues
	cfg := Config{}
	// Accessing nested keybindings should not panic
	require.NotPanics(t, func() {
		_ = cfg.UI.Keybindings.Search
		_ = cfg.UI.Keybindings.Dashboard
	})
}

// ============================================================================
// ValidateKeybindings Tests
// ============================================================================

func TestValidateKeybindings_ValidKeys(t *testing.T) {
	// Valid formats like ctrl+k, alt+s, f5 should be accepted
	testCases := []KeybindingsConfig{
		{Search: "ctrl+f", Dashboard: "ctrl+b"},
		{Search: "alt+s", Dashboard: "alt+d"},
		{Search: "f5", Dashboard: "f12"},
		{Search: "ctrl+space", Dashboard: "ctrl+o"},
		{Search: "home", Dashboard: "space"},
		{Search: "ctrl+up", Dashboard: "ctrl+down"},
		{Search: "pgup", Dashboard: "backspace"},
		{Search: "ctrl+a", Dashboard: "b"},
		{Search: "ctrl+_", Dashboard: "["},
	}

	for _, tc := range testCases {
		t.Run(tc.Search+"+"+tc.Dashboard, func(t *testing.T) {
			err := ValidateKeybindings(tc)
			require.NoError(t, err)
		})
	}
}

func TestValidateKeybindings_InvalidFormat(t *testing.T) {
	// Typos like crtl+o, ctrl space should be rejected with clear error
	testCases := []struct {
		name     string
		kb       KeybindingsConfig
		contains string
	}{
		{
			name:     "typo crtl",
			kb:       KeybindingsConfig{Search: "crtl+o"},
			contains: "invalid key format",
		},
		{
			name:     "missing plus",
			kb:       KeybindingsConfig{Search: "ctrl space"},
			contains: "invalid key format",
		},
		{
			name:     "cmd not supported",
			kb:       KeybindingsConfig{Search: "cmd+o"},
			contains: "invalid key format",
		},
		{
			name:     "invalid special key",
			kb:       KeybindingsConfig{Dashboard: "return"},
			contains: "invalid key format",
		},
		{
			name:     "invalid combo",
			kb:       KeybindingsConfig{Search: "ctrl+shift+a"},
			contains: "invalid key format",
		},
		{
			name:     "number with ctrl not valid",
			kb:       KeybindingsConfig{Search: "ctrl+9"},
			contains: "invalid key format",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateKeybindings(tc.kb)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.contains)
		})
	}
}

func TestValidateKeybindings_ReservedKeys(t *testing.T) {
	// Reserved keys: q, ctrl+c, esc, ?, enter should be rejected
	reservedKeys := []string{"q", "ctrl+c", "esc", "?", "enter"}

	for _, key := range reservedKeys {
		t.Run("search_"+key, func(t *testing.T) {
			err := ValidateKeybindings(KeybindingsConfig{Search: key})
			require.Error(t, err)
			require.Contains(t, err.Error(), "reserved key")
		})

		t.Run("dashboard_"+key, func(t *testing.T) {
			err := ValidateKeybindings(KeybindingsConfig{Dashboard: key})
			require.Error(t, err)
			require.Contains(t, err.Error(), "reserved key")
		})
	}
}

func TestValidateKeybindings_KeysInUse(t *testing.T) {
	tests := []struct {
		kb   KeybindingsConfig
		want string
	}{
		{KeybindingsConfig{Dashboard: "r"}, `ui.keybindings.dashboard: "r" is already used for refresh issues in Kanban; choose another key`},
		{KeybindingsConfig{Dashboard: "Ctrl+D"}, `ui.keybindings.dashboard: "Ctrl+D" is already used for delete issue in Kanban; choose another key`},
		{KeybindingsConfig{Search: "n"}, `ui.keybindings.search: "n" is already used for new issue in Kanban; choose another key`},
		{KeybindingsConfig{Search: "ctrl+s"}, `ui.keybindings.search: "ctrl+s" is already used for save to view in Search; choose another key`},
		{KeybindingsConfig{Search: "b"}, `ui.keybindings.search: "b" is already used for typing text; choose another key`},
	}
	for _, tt := range tests {
		require.EqualError(t, ValidateKeybindings(tt.kb), tt.want)
	}
}

func TestValidateKeybindings_DuplicateKeys(t *testing.T) {
	// Same key for both search and dashboard should be rejected
	testCases := []KeybindingsConfig{
		{Search: "ctrl+f", Dashboard: "ctrl+f"},
		{Search: "f5", Dashboard: "f5"},
		{Search: "Ctrl+F", Dashboard: "ctrl+f"},   // Case insensitive
		{Search: " ctrl+f ", Dashboard: "ctrl+f"}, // Whitespace normalized
	}

	for _, tc := range testCases {
		t.Run(tc.Search+"="+tc.Dashboard, func(t *testing.T) {
			err := ValidateKeybindings(tc)
			require.Error(t, err)
			require.Contains(t, err.Error(), "cannot use the same key")
		})
	}
}

func TestValidateKeybindings_SwappedDefaults(t *testing.T) {
	// Swapping defaults should be allowed: search: "ctrl+o", dashboard: "ctrl+space"
	err := ValidateKeybindings(KeybindingsConfig{
		Search:    "ctrl+o",
		Dashboard: "ctrl+space",
	})
	require.NoError(t, err)
}

func TestValidateKeybindings_EmptyValues(t *testing.T) {
	// Empty strings should pass validation (use defaults)
	testCases := []KeybindingsConfig{
		{Search: "", Dashboard: ""},
		{Search: "ctrl+f", Dashboard: ""},
		{Search: "", Dashboard: "ctrl+b"},
	}

	for i, tc := range testCases {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			err := ValidateKeybindings(tc)
			require.NoError(t, err)
		})
	}
}

func TestNormalizeKey_CtrlSpace(t *testing.T) {
	// ctrl+space should normalize to ctrl+@
	testCases := []struct {
		input    string
		expected string
	}{
		{"ctrl+space", "ctrl+@"},
		{"Ctrl+Space", "ctrl+@"},
		{"CTRL+SPACE", "ctrl+@"},
	}

	for _, tc := range testCases {
		t.Run(tc.input, func(t *testing.T) {
			result := NormalizeKey(tc.input)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestNormalizeKey_CaseInsensitive(t *testing.T) {
	// Keys should be lowercased
	testCases := []struct {
		input    string
		expected string
	}{
		{"Ctrl+O", "ctrl+o"},
		{"CTRL+K", "ctrl+k"},
		{"Alt+S", "alt+s"},
		{"F5", "f5"},
		{"Tab", "tab"},
		{"ENTER", "enter"},
	}

	for _, tc := range testCases {
		t.Run(tc.input, func(t *testing.T) {
			result := NormalizeKey(tc.input)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestNormalizeKey_TrimWhitespace(t *testing.T) {
	// Whitespace should be trimmed
	testCases := []struct {
		input    string
		expected string
	}{
		{" ctrl+o ", "ctrl+o"},
		{"  f5  ", "f5"},
		{"\tctrl+k\t", "ctrl+k"},
	}

	for _, tc := range testCases {
		t.Run(tc.input, func(t *testing.T) {
			result := NormalizeKey(tc.input)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestIsValidKeyFormat_AllPatterns(t *testing.T) {
	// Comprehensive pattern coverage
	validKeys := []string{
		// Single characters
		"a", "z", "0", "9", "/", "[", "]", "^", "_", "?", "@",
		// ctrl+X
		"ctrl+a", "ctrl+z", "ctrl+@", "ctrl+[",
		// alt+X
		"alt+a", "alt+z",
		// Special keys
		"enter", "esc", "tab", "space", "backspace",
		// Function keys
		"f1", "f5", "f10", "f12",
		// Navigation
		"up", "down", "left", "right", "home", "end", "pgup", "pgdown",
		// Shift combos
		"shift+tab",
		// Ctrl+nav combos
		"ctrl+up", "ctrl+down", "ctrl+left", "ctrl+right", "ctrl+home", "ctrl+end",
	}

	for _, key := range validKeys {
		t.Run(key, func(t *testing.T) {
			require.True(t, isValidKeyFormat(key), "key %q should be valid", key)
		})
	}

	invalidKeys := []string{
		// Invalid patterns
		"crtl+o",       // typo
		"ctrl space",   // missing plus
		"cmd+o",        // unsupported modifier
		"ctrl+shift+a", // double modifier
		"ctrl+9",       // number with ctrl
		"alt+1",        // number with alt
		"f0",           // invalid function key
		"f13",          // invalid function key
		"return",       // not a valid special key
		"delete",       // not a valid special key (use backspace)
		"ctrl+",        // incomplete
		"+a",           // incomplete
		"",             // empty
	}

	for _, key := range invalidKeys {
		t.Run(key, func(t *testing.T) {
			require.False(t, isValidKeyFormat(key), "key %q should be invalid", key)
		})
	}
}

// Tests for DefaultDatabasePath

func TestDefaultDatabasePath(t *testing.T) {
	// When running under `go test`, returns perles-test.db to avoid touching production db
	path := DefaultDatabasePath()
	require.NotEmpty(t, path, "DefaultDatabasePath should return a path")
	require.Contains(t, path, ".perles", "Path should contain .perles")
	require.Contains(t, path, "perles-test.db", "Path should contain perles-test.db when running tests")
}

// ValidateActions Tests

func TestValidateActions_OnlyAllows0Through9(t *testing.T) {
	// Keys 0-9 should be accepted
	validKeys := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"}

	for _, key := range validKeys {
		t.Run(key, func(t *testing.T) {
			actions := ActionsConfig{
				IssueAction: map[string]ActionConfig{
					"test": {Key: key, Command: "echo test"},
				},
			}
			err := ValidateActions(actions)
			require.NoError(t, err, "key %q should be valid", key)
		})
	}
}

func TestValidateActions_RejectsKeysOutsideRange(t *testing.T) {
	// Keys outside 0-9 should be rejected
	invalidKeys := []string{
		"a",       // letter
		"f1",      // function key
		"ctrl+1",  // modifier combo
		"ctrl+a",  // ctrl+letter
		"alt+z",   // alt combo
		"space",   // special key
		"enter",   // special key
		"q",       // letter
		"/",       // symbol
		"shift+1", // shift combo
	}

	for _, key := range invalidKeys {
		t.Run(key, func(t *testing.T) {
			actions := ActionsConfig{
				IssueAction: map[string]ActionConfig{
					"test": {Key: key, Command: "echo test"},
				},
			}
			err := ValidateActions(actions)
			require.Error(t, err)
			require.Contains(t, err.Error(), "key must be 0-9")
		})
	}
}

func TestValidateActions_AcceptsIssueActionKey(t *testing.T) {
	// New issue_action config format should work
	actions := ActionsConfig{
		IssueAction: map[string]ActionConfig{
			"claude": {
				Key:         "1",
				Command:     "tmux split-window -h 'claude \"Work on {{.ID}}\"'",
				Description: "Open Claude with current issue",
			},
			"copy_title": {
				Key:         "2",
				Command:     "echo {{.TitleText}} | pbcopy",
				Description: "Copy issue title",
			},
		},
	}
	err := ValidateActions(actions)
	require.NoError(t, err)
}

func TestValidateActions_EmptyMapValid(t *testing.T) {
	// Empty/nil actions shouldn't error
	err := ValidateActions(ActionsConfig{})
	require.NoError(t, err)

	err = ValidateActions(ActionsConfig{IssueAction: nil})
	require.NoError(t, err)

	err = ValidateActions(ActionsConfig{IssueAction: map[string]ActionConfig{}})
	require.NoError(t, err)
}

func TestValidateActions_MissingKey(t *testing.T) {
	// Empty key should return error
	actions := ActionsConfig{
		IssueAction: map[string]ActionConfig{
			"test": {Key: "", Command: "echo test"},
		},
	}
	err := ValidateActions(actions)
	require.Error(t, err)
	require.Contains(t, err.Error(), "key is required")
}

func TestValidateActions_MissingCommand(t *testing.T) {
	// Empty command should return error
	actions := ActionsConfig{
		IssueAction: map[string]ActionConfig{
			"test": {Key: "1", Command: ""},
		},
	}
	err := ValidateActions(actions)
	require.Error(t, err)
	require.Contains(t, err.Error(), "command is required")
}

// ============================================================================
// ObserverClientType Tests
// ============================================================================

func TestObserverClientType_Default(t *testing.T) {
	// Empty config should default to claude
	cfg := OrchestrationConfig{}
	require.Equal(t, client.ClientClaude, cfg.ObserverClientType(), "empty config should default to claude")
}

func TestObserverClientType_Override(t *testing.T) {
	// observer_client should override the default
	cfg := OrchestrationConfig{ObserverClient: "amp"}
	require.Equal(t, client.ClientType("amp"), cfg.ObserverClientType(), "should use configured observer_client")
}

func TestObserverClientType_AllClients(t *testing.T) {
	clients := []string{"claude", "amp", "codex", "gemini", "opencode", "cursor"}
	for _, c := range clients {
		t.Run(c, func(t *testing.T) {
			cfg := OrchestrationConfig{ObserverClient: c}
			require.Equal(t, client.ClientType(c), cfg.ObserverClientType())
		})
	}
}

func TestObserverClientType_IndependentFromOthers(t *testing.T) {
	// Observer should not be affected by Client, CoordinatorClient, or WorkerClient
	cfg := OrchestrationConfig{
		Client:            "amp",
		CoordinatorClient: "codex",
		WorkerClient:      "gemini",
	}
	require.Equal(t, client.ClientClaude, cfg.ObserverClientType(), "observer should default to claude regardless of other settings")
}

// ============================================================================
// IsObserverEnabled Tests
// ============================================================================

func TestObserverEnabled_Default(t *testing.T) {
	// ObserverEnabled should default to false
	cfg := OrchestrationConfig{}
	require.False(t, cfg.IsObserverEnabled(), "ObserverEnabled should default to false")
}

func TestObserverEnabled_ExplicitTrue(t *testing.T) {
	cfg := OrchestrationConfig{ObserverEnabled: true}
	require.True(t, cfg.IsObserverEnabled(), "explicit true should return true")
}

func TestObserverEnabled_ExplicitFalse(t *testing.T) {
	cfg := OrchestrationConfig{ObserverEnabled: false}
	require.False(t, cfg.IsObserverEnabled(), "explicit false should return false")
}

// ============================================================================
// AgentProviders Observer Tests
// ============================================================================

func TestAgentProviders_IncludesObserver(t *testing.T) {
	// Observer included when explicitly enabled
	cfg := OrchestrationConfig{ObserverEnabled: true}
	providers := cfg.AgentProviders()

	require.NotNil(t, providers[client.RoleCoordinator])
	require.NotNil(t, providers[client.RoleWorker])
	require.NotNil(t, providers[client.RoleObserver], "observer should be included when enabled")
	require.Equal(t, client.ClientClaude, providers[client.RoleObserver].Type())
}

func TestAgentProviders_ExcludesObserver(t *testing.T) {
	// Default config should not include observer
	cfg := OrchestrationConfig{}
	providers := cfg.AgentProviders()

	require.NotNil(t, providers[client.RoleCoordinator])
	require.NotNil(t, providers[client.RoleWorker])
	require.Nil(t, providers[client.RoleObserver], "observer should not be included by default")
}

func TestAgentProviders_ObserverUsesClaudeModel(t *testing.T) {
	// Observer should use claude.model by default
	cfg := OrchestrationConfig{
		ObserverEnabled: true,
		Providers: client.Settings{
			"claude": map[string]any{"model": "sonnet"},
		},
	}
	providers := cfg.AgentProviders()

	observerExt := providers[client.RoleObserver].Extensions()
	require.Equal(t, "sonnet", observerExt[client.ExtClaudeModel], "observer should use claude.model")
}

func TestAgentProviders_ObserverConfiguredClient(t *testing.T) {
	// Observer can be configured to use a different client
	cfg := OrchestrationConfig{
		ObserverEnabled: true,
		ObserverClient:  "amp",
		Providers: client.Settings{
			"amp": map[string]any{"model": "sonnet", "mode": "smart"},
		},
	}
	providers := cfg.AgentProviders()

	require.Equal(t, client.ClientType("amp"), providers[client.RoleObserver].Type())
	observerExt := providers[client.RoleObserver].Extensions()
	require.Equal(t, "sonnet", observerExt["amp.model"])
	require.Equal(t, "smart", observerExt["amp.mode"])
}

// ============================================================================
// ProviderFor Tests (observer)
// ============================================================================

func TestExtensionsForObserver_Claude_Default(t *testing.T) {
	// No model configured - extension not set, let claude pick
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientClaude).Extensions()
	_, hasModel := ext[client.ExtClaudeModel]
	require.False(t, hasModel, "observer should not set model if none configured")
}

func TestExtensionsForObserver_Claude_WithClaudeObserverOverride(t *testing.T) {
	// ClaudeObserver config takes precedence
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude":          map[string]any{"model": "opus"},
			"claude_observer": map[string]any{"model": "sonnet"},
		},
	}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientClaude).Extensions()
	require.Equal(t, "sonnet", ext[client.ExtClaudeModel], "observer should use ClaudeObserver model")
}

func TestExtensionsForObserver_Claude_FallsBackToClaude(t *testing.T) {
	// If ClaudeObserver not set, falls back to Claude config
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"claude": map[string]any{"model": "opus"},
		},
	}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientClaude).Extensions()
	require.Equal(t, "opus", ext[client.ExtClaudeModel], "observer should fall back to Claude model")
}

func TestExtensionsForObserver_Amp(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"amp": map[string]any{"model": "sonnet", "mode": "smart"},
		},
	}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientType("amp")).Extensions()
	require.Equal(t, "sonnet", ext["amp.model"])
	require.Equal(t, "smart", ext["amp.mode"])
}

func TestExtensionsForObserver_Codex(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"codex": map[string]any{"model": "gpt-6-sol"},
		},
	}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientType("codex")).Extensions()
	require.Equal(t, "gpt-6-sol", ext[client.ExtCodexModel])
}

func TestExtensionsForObserver_Gemini(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"gemini": map[string]any{"model": "gemini-3.8-flash"},
		},
	}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientType("gemini")).Extensions()
	require.Equal(t, "gemini-3.8-flash", ext[client.ExtGeminiModel])
}

func TestExtensionsForObserver_OpenCode(t *testing.T) {
	cfg := OrchestrationConfig{
		Providers: client.Settings{
			"opencode": map[string]any{"model": "anthropic/claude-opus-5-5"},
		},
	}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientType("opencode")).Extensions()
	require.Equal(t, "anthropic/claude-opus-5-5", ext[client.ExtOpenCodeModel])
}

func TestExtensionsForObserver_Unknown(t *testing.T) {
	cfg := OrchestrationConfig{}
	ext := cfg.ProviderFor(client.RoleObserver, client.ClientType("unknown")).Extensions()
	require.Empty(t, ext, "unknown client should return empty extensions")
}

// Tests for ExpandHome / ExpandPaths

// setTestHome points os.UserHomeDir at dir on every platform: it reads HOME on
// Unix and USERPROFILE on Windows.
func setTestHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

func TestExpandHome(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "bare tilde", in: "~", want: home},
		{name: "tilde slash", in: "~/.perles/sessions", want: filepath.Join(home, ".perles", "sessions")},
		{name: "tilde slash only", in: "~/", want: home},
		{name: "empty unchanged", in: "", want: ""},
		{name: "absolute unchanged", in: "/opt/perles/sessions", want: "/opt/perles/sessions"},
		{name: "relative unchanged", in: "sessions/data", want: "sessions/data"},
		{name: "tilde user unchanged", in: "~bob/sounds", want: "~bob/sounds"},
		{name: "tilde later unchanged", in: "/tmp/~/x", want: "/tmp/~/x"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ExpandHome(tt.in))
		})
	}
}

func TestConfig_ExpandPaths(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	overrides := []string{"~/.perles/sounds/a.wav", "/abs/b.wav"}
	cfg := Config{
		BeadsDir: "~/project",
		Orchestration: OrchestrationConfig{
			SessionStorage: SessionStorageConfig{BaseDir: "~/.perles/sessions"},
			Tracing:        TracingConfig{FilePath: "~/traces/traces.jsonl"},
			Templates:      TemplatesConfig{DocumentPath: "docs/proposals"},
		},
		Sound: SoundConfig{Events: map[string]SoundEventConfig{
			"workflow_complete": {Enabled: true, OverrideSounds: overrides},
			"user_notification": {Enabled: false},
		}},
	}

	cfg.ExpandPaths()

	require.Equal(t, filepath.Join(home, "project"), cfg.BeadsDir)
	require.Equal(t, filepath.Join(home, ".perles", "sessions"), cfg.Orchestration.SessionStorage.BaseDir)
	require.Equal(t, filepath.Join(home, "traces", "traces.jsonl"), cfg.Orchestration.Tracing.FilePath)
	require.Equal(t, "docs/proposals", cfg.Orchestration.Templates.DocumentPath, "relative document_path is not a filesystem path to expand")
	require.Equal(t, []string{filepath.Join(home, ".perles", "sounds", "a.wav"), "/abs/b.wav"},
		cfg.Sound.Events["workflow_complete"].OverrideSounds)
	require.True(t, cfg.Sound.Events["workflow_complete"].Enabled)
	require.Equal(t, SoundEventConfig{Enabled: false}, cfg.Sound.Events["user_notification"])
	require.Equal(t, []string{"~/.perles/sounds/a.wav", "/abs/b.wav"}, overrides,
		"the original override slice must not be mutated")
}

func TestConfig_ExpandPaths_NilSoundEvents(t *testing.T) {
	cfg := Config{}
	cfg.ExpandPaths()
	require.Nil(t, cfg.Sound.Events)
}

func TestConfig_ExpandPaths_TildePathsPassValidation(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	soundsDir := filepath.Join(home, ".perles", "sounds")
	require.NoError(t, os.MkdirAll(soundsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(soundsDir, "done.wav"), []byte("RIFF"), 0o600))

	cfg := Config{
		Orchestration: OrchestrationConfig{
			SessionStorage: SessionStorageConfig{BaseDir: "~/.perles/sessions"},
		},
		Sound: SoundConfig{Events: map[string]SoundEventConfig{
			"workflow_complete": {Enabled: true, OverrideSounds: []string{"~/.perles/sounds/done.wav"}},
		}},
	}

	// Unexpanded "~" paths are rejected...
	require.Error(t, ValidateSessionStorage(cfg.Orchestration.SessionStorage))
	require.Error(t, ValidateSound(cfg.Sound))

	// ...and accepted once expanded.
	cfg.ExpandPaths()
	require.NoError(t, ValidateSessionStorage(cfg.Orchestration.SessionStorage))
	require.NoError(t, ValidateSound(cfg.Sound))
}

// Tests for DefaultConfigTemplate structure

// unmarshalTemplateExact decodes YAML into a Config, failing on any key that
// does not map to a Config field (for example a misplaced sound: block).
func unmarshalTemplateExact(t *testing.T, yamlText string) Config {
	t.Helper()
	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(yamlText)))
	var cfg Config
	require.NoError(t, v.UnmarshalExact(&cfg), "YAML must only contain keys that map to Config fields")

	// Orchestration.Providers takes whatever is left under orchestration, so
	// check that part against the providers' registered keys.
	for block, values := range cfg.Orchestration.Providers {
		require.IsType(t, map[string]any{}, values, "orchestration.%s is not a config key", block)
		for key := range values.(map[string]any) {
			require.True(t, slices.ContainsFunc(client.ConfigKeys(), func(k client.ConfigKey) bool {
				return k.Path == block+"."+key
			}), "orchestration.%s.%s is not a config key", block, key)
		}
	}
	return cfg
}

// uncommentBlock extracts the commented-out YAML block that starts at the line
// equal to header (for example "  # timeouts:") and strips its comment markers,
// so example keys in the template can be checked against the Config schema.
func uncommentBlock(t *testing.T, template, header string) string {
	t.Helper()
	indent := header[:strings.Index(header, "#")]
	lines := strings.Split(template, "\n")
	for i, line := range lines {
		if line != header {
			continue
		}
		block := []string{indent + strings.TrimPrefix(line, indent+"# ")}
		for _, next := range lines[i+1:] {
			if next == indent+"#" {
				block = append(block, "")
				continue
			}
			if !strings.HasPrefix(next, indent+"#   ") {
				break
			}
			block = append(block, indent+strings.TrimPrefix(next, indent+"# "))
		}
		return strings.Join(block, "\n") + "\n"
	}
	t.Fatalf("commented block %q not found in template", header)
	return ""
}

func TestDefaultConfigTemplate_UnmarshalsWithoutUnknownKeys(t *testing.T) {
	cfg := unmarshalTemplateExact(t, DefaultConfigTemplate())

	// sound: must be top-level (it was nested under orchestration: and ignored).
	require.Len(t, cfg.Sound.Events, 6, "template sound events must populate Config.Sound")
	for _, name := range []string{
		"workflow_complete",
		"review_verdict_approve",
		"review_verdict_deny",
		"worker_out_of_context",
		"coordinator_out_of_context",
		"user_notification",
	} {
		require.True(t, cfg.Sound.Events[name].Enabled, "sound event %q should be enabled", name)
	}

	require.True(t, cfg.UI.ShowCounts)
	require.True(t, cfg.UI.ShowStatusBar)
	require.Equal(t, "claude", cfg.Orchestration.CoordinatorClient)
	require.Equal(t, "claude", cfg.Orchestration.WorkerClient)
	require.Len(t, cfg.Views, 1)
	require.Len(t, cfg.Views[0].Columns, len(DefaultColumns()))
	for i, col := range DefaultColumns() {
		require.Equal(t, col.Name, cfg.Views[0].Columns[i].Name)
		require.Equal(t, col.Query, cfg.Views[0].Columns[i].Query)
	}

	require.NoError(t, ValidateViews(cfg.Views))
	require.NoError(t, ValidateOrchestration(cfg.Orchestration))
	require.NoError(t, ValidateSound(cfg.Sound))
}

func TestDefaultConfigTemplate_CommentedExamplesUseKnownKeys(t *testing.T) {
	template := DefaultConfigTemplate()

	t.Run("ui.keybindings", func(t *testing.T) {
		cfg := unmarshalTemplateExact(t, "ui:\n"+uncommentBlock(t, template, "  # keybindings:"))
		require.Equal(t, KeybindingsConfig{Search: "ctrl+space", Dashboard: "ctrl+o"}, cfg.UI.Keybindings)
	})

	t.Run("orchestration.cursor", func(t *testing.T) {
		cfg := unmarshalTemplateExact(t, "orchestration:\n"+uncommentBlock(t, template, "  # cursor:"))
		require.Equal(t, "composer-1", cfg.Orchestration.Providers.String("cursor.model"))
	})

	t.Run("orchestration.workflows", func(t *testing.T) {
		cfg := unmarshalTemplateExact(t, "orchestration:\n"+uncommentBlock(t, template, "  # workflows:"))
		require.Len(t, cfg.Orchestration.Workflows, 2)
		require.False(t, cfg.Orchestration.Workflows[0].IsEnabled())
		require.NotEmpty(t, cfg.Orchestration.Workflows[1].Description)
	})

	t.Run("orchestration.timeouts", func(t *testing.T) {
		cfg := unmarshalTemplateExact(t, "orchestration:\n"+uncommentBlock(t, template, "  # timeouts:"))
		require.Equal(t, TimeoutsConfig{WorktreeCreation: 30 * time.Second}, cfg.Orchestration.Timeouts)
	})
}

func TestDefaultConfigTemplate_Comments(t *testing.T) {
	template := DefaultConfigTemplate()

	require.Contains(t, template, "#   gruvbox           - Retro groove color scheme")
	require.Contains(t, template, "# Cycle through views with ctrl+j/ctrl+n (next) and ctrl+k/ctrl+p (previous)")
	require.Contains(t, template,
		`# AI client provider for the coordinator: "claude" (default), "amp", "codex", "gemini", "opencode", or "cursor"`)
	require.Contains(t, template,
		`# AI client provider for the workers: "claude" (default), "amp", "codex", "gemini", "opencode", or "cursor"`)

	for _, stale := range []string{"Shift+J", "Ctrl+P", "file:", "coordinator_start", "workspace_setup", "max_total"} {
		require.NotContains(t, template, stale)
	}
}

func TestProviderFor_UsesRecordedClientWithRoleExtensions(t *testing.T) {
	// worker_client is claude now, but a resumed worker recorded codex: ProviderFor gives
	// codex with the codex settings, and each role gets its own extension rules.
	cfg := OrchestrationConfig{
		CoordinatorClient: "claude",
		WorkerClient:      "claude",
		Providers: client.Settings{
			"claude":          map[string]any{"model": "opus"},
			"claude_worker":   map[string]any{"model": "sonnet", "env": map[string]string{"K": "v"}},
			"claude_observer": map[string]any{"model": "haiku"},
			"codex":           map[string]any{"model": "gpt-x"},
		},
	}

	worker := cfg.ProviderFor(client.RoleWorker, client.ClientCodex)
	require.Equal(t, client.ClientCodex, worker.Type())
	require.Equal(t, map[string]any{client.ExtCodexModel: "gpt-x"}, worker.Extensions())

	require.Equal(t, "sonnet", cfg.ProviderFor(client.RoleWorker, client.ClientClaude).Extensions()[client.ExtClaudeModel])
	coord := cfg.ProviderFor(client.RoleCoordinator, client.ClientClaude)
	require.Equal(t, "opus", coord.Extensions()[client.ExtClaudeModel])
	require.NotContains(t, coord.Extensions(), client.ExtClaudeEnv)
	require.Equal(t, "haiku", cfg.ProviderFor(client.RoleObserver, client.ClientClaude).Extensions()[client.ExtClaudeModel])

	// AgentProviders is built from ProviderFor, so the two agree.
	providers := cfg.AgentProviders()
	require.Equal(t, cfg.ProviderFor(client.RoleWorker, client.ClientClaude).Extensions(), providers[client.RoleWorker].Extensions())
}
