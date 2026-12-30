package model

import (
	"path/filepath"
	"strings"
	"time"
)

// Version is the semantic version of agentboard. Can be overridden with -ldflags.
var Version = "0.1.3"

// LANRedactedNote replaces non-empty session notes for non-loopback LAN viewers.
const LANRedactedNote = "[redacted on LAN]"

// Status represents the lifecycle state of an AI coding agent session.
type Status string

const (
	StatusRunning         Status = "running"
	StatusWaitingApproval Status = "waiting_approval"
	StatusIdle            Status = "idle"
	StatusDone            Status = "done"
	StatusError           Status = "error"
)

// NormalizeStatus validates and normalizes a status string.
func NormalizeStatus(s string) (Status, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "running", "active", "working", "in_progress":
		return StatusRunning, true
	case "waiting_approval", "waiting", "approval", "blocked", "needs_input":
		return StatusWaitingApproval, true
	case "idle", "paused", "ready":
		return StatusIdle, true
	case "done", "completed", "finished", "complete":
		return StatusDone, true
	case "error", "failed", "failure":
		return StatusError, true
	default:
		return "", false
	}
}

// UrgencyRank returns a lower number for higher-urgency states.
func (s Status) UrgencyRank() int {
	switch s {
	case StatusWaitingApproval:
		return 0
	case StatusError:
		return 1
	case StatusRunning:
		return 2
	case StatusIdle:
		return 3
	case StatusDone:
		return 4
	default:
		return 5
	}
}

// Session is the unified read model presented by the API, CLI, and Web UI.
type Session struct {
	SessionID        string    `json:"session_id"`
	Agent            string    `json:"agent"`
	Project          string    `json:"project,omitempty"`
	CWD              string    `json:"cwd,omitempty"`
	Model            string    `json:"model,omitempty"`
	Status           Status    `json:"status"`
	Attention        bool      `json:"attention"`
	WaitSeconds      int64     `json:"wait_seconds"`
	WindowHint       string    `json:"window_hint,omitempty"`
	Note             string    `json:"note,omitempty"`
	ContextPct       float64   `json:"context_pct"`
	ContextEstimated bool      `json:"context_estimated,omitempty"`
	TokensIn         int64     `json:"tokens_in"`
	TokensCached     int64     `json:"tokens_cached,omitempty"`
	TokensOut        int64     `json:"tokens_out"`
	Source           string    `json:"source"`
	FilePath         string    `json:"file_path,omitempty"`
	WaitingSince     time.Time `json:"waiting_since,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// HookEvent is the payload accepted by POST /api/hook.
type HookEvent struct {
	SessionID    string  `json:"session_id"`
	Agent        string  `json:"agent"`
	Project      string  `json:"project,omitempty"`
	CWD          string  `json:"cwd,omitempty"`
	Model        string  `json:"model,omitempty"`
	Status       string  `json:"status"`
	WindowHint   string  `json:"window_hint,omitempty"`
	Note         string  `json:"note,omitempty"`
	ContextPct   float64 `json:"context_pct,omitempty"`
	TokensIn     int64   `json:"tokens_in,omitempty"`
	TokensCached int64   `json:"tokens_cached,omitempty"`
	TokensOut    int64   `json:"tokens_out,omitempty"`
	HasContext   bool    `json:"-"`
}

// Summary contains aggregate KPIs for a Snapshot.
type Summary struct {
	Total       int   `json:"total"`
	Running     int   `json:"running"`
	Waiting     int   `json:"waiting"`
	Attention   int   `json:"attention"`
	Errors      int   `json:"errors"`
	Idle        int   `json:"idle"`
	Done        int   `json:"done"`
	TotalTokens int64 `json:"total_tokens"`
}

// Snapshot is returned by GET /api/sessions and pushed over SSE.
type Snapshot struct {
	Seq             uint64    `json:"seq"`
	Mode            string    `json:"mode"`
	ReadOnlyLAN     bool      `json:"read_only_lan"`
	WarnWaitSeconds int64     `json:"warn_wait_seconds"`
	ServerTime      time.Time `json:"server_time"`
	Summary         Summary   `json:"summary"`
	Sessions        []Session `json:"sessions"`
}

// DeriveProjectName extracts a concise folder name from a working directory path.
func DeriveProjectName(cwd string) string {
	cleaned := strings.TrimSpace(cwd)
	if cleaned == "" {
		return ""
	}
	cleaned = strings.TrimRight(cleaned, `/\`)
	if cleaned == "" {
		return ""
	}
	// Handle both Windows and POSIX separators regardless of host OS.
	norm := strings.ReplaceAll(cleaned, `\`, `/`)
	base := filepath.Base(filepath.FromSlash(norm))
	if base == "." || base == "/" || base == "" {
		return ""
	}
	return base
}

// RedactSnapshotForLAN returns a deep-copied snapshot sanitized for non-loopback
// read-only LAN viewers. High-level monitoring fields and summary KPIs are
// preserved, while local filesystem paths, window hints, and free-text notes
// are cleared or redacted.
func RedactSnapshotForLAN(snap Snapshot) Snapshot {
	out := snap
	if snap.Sessions != nil {
		out.Sessions = make([]Session, len(snap.Sessions))
		for i, s := range snap.Sessions {
			r := s
			if r.Project != "" {
				r.Project = DeriveProjectName(r.Project)
			}
			r.CWD = ""
			r.WindowHint = ""
			r.FilePath = ""
			if r.Note != "" {
				r.Note = LANRedactedNote
			}
			out.Sessions[i] = r
		}
	}
	return out
}
