package cli

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Kut1nashi/agentboard/internal/focus"
	"github.com/Kut1nashi/agentboard/internal/hub"
	"github.com/Kut1nashi/agentboard/internal/model"
	"github.com/Kut1nashi/agentboard/internal/server"
)

func TestCLIVersionAndHooks(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Run([]string{"version"}, &out, &errBuf); code != 0 {
		t.Fatalf("version exit code = %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "agentboard") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	for _, agent := range []string{"claude", "codex", "generic"} {
		out.Reset()
		errBuf.Reset()
		if code := Run([]string{"hooks", "--agent", agent}, &out, &errBuf); code != 0 {
			t.Fatalf("hooks --agent %s failed: %d %s", agent, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "agentboard notify") {
			t.Fatalf("hooks --agent %s missing notify command: %q", agent, out.String())
		}
	}
}

func TestCLINotifyAndStatusRoundTrip(t *testing.T) {
	h := hub.New(hub.Config{WarnWait: 60 * time.Second})
	srv := server.New(h, func(query string) (focus.Result, error) {
		return focus.Result{Focused: true}, nil
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	var out, errBuf bytes.Buffer
	code := Run([]string{
		"notify",
		"--server", ts.URL,
		"--session", "cli-1",
		"--agent", "codex",
		"--status", "waiting_approval",
		"--project", "agentboard",
		"--note", "Approve build",
		"--context-pct", "33.5",
		"--tokens-in", "15000",
		"--tokens-out", "600",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("notify failed: code=%d stderr=%s", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = Run([]string{"status", "--server", ts.URL, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("status --json failed: code=%d stderr=%s", code, errBuf.String())
	}

	var snap model.Snapshot
	if err := json.Unmarshal(out.Bytes(), &snap); err != nil {
		t.Fatalf("decode status json failed: %v\nraw=%s", err, out.String())
	}
	if snap.Summary.Total != 1 || snap.Sessions[0].SessionID != "cli-1" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if snap.Sessions[0].ContextPct != 33.5 || snap.Sessions[0].TokensIn != 15000 {
		t.Fatalf("unexpected metrics: %+v", snap.Sessions[0])
	}
}
