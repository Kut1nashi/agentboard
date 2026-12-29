package parser

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kut1nashi/agentboard/internal/model"
)

// Options controls read-only JSONL scanning behavior.
type Options struct {
	TailBytes       int64
	ContextWindow   int64
	ActiveThreshold time.Duration
	MaxFiles        int
	Now             time.Time
}

func (o Options) normalized() Options {
	if o.TailBytes <= 0 {
		o.TailBytes = DefaultTailBytes
	}
	if o.ContextWindow <= 0 {
		o.ContextWindow = 200000
	}
	if o.ActiveThreshold <= 0 {
		o.ActiveThreshold = 2 * time.Minute
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = 40
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// ScanCodexDir recursively scans dir for rollout-*.jsonl files and parses their tails.
func ScanCodexDir(dir string, opts Options) ([]model.Session, error) {
	opts = opts.normalized()
	if strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	type candidate struct {
		path    string
		modTime time.Time
	}
	var candidates []candidate

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		name := strings.ToLower(d.Name())
		if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		candidates = append(candidates, candidate{path: path, modTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Keep the most recently modified files up to MaxFiles.
	if len(candidates) > opts.MaxFiles {
		sortCandidatesDesc(candidates)
		candidates = candidates[:opts.MaxFiles]
	}

	sessions := make([]model.Session, 0, len(candidates))
	for _, c := range candidates {
		sess, ok, err := ParseCodexFile(c.path, opts)
		if err != nil || !ok {
			continue
		}
		sessions = append(sessions, sess)
	}
	return sessions, nil
}

// ParseCodexFile parses a single Codex rollout-*.jsonl file using head+tail reading.
func ParseCodexFile(path string, opts Options) (model.Session, bool, error) {
	opts = opts.normalized()
	tailLines, info, truncated, err := readTailLines(path, opts.TailBytes)
	if err != nil {
		return model.Session{}, false, err
	}

	sess := model.Session{
		Agent:            "codex",
		Source:           "codex-log",
		FilePath:         path,
		WindowHint:       "Codex",
		ContextEstimated: true,
		Status:           model.StatusIdle,
		UpdatedAt:        info.ModTime().UTC(),
	}

	// If the file was truncated, inspect head lines first for session_meta.
	if truncated {
		if headLines, herr := readHeadLines(path, DefaultHeadBytes, 8); herr == nil {
			for _, line := range headLines {
				applyCodexLine(&sess, line)
			}
		}
	}

	var parsedAny bool
	var lastEventType string
	var lastRole string
	var lastTime time.Time

	for _, line := range tailLines {
		evType, role, ts, ok := applyCodexLine(&sess, line)
		if ok {
			parsedAny = true
			if evType != "" {
				lastEventType = evType
			}
			if role != "" {
				lastRole = role
			}
			if !ts.IsZero() && ts.After(lastTime) {
				lastTime = ts
			}
		}
	}

	if !parsedAny && sess.SessionID == "" {
		return model.Session{}, false, nil
	}

	if sess.SessionID == "" {
		base := filepath.Base(path)
		base = strings.TrimSuffix(base, filepath.Ext(base))
		sess.SessionID = base
	}
	if sess.Project == "" {
		sess.Project = model.DeriveProjectName(sess.CWD)
	}
	if !lastTime.IsZero() {
		sess.UpdatedAt = lastTime.UTC()
	}

	// Compute context percentage estimate using the latest token usage.
	sess.ContextPct = estimateContextPct(sess.TokensIn, sess.TokensCached, opts.ContextWindow)

	// Infer status from latest event and file freshness.
	age := opts.Now.Sub(sess.UpdatedAt)
	if age < 0 {
		age = 0
	}
	switch strings.ToLower(lastEventType) {
	case "task_complete", "turn_complete", "session_end", "completed":
		sess.Status = model.StatusDone
	case "error", "turn_failed", "task_failed":
		sess.Status = model.StatusError
	case "waiting_approval", "approval_required", "exec_approval_request":
		sess.Status = model.StatusWaitingApproval
	default:
		if age <= opts.ActiveThreshold {
			sess.Status = model.StatusRunning
		} else if lastRole == "assistant" {
			sess.Status = model.StatusIdle
		} else {
			sess.Status = model.StatusIdle
		}
	}

	return sess, true, nil
}

func applyCodexLine(sess *model.Session, line string) (eventType string, role string, ts time.Time, ok bool) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return "", "", time.Time{}, false
	}

	if t, found := stringField(raw, "timestamp"); found {
		if parsed, err := time.Parse(time.RFC3339Nano, t); err == nil {
			ts = parsed
		}
	}

	if tid, found := stringField(raw, "thread_id", "session_id", "sessionId"); found && tid != "" {
		sess.SessionID = tid
	}
	if cwd, found := stringField(raw, "cwd"); found && cwd != "" {
		sess.CWD = cwd
	}
	if m, found := stringField(raw, "model"); found && m != "" {
		sess.Model = m
	}

	typ, _ := stringField(raw, "type")
	payload, _ := raw["payload"].(map[string]any)

	// Codex rollout format often wraps details inside payload.
	if payload != nil {
		if id, found := stringField(payload, "thread_id", "session_id", "id"); found && id != "" && (typ == "session_meta" || sess.SessionID == "") {
			sess.SessionID = id
		}
		if cwd, found := stringField(payload, "cwd"); found && cwd != "" {
			sess.CWD = cwd
		}
		if m, found := stringField(payload, "model"); found && m != "" {
			sess.Model = m
		}
		if pType, found := stringField(payload, "type"); found && pType != "" {
			eventType = pType
		}
		if r, found := stringField(payload, "role"); found && r != "" {
			role = r
		}
		if st, found := stringField(payload, "status"); found && st != "" && eventType == "" {
			eventType = st
		}

		// Token usage inside payload.info.last_token_usage or payload.info.total_token_usage or payload.usage
		if info, ok := payload["info"].(map[string]any); ok {
			if usage, ok := info["last_token_usage"].(map[string]any); ok {
				applyCodexTokens(sess, usage)
			} else if usage, ok := info["total_token_usage"].(map[string]any); ok {
				applyCodexTokens(sess, usage)
			}
			if cw, ok := int64Field(info, "model_context_window"); ok && cw > 0 && sess.TokensIn > 0 {
				sess.ContextPct = estimateContextPct(sess.TokensIn, sess.TokensCached, cw)
			}
		}
		if usage, ok := payload["usage"].(map[string]any); ok {
			applyCodexTokens(sess, usage)
		}
		if msg, found := extractMessagePreview(payload); found {
			sess.Note = truncateNote(msg, 120)
		}
	}

	// Flat format fallback (direct token_count or usage object).
	if eventType == "" {
		eventType = typ
	}
	if typ == "token_count" {
		applyCodexTokens(sess, raw)
	}
	if usage, ok := raw["usage"].(map[string]any); ok {
		applyCodexTokens(sess, usage)
	}
	if msg, found := stringField(raw, "note", "summary", "message"); found && msg != "" {
		sess.Note = truncateNote(msg, 120)
	}

	return eventType, role, ts, true
}

func applyCodexTokens(sess *model.Session, m map[string]any) {
	if v, ok := int64Field(m, "input_tokens", "prompt_tokens"); ok {
		sess.TokensIn = v
	}
	if v, ok := int64Field(m, "cached_input_tokens", "cache_read_input_tokens"); ok {
		sess.TokensCached = v
	}
	if v, ok := int64Field(m, "output_tokens", "completion_tokens"); ok {
		sess.TokensOut = v
	}
}

func extractMessagePreview(m map[string]any) (string, bool) {
	if msg, ok := stringField(m, "message", "summary", "last_agent_message", "text"); ok && msg != "" {
		return msg, true
	}
	if content, ok := m["content"].([]any); ok {
		for _, item := range content {
			if obj, ok := item.(map[string]any); ok {
				if txt, ok := stringField(obj, "text"); ok && txt != "" {
					return txt, true
				}
			}
		}
	}
	return "", false
}

func stringField(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					return s, true
				}
			}
		}
	}
	return "", false
}

func int64Field(m map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch n := v.(type) {
			case float64:
				return int64(n), true
			case int64:
				return n, true
			case int:
				return int64(n), true
			case json.Number:
				if i, err := n.Int64(); err == nil {
					return i, true
				}
			}
		}
	}
	return 0, false
}

func sortCandidatesDesc[T interface{ ~struct {
	path    string
	modTime time.Time
} }](items []T) {
	// Simple insertion sort; candidate list is typically small.
	for i := 1; i < len(items); i++ {
		j := i
		for j > 0 {
			a := struct {
				path    string
				modTime time.Time
			}(items[j-1])
			b := struct {
				path    string
				modTime time.Time
			}(items[j])
			if b.modTime.After(a.modTime) {
				items[j-1], items[j] = items[j], items[j-1]
				j--
			} else {
				break
			}
		}
	}
}
