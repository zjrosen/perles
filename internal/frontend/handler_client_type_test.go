package frontend

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/zjrosen/perles/internal/orchestration/session"
)

// writeSessionMetadata writes meta as the metadata.json of a new session under
// baseDir/app/date/id and returns the session directory.
func writeSessionMetadata(t *testing.T, baseDir, id string, meta *session.Metadata) string {
	t.Helper()
	dir := filepath.Join(baseDir, "app", "2026-12-26", id)
	require.NoError(t, os.MkdirAll(dir, 0750))
	meta.SessionID = id
	meta.SessionDir = dir
	meta.StartTime = time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	meta.Status = session.StatusRunning
	require.NoError(t, meta.Save(dir))
	return dir
}

// loadSessionJSON calls POST /api/load-session for dir and returns the response body
// decoded generically, to check which keys are present.
func loadSessionJSON(t *testing.T, baseDir, dir string) map[string]any {
	t.Helper()
	mux := createTestMux(NewHandler(baseDir, createTestFS(), nil))
	req := httptest.NewRequest(http.MethodPost, "/api/load-session", bytes.NewBufferString(makeLoadSessionBody(t, dir)))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var raw map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
	return raw
}

func TestHandler_LoadSession_PerProcessClientType(t *testing.T) {
	baseDir := t.TempDir()
	dir := writeSessionMetadata(t, baseDir, "mixed", &session.Metadata{
		CoordinatorClientType: "amp",
		CoordinatorTransport:  "cli",
		Workers: []session.WorkerMetadata{
			{ID: "worker-1", ProcessIdentity: session.ProcessIdentity{ClientType: "codex", Transport: "cli"}},
			{ID: "worker-2"}, // not recorded
		},
		Observer: &session.ObserverMetadata{ProcessIdentity: session.ProcessIdentity{ClientType: "gemini", Transport: "cli"}},
	})

	raw := loadSessionJSON(t, baseDir, dir)
	meta := raw["metadata"].(map[string]any)
	require.Equal(t, "amp", meta["coordinator_client_type"])
	require.Equal(t, "gemini", meta["observer_client_type"])
	workers := meta["workers"].([]any)
	require.Equal(t, "codex", workers[0].(map[string]any)["client_type"])
	require.NotContains(t, workers[1].(map[string]any), "client_type", "omitted when absent")
}

func TestHandler_LoadSession_NoPerProcessClientType(t *testing.T) {
	// A session written before per-process identities: no new keys in the response.
	baseDir := t.TempDir()
	dir := writeSessionMetadata(t, baseDir, "old", &session.Metadata{
		ClientType: "claude",
		Workers:    []session.WorkerMetadata{{ID: "worker-1", HeadlessSessionRef: "ref"}},
		Observer:   &session.ObserverMetadata{HeadlessSessionRef: "obs"},
	})

	raw := loadSessionJSON(t, baseDir, dir)
	meta := raw["metadata"].(map[string]any)
	require.Equal(t, "claude", meta["client_type"])
	require.NotContains(t, meta, "coordinator_client_type")
	require.NotContains(t, meta, "observer_client_type")
	require.NotContains(t, meta["workers"].([]any)[0].(map[string]any), "client_type")
}

func TestHandler_ListSessions_ClientTypeFallsBackToCoordinator(t *testing.T) {
	baseDir := t.TempDir()
	writeSessionMetadata(t, baseDir, "a-recorded", &session.Metadata{CoordinatorClientType: "codex"})
	writeSessionMetadata(t, baseDir, "b-session-level", &session.Metadata{ClientType: "amp", CoordinatorClientType: "codex"})
	writeSessionMetadata(t, baseDir, "c-none", &session.Metadata{})

	mux := createTestMux(NewHandler(baseDir, createTestFS(), nil))
	req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp SessionListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	got := map[string]string{}
	for _, s := range resp.Apps[0].Dates[0].Sessions {
		got[s.ID] = s.ClientType
	}
	require.Equal(t, map[string]string{"a-recorded": "codex", "b-session-level": "amp", "c-none": ""}, got)
}
