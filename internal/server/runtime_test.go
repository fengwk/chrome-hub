package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/store"
)

type degradedRuntime struct {
	Runtime
}

func (degradedRuntime) Status(id string) runtime.InstanceInfo {
	return runtime.InstanceInfo{ProfileID: id, Status: runtime.StatusRunning, VNCError: "display not ready"}
}

func (degradedRuntime) Stop(context.Context, string) error {
	return errors.New("process still running")
}

func TestAdminReportsVNCFailureAndKeepsProfileIfStopFails(t *testing.T) {
	env := newFullTestEnv(t, nil)
	env.srv.deps.Runtime = degradedRuntime{env.rtMgr}
	_, err := env.db.CreateProfile(t.Context(), store.Profile{ID: "work", Name: "Work", MaxSessions: 1})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/v1/admin/browsers/work"
	rec := env.do(http.MethodGet, path, testAdminKey, nil)
	var got struct {
		Browser struct {
			Status   string `json:"status"`
			VNCError string `json:"vncError"`
		} `json:"browser"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.Browser.Status != "running" || got.Browser.VNCError != "display not ready" {
		t.Fatalf("unexpected browser state: status=%d browser=%+v err=%v", rec.Code, got.Browser, err)
	}
	rec = env.do(http.MethodDelete, path, testAdminKey, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("delete after failed stop returned %d", rec.Code)
	}
	if _, err := env.db.GetProfile(t.Context(), "work"); err != nil {
		t.Fatalf("lost profile after failed stop: %v", err)
	}
}
