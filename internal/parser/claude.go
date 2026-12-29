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

// ScanClaudeDir recursively scans dir for *.jsonl session logs and parses their tails.
func ScanClaudeDir(dir string, opts Options) ([]model.Session, error) {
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
		if !strings.HasSuffix(name, ".jsonl") {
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

	if len(candidates) > opts.MaxFiles {
		sortCandidatesDesc(candidates)
		candidates = candidates[:opts.MaxFiles]
	}

	sessions := make([]model.Session, 0, len(candidates))
	for _, c := range candidates {
		sess, ok, err := ParseClaudeFile(c.path, opts)
		if err != nil || !ok {
			continue
		}
		sessions = append(sessions, sess)
	}
	return sessions, nil
}

// ParseClaudeFile parses a single Claude Code *.jsonl log using head+tail reading.
func ParseClaudeFile(path string, opts Options) (model.Session, bool, error) {
	opts = opts.normalized()
	tailLines, info, truncated, err := readTailLines(path, opts.TailBytes)
	if err != nil {
		return model.Session{}, false, err
	}

	sess := model.Session{
		Agent:            "claude",
		Source:           "claude-log",
		FilePath:         path,
		WindowHint:       "Claude Code",
		ContextEstimated: true,
		Status:           model.StatusIdle,
		UpdatedAt:        info.ModTime().UTC(),
	}

	if truncated {
		if headLines, herr := readHeadLines(path, DefaultHeadBytes, 8); herr == nil {
			for _, line := range headLines {
				applyClaudeLine(&sess, line)
			}
		}
	}

	var parsedAny bool
	var lastRole string
	var lastType string
	var lastTime time.Time

	for _, line := range tailLines {
		typ, role, ts, ok := applyClaudeLine(&sess, line)
		if ok {
			parsedAny = true
			if typ != "" {
				lastType = typ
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
		sess.SessionID = strings.TrimSuffix(base, filepath.Ext(base))
	}
	if sess.Project == "" {
		sess.Project = model.DeriveProjectName(sess.CWD)
	}
	if !lastTime.IsZero() {
		sess.UpdatedAt = lastTime.UTC()
	}

	sess.ContextPct = estimateContextPct(sess.TokensIn+sess.TokensCached, sess.TokensCached, opts.ContextWindow)

	age := opts.Now.Sub(sess.UpdatedAt)
	if age < 0 {
		age = 0
	}
	switch strings.ToLower(lastType) {
	case "error":
		sess.Status = model.StatusError
	case "summary", "result":
		sess.Status = model.StatusDone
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

func applyClaudeLine(sess *model.Session, line string) (typ string, role string, ts time.Time, ok bool) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return "", "", time.Time{}, false
	}

	if t, found := stringField(raw, "timestamp"); found {
		if parsed, err := time.Parse(time.RFC3339Nano, t); err == nil {
			ts = parsed
		}
	}

	if sid, found := stringField(raw, "sessionId", "session_id"); found && sid != "" {
		sess.SessionID = sid
	}
	if cwd, found := stringField(raw, "cwd"); found && cwd != "" {
		sess.CWD = cwd
	}
	if t, found := stringField(raw, "type"); found {
		typ = t
	}
	if m, found := stringField(raw, "model"); found && m != "" {
		sess.Model = m
	}

	if msg, ok := raw["message"].(map[string]any); ok {
		if r, found := stringField(msg, "role"); found && r != "" {
			role = r
		}
		if m, found := stringField(msg, "model"); found && m != "" {
			sess.Model = m
		}
		if usage, ok := msg["usage"].(map[string]any); ok {
			if v, ok := int64Field(usage, "input_tokens"); ok {
				sess.TokensIn = v
			}
			var cached int64
			if v, ok := int64Field(usage, "cache_read_input_tokens"); ok {
				cached += v
			}
			if v, ok := int64Field(usage, "cache_creation_input_tokens"); ok {
				cached += v
			}
			if cached > 0 {
				sess.TokensCached = cached
			}
			if v, ok := int64Field(usage, "output_tokens"); ok {
				sess.TokensOut = v
			}
		}
		if content, ok := msg["content"].([]any); ok {
			for _, item := range content {
				if obj, ok := item.(map[string]any); ok {
					itemType, _ := stringField(obj, "type")
					if itemType == "text" {
						if txt, ok := stringField(obj, "text"); ok && txt != "" {
							sess.Note = truncateNote(txt, 120)
						}
					} else if itemType == "tool_use" {
						if name, ok := stringField(obj, "name"); ok && name != "" {
							sess.Note = truncateNote("tool: "+name, 120)
						}
					}
				}
			}
		} else if txt, found := stringField(msg, "content"); found && txt != "" {
			sess.Note = truncateNote(txt, 120)
		}
	}

	if summary, found := stringField(raw, "summary"); found && summary != "" {
		sess.Note = truncateNote(summary, 120)
	}

	return typ, role, ts, true
}
