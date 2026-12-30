package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Kut1nashi/agentboard/internal/focus"
	"github.com/Kut1nashi/agentboard/internal/hub"
	"github.com/Kut1nashi/agentboard/internal/model"
)

func TestServerHTTPAndSSEEndToEnd(t *testing.T) {
	h := hub.New(hub.Config{WarnWait: 60 * time.Second})
	var focusedQuery string
	srv := New(h, func(query string) (focus.Result, error) {
		focusedQuery = query
		return focus.Result{
			Focused: true,
			Window:  focus.WindowInfo{PID: 1234, Title: "Windows Terminal"},
			Message: "mock focused " + query,
		}, nil
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Close() }()

	baseURL := "http://" + ln.Addr().String()

	// 1. Verify GET / returns embedded HTML.
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "agentboard") {
		t.Fatalf("unexpected GET / response: status=%d len=%d", resp.StatusCode, len(body))
	}

	// 2. Connect SSE client before posting hook event.
	sseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+"/api/events", nil)
	sseResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events failed: %v", err)
	}
	defer sseResp.Body.Close()

	reader := bufio.NewReader(sseResp.Body)
	readSnapshot := func() model.Snapshot {
		t.Helper()
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("SSE read failed: %v", err)
			}
			if strings.HasPrefix(line, "data: ") {
				var snap model.Snapshot
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snap); err != nil {
					t.Fatalf("SSE JSON decode failed: %v", err)
				}
				return snap
			}
		}
	}

	initial := readSnapshot()
	if initial.Summary.Total != 0 {
		t.Fatalf("expected 0 initial sessions, got %d", initial.Summary.Total)
	}

	// 3. POST /api/hook writes session.
	hookBody := `{"session_id":"e2e-1","agent":"codex","project":"demo","status":"waiting_approval","window_hint":"Windows Terminal","note":"approve rm","context_pct":42.5,"tokens_in":12000,"tokens_out":800}`
	hResp, err := http.Post(baseURL+"/api/hook", "application/json", strings.NewReader(hookBody))
	if err != nil {
		t.Fatalf("POST /api/hook failed: %v", err)
	}
	hResp.Body.Close()
	if hResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/hook status = %d, want 200", hResp.StatusCode)
	}

	// 4. SSE receives pushed update.
	pushed := readSnapshot()
	if pushed.Summary.Total != 1 || pushed.Summary.Waiting != 1 {
		t.Fatalf("unexpected SSE snapshot summary: %+v", pushed.Summary)
	}
	if pushed.Sessions[0].ContextPct != 42.5 || pushed.Sessions[0].ContextEstimated {
		t.Fatalf("unexpected context fields: %+v", pushed.Sessions[0])
	}

	// 5. GET /api/sessions returns complete JSON.
	sResp, err := http.Get(baseURL + "/api/sessions")
	if err != nil {
		t.Fatalf("GET /api/sessions failed: %v", err)
	}
	var snap model.Snapshot
	if err := json.NewDecoder(sResp.Body).Decode(&snap); err != nil {
		sResp.Body.Close()
		t.Fatalf("decode /api/sessions failed: %v", err)
	}
	sResp.Body.Close()
	if len(snap.Sessions) != 1 || snap.Sessions[0].SessionID != "e2e-1" {
		t.Fatalf("unexpected /api/sessions payload: %+v", snap)
	}

	// 6. POST /api/focus invokes FocusFunc for loopback client.
	fResp, err := http.Post(baseURL+"/api/focus", "application/json", bytes.NewBufferString(`{"query":"Windows Terminal"}`))
	if err != nil {
		t.Fatalf("POST /api/focus failed: %v", err)
	}
	fResp.Body.Close()
	if fResp.StatusCode != http.StatusOK || focusedQuery != "Windows Terminal" {
		t.Fatalf("unexpected focus result: status=%d query=%q", fResp.StatusCode, focusedQuery)
	}
}

