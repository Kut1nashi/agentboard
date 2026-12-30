package hub

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Kut1nashi/agentboard/internal/model"
)

// ErrInvalidEvent is returned when a HookEvent fails validation.
var ErrInvalidEvent = errors.New("invalid hook event")

// Config controls Hub behavior.
type Config struct {
	WarnWait    time.Duration
	ReadOnlyLAN bool
	Now         func() time.Time
}

// Hub maintains the merged real-time state of all AI agent sessions and broadcasts snapshots.
type Hub struct {
	mu          sync.RWMutex
	warnWait    time.Duration
	readOnlyLAN bool
	nowFn       func() time.Time
	seq         uint64
	sessions    map[string]model.Session
	subscribers map[chan model.Snapshot]struct{}
}

// New creates a new Hub instance.
func New(cfg Config) *Hub {
	if cfg.WarnWait <= 0 {
		cfg.WarnWait = 60 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Hub{
		warnWait:    cfg.WarnWait,
		readOnlyLAN: cfg.ReadOnlyLAN,
		nowFn:       cfg.Now,
		sessions:    make(map[string]model.Session),
		subscribers: make(map[chan model.Snapshot]struct{}),
	}
}

// Mode returns the human-readable operating mode string.
func (h *Hub) Mode() string {
	if h.readOnlyLAN {
		return "LAN READ-ONLY"
	}
	return "LOCAL ONLY"
}

// ReadOnlyLAN reports whether the server is running in read-only LAN exposure mode.
func (h *Hub) ReadOnlyLAN() bool {
	return h.readOnlyLAN
}

// ApplyHook validates and applies a pushed HookEvent, then notifies subscribers.
func (h *Hub) ApplyHook(ev model.HookEvent) (model.Session, error) {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return model.Session{}, fmt.Errorf("%w: session_id is required", ErrInvalidEvent)
	}
	status, ok := model.NormalizeStatus(ev.Status)
	if !ok {
		return model.Session{}, fmt.Errorf("%w: unsupported status %q", ErrInvalidEvent, ev.Status)
	}
	agent := strings.ToLower(strings.TrimSpace(ev.Agent))
	if agent == "" {
		agent = "custom"
	}

	now := h.nowFn().UTC()

	h.mu.Lock()
	existing, exists := h.sessions[sid]
	if !exists {
		existing = model.Session{
			SessionID: sid,
			Agent:     agent,
		}
	}

	existing.Agent = agent
	if p := strings.TrimSpace(ev.Project); p != "" {
		existing.Project = p
	}
	if cwd := strings.TrimSpace(ev.CWD); cwd != "" {
		existing.CWD = cwd
		if existing.Project == "" {
			existing.Project = model.DeriveProjectName(cwd)
		}
	}
	if m := strings.TrimSpace(ev.Model); m != "" {
		existing.Model = m
	}
	if wh := strings.TrimSpace(ev.WindowHint); wh != "" {
		existing.WindowHint = wh
	}
	if note := strings.TrimSpace(ev.Note); note != "" {
		existing.Note = note
	}
	if ev.HasContext || ev.ContextPct > 0 {
		pct := ev.ContextPct
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		existing.ContextPct = pct
		existing.ContextEstimated = false
	}
	if ev.TokensIn > 0 {
		existing.TokensIn = ev.TokensIn
	}
	if ev.TokensCached > 0 {
		existing.TokensCached = ev.TokensCached
	}
	if ev.TokensOut > 0 {
		existing.TokensOut = ev.TokensOut
	}

	// Track waiting_approval start time accurately across repeated updates.
	if status == model.StatusWaitingApproval {
		if existing.Status != model.StatusWaitingApproval || existing.WaitingSince.IsZero() {
			existing.WaitingSince = now
		}
	} else {
		existing.WaitingSince = time.Time{}
		existing.Attention = false
		existing.WaitSeconds = 0
	}

	existing.Status = status
	existing.Source = "hook"
	existing.UpdatedAt = now
	h.sessions[sid] = existing

	h.seq++
	snap := h.buildSnapshotLocked(now)
	out := findSession(snap.Sessions, sid)
	h.broadcastLocked(snap)
	h.mu.Unlock()

	return out, nil
}

// MergeScanned merges sessions discovered from read-only local log parsers.
// Hook-sourced sessions take precedence when they are fresher than the log entry.
func (h *Hub) MergeScanned(scanned []model.Session) {
	if len(scanned) == 0 {
		return
	}
	now := h.nowFn().UTC()
	changed := false

	h.mu.Lock()
	for _, s := range scanned {
		if s.SessionID == "" {
			continue
		}
		existing, exists := h.sessions[s.SessionID]
		if !exists {
			if s.Status == model.StatusWaitingApproval && s.WaitingSince.IsZero() {
				s.WaitingSince = s.UpdatedAt
				if s.WaitingSince.IsZero() {
					s.WaitingSince = now
				}
			}
			h.sessions[s.SessionID] = s
			changed = true
			continue
		}

		// Preserve fresher hook-pushed state while filling in missing token/model/cwd info.
		if existing.Source == "hook" && !s.UpdatedAt.After(existing.UpdatedAt) {
			if existing.TokensIn == 0 && s.TokensIn > 0 {
				existing.TokensIn = s.TokensIn
				changed = true
			}
			if existing.TokensCached == 0 && s.TokensCached > 0 {
				existing.TokensCached = s.TokensCached
				changed = true
			}
			if existing.TokensOut == 0 && s.TokensOut > 0 {
				existing.TokensOut = s.TokensOut
				changed = true
			}
			if existing.Model == "" && s.Model != "" {
				existing.Model = s.Model
				changed = true
			}
			if existing.CWD == "" && s.CWD != "" {
				existing.CWD = s.CWD
				if existing.Project == "" {
					existing.Project = s.Project
				}
				changed = true
			}
			if existing.FilePath == "" && s.FilePath != "" {
				existing.FilePath = s.FilePath
			}
			h.sessions[s.SessionID] = existing
			continue
		}

		// Log entry is newer or previous entry was also log-sourced.
		if s.Status == model.StatusWaitingApproval {
			if existing.Status == model.StatusWaitingApproval && !existing.WaitingSince.IsZero() {
				s.WaitingSince = existing.WaitingSince
			} else if s.WaitingSince.IsZero() {
				s.WaitingSince = now
			}
		} else {
			s.WaitingSince = time.Time{}
		}
		if s.WindowHint == "" {
			s.WindowHint = existing.WindowHint
		}
		if s.Note == "" {
			s.Note = existing.Note
		}
		if existing.UpdatedAt != s.UpdatedAt || existing.Status != s.Status || existing.TokensIn != s.TokensIn || existing.TokensOut != s.TokensOut || existing.Note != s.Note {
			changed = true
		}
		h.sessions[s.SessionID] = s
	}

	if !changed {
		h.mu.Unlock()
		return
	}
	h.seq++
	snap := h.buildSnapshotLocked(now)
	h.broadcastLocked(snap)
	h.mu.Unlock()
}

