package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kut1nashi/agentboard/internal/model"
)

func TestParseCodexRolloutBasic(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	path := filepath.Join(dir, "rollout-2026-12-29-abc.jsonl")

	content := strings.Join([]string{
		`{"timestamp":"2026-12-29T19:58:00Z","type":"session_meta","payload":{"id":"codex-thread-01","cwd":"E:\\work\\demo-app","model":"gpt-5-codex"}}`,
		`{"timestamp":"2026-12-29T19:59:10Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":42000,"cached_input_tokens":18000,"output_tokens":1250}}}}`,
		`{"timestamp":"2026-12-29T19:59:30Z","type":"event_msg","payload":{"type":"agent_message","message":"Running unit tests now"}}`,
	}, "\n") + "\n"

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	sessions, err := ScanCodexDir(dir, Options{Now: now, ContextWindow: 200000, ActiveThreshold: 2 * time.Minute})
	if err != nil {
		t.Fatalf("ScanCodexDir error: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.SessionID != "codex-thread-01" {
		t.Errorf("SessionID = %q, want codex-thread-01", s.SessionID)
	}
	if s.Project != "demo-app" {
		t.Errorf("Project = %q, want demo-app", s.Project)
	}
	if s.Model != "gpt-5-codex" {
		t.Errorf("Model = %q, want gpt-5-codex", s.Model)
	}
	if s.TokensIn != 42000 || s.TokensCached != 18000 || s.TokensOut != 1250 {
		t.Errorf("unexpected tokens: in=%d cached=%d out=%d", s.TokensIn, s.TokensCached, s.TokensOut)
	}
	if s.ContextPct != 21.0 {
		t.Errorf("ContextPct = %.1f, want 21.0", s.ContextPct)
	}
	if !s.ContextEstimated {
		t.Errorf("expected ContextEstimated=true")
	}
	if s.Status != model.StatusRunning {
		t.Errorf("Status = %s, want running", s.Status)
	}
	if s.Note != "Running unit tests now" {
		t.Errorf("Note = %q, want Running unit tests now", s.Note)
	}
}

func TestParseCodexLargeFileTailTruncation(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	path := filepath.Join(dir, "rollout-large.jsonl")

	var sb strings.Builder
	// Metadata only appears at line 1.
	sb.WriteString(`{"timestamp":"2026-12-29T18:00:00Z","type":"session_meta","payload":{"id":"codex-big-99","cwd":"/srv/projects/bigrepo","model":"gpt-5-codex"}}` + "\n")
	// Write ~800 KB of filler lines to guarantee truncation against 64 KB tail limit.
	filler := strings.Repeat("x", 200)
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&sb, `{"timestamp":"2026-12-29T19:00:00Z","type":"event_msg","payload":{"type":"log","message":"%s"}}`+"\n", filler)
	}
	// Corrupted line should be safely ignored.
	sb.WriteString("{not valid json\n")
	// Final token & completion event.
	sb.WriteString(`{"timestamp":"2026-12-29T19:50:00Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100000,"cached_input_tokens":20000,"output_tokens":3400}}}}` + "\n")
	sb.WriteString(`{"timestamp":"2026-12-29T19:51:00Z","type":"event_msg","payload":{"type":"task_complete","message":"Finished refactor"}}` + "\n")

	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	sess, ok, err := ParseCodexFile(path, Options{
		TailBytes:     64 * 1024,
		ContextWindow: 200000,
		Now:           now,
	})
	if err != nil || !ok {
		t.Fatalf("ParseCodexFile failed: ok=%v err=%v", ok, err)
	}
	if sess.SessionID != "codex-big-99" {
		t.Errorf("SessionID = %q, want codex-big-99 (from head metadata)", sess.SessionID)
	}
	if sess.Project != "bigrepo" {
		t.Errorf("Project = %q, want bigrepo", sess.Project)
	}
	if sess.TokensIn != 100000 || sess.TokensOut != 3400 {
		t.Errorf("unexpected tokens: in=%d out=%d", sess.TokensIn, sess.TokensOut)
	}
	if sess.ContextPct != 50.0 {
		t.Errorf("ContextPct = %.1f, want 50.0", sess.ContextPct)
	}
	if sess.Status != model.StatusDone {
		t.Errorf("Status = %s, want done", sess.Status)
	}
}

func TestParseClaudeSessionLog(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	path := filepath.Join(dir, "session-xyz.jsonl")

	content := strings.Join([]string{
		`{"timestamp":"2026-12-29T19:55:00Z","sessionId":"claude-007","cwd":"C:\\dev\\payments","type":"user","message":{"role":"user","content":"Add retry logic"}}`,
		`{"timestamp":"2026-12-29T19:59:20Z","sessionId":"claude-007","cwd":"C:\\dev\\payments","type":"assistant","message":{"role":"assistant","model":"claude-sonnet-4","usage":{"input_tokens":15000,"cache_read_input_tokens":35000,"cache_creation_input_tokens":5000,"output_tokens":900},"content":[{"type":"tool_use","name":"Bash"}]}}`,
	}, "\n") + "\n"

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	sessions, err := ScanClaudeDir(dir, Options{Now: now, ContextWindow: 200000, ActiveThreshold: 2 * time.Minute})
	if err != nil {
		t.Fatalf("ScanClaudeDir error: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(sessions))
	}
	s := sessions[0]
	if s.SessionID != "claude-007" {
		t.Errorf("SessionID = %q, want claude-007", s.SessionID)
	}
	if s.Project != "payments" {
		t.Errorf("Project = %q, want payments", s.Project)
	}
	if s.Model != "claude-sonnet-4" {
		t.Errorf("Model = %q, want claude-sonnet-4", s.Model)
	}
	if s.TokensIn != 15000 || s.TokensCached != 40000 || s.TokensOut != 900 {
		t.Errorf("unexpected tokens: in=%d cached=%d out=%d", s.TokensIn, s.TokensCached, s.TokensOut)
	}
	if s.ContextPct != 27.5 {
		t.Errorf("ContextPct = %.1f, want 27.5", s.ContextPct)
	}
	if s.Status != model.StatusRunning {
		t.Errorf("Status = %s, want running", s.Status)
	}
	if s.Note != "tool: Bash" {
		t.Errorf("Note = %q, want tool: Bash", s.Note)
	}
}