func TestReadOnlyLANRejectsRemoteHookAndFocus(t *testing.T) {
	h := hub.New(hub.Config{
		WarnWait:    60 * time.Second,
		ReadOnlyLAN: true,
	})
	called := false
	srv := New(h, func(query string) (focus.Result, error) {
		called = true
		return focus.Result{Focused: true}, nil
	})

	// Remote LAN client attempting POST /api/hook must get 403 Forbidden.
	reqHook := httptest.NewRequest(http.MethodPost, "/api/hook", strings.NewReader(`{"session_id":"x","agent":"codex","status":"running"}`))
	reqHook.RemoteAddr = "192.168.1.42:54321"
	wHook := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wHook, reqHook)
	if wHook.Code != http.StatusForbidden {
		t.Fatalf("remote POST /api/hook code = %d, want 403", wHook.Code)
	}

	// Remote LAN client attempting POST /api/focus must get 403 Forbidden.
	reqFocus := httptest.NewRequest(http.MethodPost, "/api/focus", strings.NewReader(`{"query":"Terminal"}`))
	reqFocus.RemoteAddr = "192.168.1.42:54322"
	wFocus := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wFocus, reqFocus)
	if wFocus.Code != http.StatusForbidden {
		t.Fatalf("remote POST /api/focus code = %d, want 403", wFocus.Code)
	}
	if called {
		t.Fatalf("focus function must not be invoked for remote client")
	}

	// Remote LAN client reading GET /api/sessions MUST succeed (read-only).
	reqGet := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	reqGet.RemoteAddr = "192.168.1.42:54323"
	wGet := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("remote GET /api/sessions code = %d, want 200", wGet.Code)
	}
}

type sseRecorder struct {
	*httptest.ResponseRecorder
	notify chan struct{}
}

func newSSERecorder() *sseRecorder {
	return &sseRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		notify:           make(chan struct{}, 16),
	}
}

func (r *sseRecorder) Flush() {
	r.ResponseRecorder.Flush()
	select {
	case r.notify <- struct{}{}:
	default:
	}
}

func parseSSESnapshots(t *testing.T, body string) []model.Snapshot {
	t.Helper()
	var out []model.Snapshot
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "data: ") {
			var snap model.Snapshot
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snap); err != nil {
				t.Fatalf("SSE JSON decode failed: %v\nline=%s", err, line)
			}
			out = append(out, snap)
		}
	}
	return out
}