// RefreshTimers recalculates waiting_approval durations and broadcasts if any attention state changed.
func (h *Hub) RefreshTimers() bool {
	now := h.nowFn().UTC()
	h.mu.Lock()
	changed := false
	for id, s := range h.sessions {
		if s.Status != model.StatusWaitingApproval {
			continue
		}
		if s.WaitingSince.IsZero() {
			s.WaitingSince = now
			h.sessions[id] = s
			changed = true
			continue
		}
		waitSec := int64(now.Sub(s.WaitingSince).Seconds())
		if waitSec < 0 {
			waitSec = 0
		}
		attn := now.Sub(s.WaitingSince) >= h.warnWait
		if waitSec != s.WaitSeconds || attn != s.Attention {
			s.WaitSeconds = waitSec
			s.Attention = attn
			h.sessions[id] = s
			changed = true
		}
	}
	if !changed {
		h.mu.Unlock()
		return false
	}
	h.seq++
	snap := h.buildSnapshotLocked(now)
	h.broadcastLocked(snap)
	h.mu.Unlock()

	return true
}

// Snapshot returns a consistent, urgency-sorted snapshot of all sessions.
func (h *Hub) Snapshot() model.Snapshot {
	now := h.nowFn().UTC()
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.buildSnapshotLocked(now)
}

// Subscribe registers a listener channel for real-time snapshot updates.
func (h *Hub) Subscribe() (<-chan model.Snapshot, func()) {
	ch := make(chan model.Snapshot, 8)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	h.mu.Unlock()

	unsubscribe := func() {
		h.mu.Lock()
		if _, ok := h.subscribers[ch]; ok {
			delete(h.subscribers, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
	return ch, unsubscribe
}

// broadcastLocked delivers snap to all currently registered subscribers without
// blocking. Must be called with h.mu held for writing so it is serialized with
// Unsubscribe closing channels (prevents send-on-closed-channel panics).
// When a subscriber's buffer is full, one stale snapshot is dropped so the
// latest snapshot is preserved.
func (h *Hub) broadcastLocked(snap model.Snapshot) {
	for ch := range h.subscribers {
		select {
		case ch <- snap:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
}

func (h *Hub) buildSnapshotLocked(now time.Time) model.Snapshot {
	sessions := make([]model.Session, 0, len(h.sessions))
	var summary model.Summary

	for _, s := range h.sessions {
		if s.Status == model.StatusWaitingApproval {
			if s.WaitingSince.IsZero() {
				s.WaitingSince = now
			}
			wait := now.Sub(s.WaitingSince)
			if wait < 0 {
				wait = 0
			}
			s.WaitSeconds = int64(wait.Seconds())
			s.Attention = wait >= h.warnWait
		} else {
			s.WaitSeconds = 0
			s.Attention = false
		}

		summary.Total++
		summary.TotalTokens += s.TokensIn + s.TokensOut
		switch s.Status {
		case model.StatusRunning:
			summary.Running++
		case model.StatusWaitingApproval:
			summary.Waiting++
			if s.Attention {
				summary.Attention++
			}
		case model.StatusError:
			summary.Errors++
		case model.StatusIdle:
			summary.Idle++
		case model.StatusDone:
			summary.Done++
		}
		sessions = append(sessions, s)
	}

	sort.Slice(sessions, func(i, j int) bool {
		a, b := sessions[i], sessions[j]
		if a.Attention != b.Attention {
			return a.Attention
		}
		ra, rb := a.Status.UrgencyRank(), b.Status.UrgencyRank()
		if ra != rb {
			return ra < rb
		}
		if a.Status == model.StatusWaitingApproval && a.WaitSeconds != b.WaitSeconds {
			return a.WaitSeconds > b.WaitSeconds
		}
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.SessionID < b.SessionID
	})

	return model.Snapshot{
		Seq:             h.seq,
		Mode:            h.Mode(),
		ReadOnlyLAN:     h.readOnlyLAN,
		WarnWaitSeconds: int64(h.warnWait.Seconds()),
		ServerTime:      now,
		Summary:         summary,
		Sessions:        sessions,
	}
}

func findSession(list []model.Session, id string) model.Session {
	for _, s := range list {
		if s.SessionID == id {
			return s
		}
	}
	return model.Session{}
}
