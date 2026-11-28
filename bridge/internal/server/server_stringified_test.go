package server

// Board T-055, spec-exec end-to-end: a spec whose command arrives as a
// stringified-list STRING (a Python repr / JSON of a list the node's
// registry served as one scalar — the dockerlog `starting "['python'"`
// shape) answers the qualified terminal missing_interpreter envelope
// (200 "failed", no start, no retries) instead of a cryptic 422: the
// node can tell "edit the capability" — the runner NEVER saw the task.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/iowap-org/iowap-bridge-daemon/internal/provider"
)

func TestExecSpecStringifiedCommandTerminalEnvelope(t *testing.T) {
	s := newTestServer(t, newComfyStub())
	body := `{"task_id":"t-t055","params":{},"timeout_s":10,
	          "spec":{"type":"process","command":["['python', 'scripts/systeminfo.py']"],"stdin_json":false}}`
	rec := doReq(t, s, "POST", "/v1/exec/never.registered", testToken, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("stringified spec exec = %d, want 200 task envelope (body: %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Bridge-Exec"); got != "spec" {
		t.Errorf("X-Bridge-Exec = %q, want spec", got)
	}
	var resp struct {
		Status string `json:"status"`
		Error  struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response not JSON: %v", err)
	}
	if resp.Status != "failed" {
		t.Errorf("status = %q (body: %s), want failed", resp.Status, rec.Body.String())
	}
	if resp.Error.Code != provider.CodeMissingInterpreter {
		t.Errorf("error.code = %q, want missing_interpreter (T-055 qualified class)", resp.Error.Code)
	}
	if resp.Error.Retryable {
		t.Error("error.retryable = true, want false — nothing retries a broken command shape")
	}
	if !strings.Contains(resp.Error.Message, "stringified list") ||
		!strings.Contains(resp.Error.Message, "edit the capability (fields or script upload)") {
		t.Errorf("error.message = %q, want the edit-the-capability hint", resp.Error.Message)
	}
	if strings.Contains(resp.Error.Message, "starting ") {
		t.Errorf("error.message = %q looks like a start attempt — the dockerlog failure shape must stay dead", resp.Error.Message)
	}
}

// The strict contract stays a 422: a plain (non-list-shaped) string
// command is a mis-shaped SPEC (spec.invalid), unchanged.
func TestExecSpecPlainStringCommandStill422(t *testing.T) {
	s := newTestServer(t, newComfyStub())
	body := `{"task_id":"t-plain","params":{},"timeout_s":10,
	          "spec":{"type":"process","command":"python scripts/tool.py","stdin_json":false}}`
	rec := doReq(t, s, "POST", "/v1/exec/x.cap", testToken, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("plain-string spec = %d, want 422 spec.invalid (body: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "spec.invalid") {
		t.Errorf("body %s lacks the spec.invalid code", rec.Body.String())
	}
}
