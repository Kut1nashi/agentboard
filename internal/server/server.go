package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Kut1nashi/agentboard/internal/focus"
	"github.com/Kut1nashi/agentboard/internal/hub"
	"github.com/Kut1nashi/agentboard/internal/model"
	"github.com/Kut1nashi/agentboard/internal/web"
)

// FocusFunc abstracts window focusing for testability.
type FocusFunc func(query string) (focus.Result, error)

// Options configures optional Server behavior.
type Options struct {
	// LANFullDetails exposes full local session fields (CWD, file paths, window hints, notes)
	// to non-loopback LAN viewers. Defaults to false (redacted projection).
	LANFullDetails bool
}

// Server serves the embedded Web UI, REST API, and SSE stream.
type Server struct {
	hub            *hub.Hub
	focusFn        FocusFunc
	lanFullDetails bool
	startedAt      time.Time
	mux            *http.ServeMux
	staticFS       http.Handler
}

// New constructs a Server bound to the provided Hub with privacy-safe defaults.
func New(h *hub.Hub, focusFn FocusFunc) *Server {
	return NewWithOptions(h, focusFn, Options{})
}

// NewWithOptions constructs a Server bound to the provided Hub with explicit options.
func NewWithOptions(h *hub.Hub, focusFn FocusFunc, opts Options) *Server {
	if focusFn == nil {
		focusFn = focus.FocusWindow
	}
	sub, err := fs.Sub(web.StaticFiles, "static")
	if err != nil {
		panic(fmt.Sprintf("embedded static files missing: %v", err))
	}
	s := &Server{
		hub:            h,
		focusFn:        focusFn,
		lanFullDetails: opts.LANFullDetails,
		startedAt:      time.Now().UTC(),
		mux:            http.NewServeMux(),
		staticFS:       http.FileServer(http.FS(sub)),
	}
	s.routes()
	return s
}

func (s *Server) projectSnapshot(snap model.Snapshot, isLoopback bool) model.Snapshot {
	if isLoopback || s.lanFullDetails {
		return snap
	}
	return model.RedactSnapshotForLAN(snap)
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/sessions", s.handleSessions)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("POST /api/hook", s.handleHook)
	s.mux.HandleFunc("POST /api/focus", s.handleFocus)
	s.mux.HandleFunc("GET /", s.handleStatic)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		s.staticFS.ServeHTTP(w, r)
		return
	}
	data, err := web.StaticFiles.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "dashboard asset missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	snap := s.hub.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        model.Version,
		"mode":           snap.Mode,
		"read_only_lan":  snap.ReadOnlyLAN,
		"sessions":       snap.Summary.Total,
		"uptime_seconds": int64(time.Since(s.startedAt).Seconds()),
	})
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.projectSnapshot(s.hub.Snapshot(), isLoopbackRequest(r)))
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	loopback := isLoopbackRequest(r)

	ch, unsub := s.hub.Subscribe()
	defer unsub()

	sendSnapshot := func(snap model.Snapshot) bool {
		payload, err := json.Marshal(s.projectSnapshot(snap, loopback))
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !sendSnapshot(s.hub.Snapshot()) {
		return
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case snap, open := <-ch:
			if !open {
				return
			}
			if !sendSnapshot(snap) {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleHook(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "hook ingestion is restricted to loopback (127.0.0.1 / ::1) clients",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	defer r.Body.Close()

	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}

	// Re-decode cleanly into HookEvent while detecting explicit context_pct.
	buf, _ := json.Marshal(raw)
	var ev model.HookEvent
	if err := json.Unmarshal(buf, &ev); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid hook fields"})
		return
	}
	if _, has := raw["context_pct"]; has {
		ev.HasContext = true
	}

	sess, err := s.hub.ApplyHook(ev)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleFocus(w http.ResponseWriter, r *http.Request) {
	if s.hub.ReadOnlyLAN() && !isLoopbackRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "window focus is disabled for non-loopback clients in LAN READ-ONLY mode",
		})
		return
	}
	if !isLoopbackRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "window focus is restricted to loopback clients",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()

	var req struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	q := strings.TrimSpace(req.Query)
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query is required"})
		return
	}
	res, err := s.focusFn(q)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func isLoopbackRequest(r *http.Request) bool {
	// Never trust forwarded headers for authorization; check the direct peer address.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
