package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	mockProject.ImportSnapshotAsyncError = &descope.Error{Code: "E000000", Info: map[string]any{descope.ErrorInfoKeys.HTTPResponseStatusCode: http.StatusConflict}}
	mockProject.GetImportSnapshotProcessAssert = func(string) {
		t.Error("polled after a rejected start")
	}
	useMockProject(t, mockProject, time.Minute)

	err := (&importer{}).Import(req)
	if err == nil || !strings.Contains(err.Error(), "another snapshot import is already running") {
		t.Fatalf("expected conflict error, got %v", err)
	}
}

func TestImportStartErrorPassesThrough(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	startErr := errors.New("boom")
	mockProject := startedImport(t, req)
	mockProject.ImportSnapshotAsyncError = startErr
	useMockProject(t, mockProject, time.Minute)

	if err := (&importer{}).Import(req); !errors.Is(err, startErr) {
		t.Fatalf("expected start error, got %v", err)
	}
}

func serverError(statusCode int) *descope.Error {
	return &descope.Error{Code: "E000000", Info: map[string]any{descope.ErrorInfoKeys.HTTPResponseStatusCode: statusCode}}
}

func TestImportRetriesTransientPollErrors(t *testing.T) {
	for _, transientErr := range []error{errors.New("network down"), serverError(http.StatusBadGateway), serverError(http.StatusTooManyRequests), descope.ErrInvalidResponse} {
		t.Run(transientErr.Error(), func(t *testing.T) {
			req := &descope.ImportSnapshotRequest{}
			mockProject := startedImport(t, req)
			polls := 0
			mockProject.GetImportSnapshotProcessError = transientErr
			mockProject.GetImportSnapshotProcessAssert = func(string) {
				polls++
				if polls == 2 {
					mockProject.GetImportSnapshotProcessError = nil
					mockProject.GetImportSnapshotProcessResponse = &descope.ImportSnapshotProcess{Status: descope.ImportSnapshotStatusCompleted}
				}
			}
			useMockProject(t, mockProject, time.Minute)

			if err := (&importer{}).Import(req); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if polls != 2 {
				t.Errorf("expected 2 polls, got %d", polls)
			}
		})
	}
}

func TestImportTransientPollErrorsUntilTimeout(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	unavailableErr := serverError(http.StatusServiceUnavailable)
	mockProject.GetImportSnapshotProcessError = unavailableErr
	useMockProject(t, mockProject, 5*time.Millisecond)

	err := (&importer{}).Import(req)
	if !errors.Is(err, unavailableErr) || !strings.Contains(err.Error(), "did not finish within 5ms") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestImportPollNotFoundSaysImportMayHaveFinished(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	polls := 0
	mockProject.GetImportSnapshotProcessAssert = func(string) { polls++ }
	notFoundErr := serverError(http.StatusNotFound)
	mockProject.GetImportSnapshotProcessError = notFoundErr
	useMockProject(t, mockProject, time.Minute)

	err := (&importer{}).Import(req)
	if !errors.Is(err, notFoundErr) || !strings.Contains(err.Error(), "the import may have finished and it is safe to run it again") {
		t.Fatalf("expected not found error, got %v", err)
	}
	if polls != 1 {
		t.Errorf("expected 1 poll, got %d", polls)
	}
}

func TestImportPollErrorSaysImportMayStillRun(t *testing.T) {
	req := &descope.ImportSnapshotRequest{}
	mockProject := startedImport(t, req)
	polls := 0
	mockProject.GetImportSnapshotProcessAssert = func(string) { polls++ }
	pollErr := serverError(http.StatusForbidden)
	mockProject.GetImportSnapshotProcessError = pollErr
	useMockProject(t, mockProject, time.Minute)

	err := (&importer{}).Import(req)
	if !errors.Is(err, pollErr) || !strings.Contains(err.Error(), "may still be running") {
		t.Fatalf("expected poll error, got %v", err)
	}
	if polls != 1 {
		t.Errorf("expected 1 poll, got %d", polls)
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

func TestImportRejectsNonPositiveTimeout(t *testing.T) {
	mockProject := &mgmt.MockProject{
		ImportSnapshotAsyncAssert: func(*descope.ImportSnapshotRequest) {
			t.Error("started an import with a non-positive timeout")
		},
	}
	useMockProject(t, mockProject, 0)

	err := (&importer{}).Import(&descope.ImportSnapshotRequest{})
	if err == nil || !strings.Contains(err.Error(), "--timeout flag must be a positive duration") {
		t.Fatalf("expected timeout validation error, got %v", err)
	}
}

func TestImportFailedJSONPrintsOneDocument(t *testing.T) {
	if os.Getenv("DESCOPECLI_IMPORT_FAILED_JSON_CHILD") == "1" {
		req := &descope.ImportSnapshotRequest{}
		mockProject := startedImport(t, req)
		mockProject.GetImportSnapshotProcessResponse = &descope.ImportSnapshotProcess{Status: descope.ImportSnapshotStatusFailed, Error: "flows failed"}
		useMockProject(t, mockProject, time.Minute)
		shared.Flags.Json = true
		shared.ExitWithStatus((&importer{}).Import(req))
	}

	child := exec.Command(os.Args[0], "-test.run=^TestImportFailedJSONPrintsOneDocument$")
	child.Env = append(os.Environ(), "DESCOPECLI_IMPORT_FAILED_JSON_CHILD=1")
	output, err := child.Output()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("expected exit code 1, got %v", err)
	}

	decoder := json.NewDecoder(bytes.NewReader(output))
	var process descope.ImportSnapshotProcess
	if err := decoder.Decode(&process); err != nil {
		t.Fatalf("failed to decode output %q: %v", output, err)
	}
	if process.Status != descope.ImportSnapshotStatusFailed || process.Error != "flows failed" {
		t.Errorf("unexpected process %+v", process)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Errorf("expected a single JSON document, got extra output %v", extra)
	}
}

func TestImportPollStopsAtTimeoutDeadline(t *testing.T) {
	releaseHangingPoll := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"importId":"` + testImportID + `"}`))
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/"+testImportID) {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		select {
		case <-r.Context().Done():
		case <-releaseHangingPoll:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(releaseHangingPoll) })

	descopeClient, err := client.NewWithConfig(&client.Config{ProjectID: "P2test", ManagementKey: "K2test", DescopeBaseURL: server.URL, RequestTimeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}
	useMockProject(t, nil, 50*time.Millisecond)
	shared.Descope = descopeClient

	started := time.Now()
	err = (&importer{}).Import(&descope.ImportSnapshotRequest{})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not finish within 50ms") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("poll ran past the timeout deadline for %s", elapsed)
	}
}
