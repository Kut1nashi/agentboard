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