func TestLANRedactionConsistentAcrossGETAndSSE(t *testing.T) {
	now := time.Now().UTC()
	h := hub.New(hub.Config{
		WarnWait:    60 * time.Second,
		ReadOnlyLAN: true,
	})
	h.MergeScanned([]model.Session{
		{
			SessionID:    "sec-1",
			Agent:        "codex",
			Project:      "secret-app",
			CWD:          `C:\Users\alice\private\secret-app`,
			Model:        "gpt-5",
			Status:       model.StatusWaitingApproval,
			Attention:    true,
			WindowHint:   "Windows Terminal - secret-app",
			Note:         "Approve deploying API key rotation",
			FilePath:     `C:\Users\alice\.codex\sessions\rollout-1.jsonl`,
			TokensIn:     1000,
			TokensOut:    200,
			Source:       "codex_jsonl",
			WaitingSince: now.Add(-90 * time.Second),
			UpdatedAt:    now,
		},
		{
			SessionID: "empty-note",
			Agent:     "claude",
			Project:   `C:\Users\alice\work\demo-proj`,
			CWD:       `C:\Users\alice\work\demo-proj`,
			Status:    model.StatusRunning,
			Note:      "",
			Source:    "claude_jsonl",
			UpdatedAt: now,
		},
	})

	assertRedacted := func(label string, snap model.Snapshot) {
		t.Helper()
		if len(snap.Sessions) != 2 {
			t.Fatalf("%s: expected 2 sessions, got %d", label, len(snap.Sessions))
		}
		var s1, s2 model.Session
		for _, s := range snap.Sessions {
			switch s.SessionID {
			case "sec-1":
				s1 = s
			case "empty-note":
				s2 = s
			}
		}
		if s1.SessionID != "sec-1" {
			t.Fatalf("%s: missing sec-1 session", label)
		}
		if s1.Project != "secret-app" || s1.Agent != "codex" || s1.Model != "gpt-5" ||
			s1.Status != model.StatusWaitingApproval || !s1.Attention || s1.TokensIn != 1000 || s1.TokensOut != 200 {
			t.Fatalf("%s: monitoring fields altered: %+v", label, s1)
		}
		if s1.CWD != "" || s1.WindowHint != "" || s1.FilePath != "" {
			t.Fatalf("%s: expected paths/window hint cleared, got %+v", label, s1)
		}
		if s1.Note != model.LANRedactedNote {
			t.Fatalf("%s: note = %q, want %q", label, s1.Note, model.LANRedactedNote)
		}
		if s2.Project != "demo-proj" {
			t.Fatalf("%s: expected sanitized basename 'demo-proj', got %q", label, s2.Project)
		}
		if s2.Note != "" {
			t.Fatalf("%s: empty note must stay empty, got %q", label, s2.Note)
		}
		if s2.CWD != "" || s2.WindowHint != "" || s2.FilePath != "" {
			t.Fatalf("%s: expected s2 paths cleared, got %+v", label, s2)
		}
	}

	assertFull := func(label string, snap model.Snapshot) {
		t.Helper()
		for _, s := range snap.Sessions {
			if s.SessionID == "sec-1" {
				if s.CWD != `C:\Users\alice\private\secret-app` ||
					s.WindowHint != "Windows Terminal - secret-app" ||
					s.FilePath != `C:\Users\alice\.codex\sessions\rollout-1.jsonl` ||
					s.Note != "Approve deploying API key rotation" {
					t.Fatalf("%s: expected full unredacted fields, got %+v", label, s)
				}
				return
			}
		}
		t.Fatalf("%s: missing sec-1 session", label)
	}

	// Default server: loopback sees full details; LAN sees redacted GET and SSE (initial + live update).
	srv := New(h, nil)

	// Loopback GET
	reqLocal := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	reqLocal.RemoteAddr = "127.0.0.1:40001"
	wLocal := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wLocal, reqLocal)
	if wLocal.Code != http.StatusOK {
		t.Fatalf("loopback GET code = %d, want 200", wLocal.Code)
	}
	var localSnap model.Snapshot
	if err := json.Unmarshal(wLocal.Body.Bytes(), &localSnap); err != nil {
		t.Fatalf("loopback GET decode failed: %v", err)
	}
	assertFull("loopback GET", localSnap)

	// LAN GET
	reqLAN := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	reqLAN.RemoteAddr = "192.168.1.50:40002"
	wLAN := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wLAN, reqLAN)
	if wLAN.Code != http.StatusOK {
		t.Fatalf("LAN GET code = %d, want 200", wLAN.Code)
	}
	var lanSnap model.Snapshot
	if err := json.Unmarshal(wLAN.Body.Bytes(), &lanSnap); err != nil {
		t.Fatalf("LAN GET decode failed: %v", err)
	}
	assertRedacted("LAN GET", lanSnap)

	// LAN SSE (initial frame + incremental live frame)
	sseCtx, cancel := context.WithCancel(context.Background())
	reqSSE := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(sseCtx)
	reqSSE.RemoteAddr = "192.168.1.50:40003"
	recSSE := newSSERecorder()
	doneSSE := make(chan struct{})
	go func() {
		defer close(doneSSE)
		srv.Handler().ServeHTTP(recSSE, reqSSE)
	}()

	// Wait for initial SSE frame.
	select {
	case <-recSSE.notify:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("timed out waiting for initial LAN SSE frame")
	}

	// Trigger an incremental update via hub.
	if _, err := h.ApplyHook(model.HookEvent{
		SessionID:  "sec-1",
		Agent:      "codex",
		Project:    "secret-app",
		CWD:        `C:\Users\alice\private\secret-app`,
		Status:     "running",
		WindowHint: "Windows Terminal - secret-app",
		Note:       "Updated secret note",
		TokensIn:   1500,
		TokensOut:  300,
	}); err != nil {
		cancel()
		t.Fatalf("ApplyHook failed: %v", err)
	}

	// Wait for incremental SSE frame.
	select {
	case <-recSSE.notify:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("timed out waiting for incremental LAN SSE frame")
	}
	cancel()
	<-doneSSE

	frames := parseSSESnapshots(t, recSSE.Body.String())
	if len(frames) < 2 {
		t.Fatalf("expected at least 2 SSE frames (initial + update), got %d", len(frames))
	}
	assertRedacted("LAN SSE initial", frames[0])

	last := frames[len(frames)-1]
	var updated model.Session
	for _, s := range last.Sessions {
		if s.SessionID == "sec-1" {
			updated = s
			break
		}
	}
	if updated.Status != model.StatusRunning || updated.TokensIn != 1500 {
		t.Fatalf("LAN SSE update missing new metrics: %+v", updated)
	}
	if updated.CWD != "" || updated.WindowHint != "" || updated.FilePath != "" || updated.Note != model.LANRedactedNote {
		t.Fatalf("LAN SSE update leaked sensitive fields: %+v", updated)
	}

	// Loopback SSE must still see full unredacted fields.
	localCtx, localCancel := context.WithCancel(context.Background())
	reqLocalSSE := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(localCtx)
	reqLocalSSE.RemoteAddr = "127.0.0.1:40004"
	recLocalSSE := newSSERecorder()
	doneLocalSSE := make(chan struct{})
	go func() {
		defer close(doneLocalSSE)
		srv.Handler().ServeHTTP(recLocalSSE, reqLocalSSE)
	}()
	select {
	case <-recLocalSSE.notify:
	case <-time.After(2 * time.Second):
		localCancel()
		t.Fatal("timed out waiting for loopback SSE frame")
	}
	localCancel()
	<-doneLocalSSE

	localFrames := parseSSESnapshots(t, recLocalSSE.Body.String())
	if len(localFrames) == 0 {
		t.Fatal("expected loopback SSE frame")
	}
	var localUpdated model.Session
	for _, s := range localFrames[0].Sessions {
		if s.SessionID == "sec-1" {
			localUpdated = s
			break
		}
	}
	if localUpdated.CWD != `C:\Users\alice\private\secret-app` ||
		localUpdated.WindowHint != "Windows Terminal - secret-app" ||
		localUpdated.Note != "Updated secret note" {
		t.Fatalf("loopback SSE should see full unredacted fields, got %+v", localUpdated)
	}

	// Server with LANFullDetails: true exposes full details to LAN clients.
	srvFull := NewWithOptions(h, nil, Options{LANFullDetails: true})
	reqLANFull := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
	reqLANFull.RemoteAddr = "192.168.1.50:40005"
	wLANFull := httptest.NewRecorder()
	srvFull.Handler().ServeHTTP(wLANFull, reqLANFull)
	if wLANFull.Code != http.StatusOK {
		t.Fatalf("LAN full GET code = %d, want 200", wLANFull.Code)
	}
	var lanFullSnap model.Snapshot
	if err := json.Unmarshal(wLANFull.Body.Bytes(), &lanFullSnap); err != nil {
		t.Fatalf("LAN full GET decode failed: %v", err)
	}
	var fullSec model.Session
	for _, s := range lanFullSnap.Sessions {
		if s.SessionID == "sec-1" {
			fullSec = s
			break
		}
	}
	if fullSec.CWD != `C:\Users\alice\private\secret-app` ||
		fullSec.WindowHint != "Windows Terminal - secret-app" ||
		fullSec.FilePath != `C:\Users\alice\.codex\sessions\rollout-1.jsonl` ||
		fullSec.Note != "Updated secret note" {
		t.Fatalf("LAN full-details GET should expose full fields, got %+v", fullSec)
	}
}
