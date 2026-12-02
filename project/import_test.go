package project

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/descope/descopecli/shared"
	"github.com/descope/go-sdk/descope"
	"github.com/descope/go-sdk/descope/client"
	mgmt "github.com/descope/go-sdk/descope/tests/mocks/mgmt"
)

const testImportID = "import-1"

func useMockProject(t *testing.T, mockProject *mgmt.MockProject, timeout time.Duration) {
	previousClient, previousAsync, previousTimeout, previousInterval := shared.Descope, Flags.Async, Flags.Timeout, importPollInterval
	t.Cleanup(func() {
		shared.Descope, Flags.Async, Flags.Timeout, importPollInterval = previousClient, previousAsync, previousTimeout, previousInterval
	})
	shared.Descope = &client.DescopeClient{Management: &mgmt.MockManagement{MockProject: mockProject}}
	Flags.Async = true
	Flags.Timeout = timeout
	importPollInterval = time.Millisecond
}

func startedImport(t *testing.T, req *descope.ImportSnapshotRequest) *mgmt.MockProject {
	return &mgmt.MockProject{
		ImportSnapshotAsyncAssert: func(got *descope.ImportSnapshotRequest) {
			if got != req {
				t.Errorf("unexpected import request %v", got)
			}
		},
		ImportSnapshotAsyncResponse: &descope.ImportSnapshotAsyncResponse{ImportID: testImportID},
	}
}

func TestImportPollsUntilCompleted(t *testing.T) {
	req := &descope.ImportSnapshotRequest{Files: map[string]any{"a.json": map[string]any{}}}
	mockProject := startedImport(t, req)
	polls := 0
	mockProject.GetImportSnapshotProcessResponse = &descope.ImportSnapshotProcess{Status: descope.ImportSnapshotStatusRunning}
	mockProject.GetImportSnapshotProcessAssert = func(importID string) {
		if importID != testImportID {
			t.Errorf("polled import %q", importID)
		}
		polls++
		if polls == 3 {
			mockProject.GetImportSnapshotProcessResponse = &descope.ImportSnapshotProcess{Status: descope.ImportSnapshotStatusCompleted}
		}
	}
	useMockProject(t, mockProject, time.Minute)

	if err := (&importer{}).Import(req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if polls != 3 {
		t.Errorf("expected 3 polls, got %d", polls)
	}
}

func TestImportFailedStopsPolling(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	polls := 0
	mockProject.GetImportSnapshotProcessAssert = func(string) { polls++ }
	mockProject.GetImportSnapshotProcessResponse = &descope.ImportSnapshotProcess{
		Status: descope.ImportSnapshotStatusFailed,
		Error:  "flows failed",
		Steps: []*descope.ImportSnapshotStep{{
			Name:     "flows",
			Status:   descope.ImportSnapshotStatusFailed,
			Failures: []*descope.ImportSnapshotStepFailure{{Item: "sign-up", Error: "bad flow"}},
		}},
	}
	useMockProject(t, mockProject, time.Minute)

	err := (&importer{}).Import(req)
	if err == nil || err.Error() != "snapshot import failed" {
		t.Fatalf("expected import failure, got %v", err)
	}
	if polls != 1 {
		t.Errorf("expected 1 poll, got %d", polls)
	}
}

func TestImportTimeout(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	mockProject.GetImportSnapshotProcessResponse = &descope.ImportSnapshotProcess{Status: descope.ImportSnapshotStatusRunning}
	useMockProject(t, mockProject, 5*time.Millisecond)

	err := (&importer{}).Import(req)
	if err == nil || !strings.Contains(err.Error(), "did not finish within 5ms") || !strings.Contains(err.Error(), "safe to run it again") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestImportConflict(t *testing.T) {
	mockProject := &mgmt.MockProject{
		ImportSnapshotAsyncError: &descope.Error{Code: "E000000", Info: map[string]any{descope.ErrorInfoKeys.HTTPResponseStatusCode: http.StatusConflict}},
		GetImportSnapshotProcessAssert: func(string) {
			t.Error("polled after a rejected start")
		},
	}
	useMockProject(t, mockProject, time.Minute)

	err := (&importer{}).Import(&descope.ImportSnapshotRequest{})
	if err == nil || !strings.Contains(err.Error(), "another snapshot import is already running") {
		t.Fatalf("expected conflict error, got %v", err)
	}
}

func TestImportStartErrorPassesThrough(t *testing.T) {
	startErr := errors.New("boom")
	useMockProject(t, &mgmt.MockProject{ImportSnapshotAsyncError: startErr}, time.Minute)

	if err := (&importer{}).Import(&descope.ImportSnapshotRequest{}); !errors.Is(err, startErr) {
		t.Fatalf("expected start error, got %v", err)
	}
}

func TestImportPollErrorSaysImportMayStillRun(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	pollErr := errors.New("network down")
	mockProject.GetImportSnapshotProcessError = pollErr
	useMockProject(t, mockProject, time.Minute)

	err := (&importer{}).Import(req)
	if !errors.Is(err, pollErr) || !strings.Contains(err.Error(), "may still be running") {
		t.Fatalf("expected poll error, got %v", err)
	}
}

func TestImportWithoutAsyncCallsSyncImport(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	syncCalls := 0
	mockProject := &mgmt.MockProject{
		ImportSnapshotAssert: func(got *descope.ImportSnapshotRequest) {
			if got != req {
				t.Errorf("unexpected import request %v", got)
			}
			syncCalls++
		},
		ImportSnapshotAsyncAssert: func(*descope.ImportSnapshotRequest) {
			t.Error("started an async import without --async")
		},
		GetImportSnapshotProcessAssert: func(string) {
			t.Error("polled without --async")
		},
	}
	useMockProject(t, mockProject, time.Minute)
	Flags.Async = false

	if err := (&importer{}).Import(req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if syncCalls != 1 {
		t.Errorf("expected 1 sync import, got %d", syncCalls)
	}
}
