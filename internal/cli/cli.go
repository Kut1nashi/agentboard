package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Kut1nashi/agentboard/internal/focus"
	"github.com/Kut1nashi/agentboard/internal/hub"
	"github.com/Kut1nashi/agentboard/internal/model"
	"github.com/Kut1nashi/agentboard/internal/parser"
	"github.com/Kut1nashi/agentboard/internal/server"
)

const defaultServerURL = "http://127.0.0.1:7788"

// Run executes the agentboard CLI with the given arguments.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stdout)
		return 0
	}

	switch args[0] {
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "notify":
		return runNotify(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "focus":
		return runFocus(args[1:], stdout, stderr)
	case "hooks":
		return runHooks(args[1:], stdout, stderr)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "agentboard %s\n", model.Version)
		return 0
	case "help", "-h", "--help":
		printHelp(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command: %q\n\n", args[0])
		printHelp(stderr)
		return 2
	}
}

func printHelp(w io.Writer) {
	fmt.Fprintln(w, `agentboard - Local multi-AI coding agent session control plane

Usage:
  agentboard <command> [flags]

Commands:
  serve     Start the local web dashboard, SSE stream, and loopback Hook API
  notify    Push a Hook event to a running agentboard server
  status    Show active sessions from a running agentboard server
  focus     Bring a Windows terminal or IDE window to the foreground
  hooks     Print ready-to-use Hook integration snippets
  version   Show version information
  help      Show this help message`)
}

func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	addr := fs.String("addr", "127.0.0.1:7788", "HTTP listen address")
	lan := fs.Bool("lan", false, "Bind 0.0.0.0 for read-only LAN viewing (remote focus & hooks stay blocked)")
	lanFullDetails := fs.Bool("lan-full-details", false, "Expose full local paths, window hints, and notes to non-loopback LAN viewers")
	codexDir := fs.String("codex-dir", "", "Directory containing Codex rollout-*.jsonl files")
	claudeDir := fs.String("claude-dir", "", "Directory containing Claude Code *.jsonl files")
	scanInterval := fs.Duration("scan-interval", 3*time.Second, "Interval for local JSONL log tail scans")
	warnWait := fs.Duration("warn-wait", 60*time.Second, "Threshold before waiting_approval triggers attention alert")
	contextWindow := fs.Int64("context-window", 200000, "Estimated context window limit in tokens")
	noAutoDiscover := fs.Bool("no-auto-discover", false, "Disable automatic discovery of ~/.codex and ~/.claude")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	listenAddr := *addr
	if *lan {
		_, port, err := net.SplitHostPort(listenAddr)
		if err != nil {
			port = "7788"
		}
		listenAddr = net.JoinHostPort("0.0.0.0", port)
	}

	var codexDirs, claudeDirs []string
	if strings.TrimSpace(*codexDir) != "" {
		codexDirs = append(codexDirs, *codexDir)
	} else if !*noAutoDiscover {
		codexDirs = autoDiscoverCodexDirs()
	}

	if strings.TrimSpace(*claudeDir) != "" {
		claudeDirs = append(claudeDirs, *claudeDir)
	} else if !*noAutoDiscover {
		claudeDirs = autoDiscoverClaudeDirs()
	}

	h := hub.New(hub.Config{
		WarnWait:    *warnWait,
		ReadOnlyLAN: *lan,
	})
	srv := server.NewWithOptions(h, focus.FocusWindow, server.Options{
		LANFullDetails: *lanFullDetails,
	})
	httpSrv := &http.Server{
		Addr:    listenAddr,
		Handler: srv.Handler(),
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(stderr, "failed to listen on %s: %v\n", listenAddr, err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	scanOnce := func() {
		opts := parser.Options{
			ContextWindow: *contextWindow,
		}
		for _, dir := range codexDirs {
			if sessions, err := parser.ScanCodexDir(dir, opts); err == nil {
				h.MergeScanned(sessions)
			}
		}
		for _, dir := range claudeDirs {
			if sessions, err := parser.ScanClaudeDir(dir, opts); err == nil {
				h.MergeScanned(sessions)
			}
		}
	}

	// Initial scan before serving traffic.
	if len(codexDirs) > 0 || len(claudeDirs) > 0 {
		scanOnce()
	}

	go func() {
		scanTicker := time.NewTicker(*scanInterval)
		timerTicker := time.NewTicker(1 * time.Second)
		defer scanTicker.Stop()
		defer timerTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-scanTicker.C:
				if len(codexDirs) > 0 || len(claudeDirs) > 0 {
					scanOnce()
				}
			case <-timerTicker.C:
				h.RefreshTimers()
			}
		}
	}()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	fmt.Fprintf(stdout, "agentboard %s listening on http://%s [%s]\n", model.Version, ln.Addr().String(), h.Mode())
	fmt.Fprintf(stdout, "  warn-wait: %s | scan-interval: %s | auto-discover: %v | lan-full-details: %v\n", *warnWait, *scanInterval, !*noAutoDiscover, *lanFullDetails)
	if len(codexDirs) > 0 {
		fmt.Fprintf(stdout, "  codex-dirs: %s\n", strings.Join(codexDirs, ", "))
	}
	if len(claudeDirs) > 0 {
		fmt.Fprintf(stdout, "  claude-dirs: %s\n", strings.Join(claudeDirs, ", "))
	}

	if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(stderr, "server error: %v\n", err)
		return 1
	}
	return 0
}

func runNotify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("notify", flag.ContinueOnError)
	fs.SetOutput(stderr)

	sessionID := fs.String("session", "", "Session identifier (required)")
	agent := fs.String("agent", "custom", "Agent name (codex, claude, antigravity, etc.)")
	status := fs.String("status", "", "Status: running|waiting_approval|idle|done|error (required)")
	project := fs.String("project", "", "Project or repository name")
	cwd := fs.String("cwd", "", "Working directory")
	modelName := fs.String("model", "", "Model name")
	note := fs.String("note", "", "Short status note")
	window := fs.String("window", "", "Window title substring or PID hint for focus jump")
	contextPct := fs.Float64("context-pct", -1, "Explicit context usage percentage (0-100)")
	tokensIn := fs.Int64("tokens-in", 0, "Input tokens")
	tokensOut := fs.Int64("tokens-out", 0, "Output tokens")
	serverURL := fs.String("server", defaultServerURL, "agentboard server URL")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*sessionID) == "" || strings.TrimSpace(*status) == "" {
		fmt.Fprintln(stderr, "notify requires --session and --status")
		return 2
	}

	payload := map[string]any{
		"session_id":  *sessionID,
		"agent":       *agent,
		"status":      *status,
		"project":     *project,
		"cwd":         *cwd,
		"model":       *modelName,
		"note":        *note,
		"window_hint": *window,
		"tokens_in":   *tokensIn,
		"tokens_out":  *tokensOut,
	}
	if *contextPct >= 0 {
		payload["context_pct"] = *contextPct
	}

	body, err := json.Marshal(payload)
	if err != nil {
		fmt.Fprintf(stderr, "marshal error: %v\n", err)
		return 1
	}

	url := strings.TrimRight(*serverURL, "/") + "/api/hook"
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(stderr, "notify request failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fmt.Fprintf(stderr, "server returned %d: %s\n", resp.StatusCode, strings.TrimSpace(string(respBody)))
		return 1
	}

	fmt.Fprintf(stdout, "ok: %s (%s -> %s)\n", *sessionID, *agent, *status)
	return 0
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)

	serverURL := fs.String("server", defaultServerURL, "agentboard server URL")
	asJSON := fs.Bool("json", false, "Output raw JSON snapshot")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	url := strings.TrimRight(*serverURL, "/") + "/api/sessions"
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintf(stderr, "status request failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		fmt.Fprintf(stderr, "failed reading response: %v\n", err)
		return 1
	}
	if resp.StatusCode >= 300 {
		fmt.Fprintf(stderr, "server returned %d: %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
		return 1
	}

	if *asJSON {
		fmt.Fprintln(stdout, strings.TrimSpace(string(body)))
		return 0
	}

	var snap model.Snapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		fmt.Fprintf(stderr, "failed decoding snapshot: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "Mode: %s | Total: %d | Running: %d | Waiting: %d (Attention: %d) | Errors: %d | Tokens: %d\n",
		snap.Mode, snap.Summary.Total, snap.Summary.Running, snap.Summary.Waiting,
		snap.Summary.Attention, snap.Summary.Errors, snap.Summary.TotalTokens)
	if len(snap.Sessions) == 0 {
		fmt.Fprintln(stdout, "No active sessions.")
		return 0
	}

	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tPROJECT\tSESSION\tSTATUS\tWAIT\tCTX%\tTOKENS(IN/OUT)\tNOTE")
	for _, s := range snap.Sessions {
		waitStr := "-"
		if s.Status == model.StatusWaitingApproval {
			waitStr = fmt.Sprintf("%ds", s.WaitSeconds)
			if s.Attention {
				waitStr += "!"
			}
		}
		proj := s.Project
		if proj == "" {
			proj = "-"
		}
		note := s.Note
		if note == "" {
			note = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%.1f%%\t%d/%d\t%s\n",
			s.Agent, proj, s.SessionID, s.Status, waitStr, s.ContextPct, s.TokensIn, s.TokensOut, note)
	}
	_ = tw.Flush()
	return 0
}

func runFocus(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: agentboard focus <title-substr-or-pid>")
		return 2
	}
	query := strings.Join(args, " ")
	res, err := focus.FocusWindow(query)
	if err != nil {
		fmt.Fprintf(stderr, "focus failed: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, res.Message)
	return 0
}

func runHooks(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hooks", flag.ContinueOnError)
	fs.SetOutput(stderr)

	agent := fs.String("agent", "generic", "Target agent: claude | codex | generic")
	serverURL := fs.String("server", defaultServerURL, "agentboard server URL")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	srv := strings.TrimRight(*serverURL, "/")
	switch strings.ToLower(strings.TrimSpace(*agent)) {
	case "claude":
		fmt.Fprintf(stdout, `# Claude Code hooks (~/.claude/settings.json)
{
  "hooks": {
    "Notification": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "agentboard notify --server %s --session claude-main --agent claude --status waiting_approval --window \"Windows Terminal\" --note \"Approval or input needed\""
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "agentboard notify --server %s --session claude-main --agent claude --status done --note \"Turn complete\""
          }
        ]
      }
    ]
  }
}
`, srv, srv)
	case "codex":
		fmt.Fprintf(stdout, `# Codex notify command (call from your wrapper or ~/.codex/config.toml notify hook)
agentboard notify --server %s --session codex-main --agent codex --status waiting_approval --window "Windows Terminal" --note "Codex needs attention"
`, srv)
	default:
		fmt.Fprintf(stdout, `# Generic CLI notify (any agent or script)
agentboard notify --server %s --session demo-1 --agent custom --status running --project my-app --window "Windows Terminal" --note "Working"

# Generic HTTP POST (loopback only)
curl -s -X POST %s/api/hook -H "Content-Type: application/json" -d '{"session_id":"demo-1","agent":"custom","project":"my-app","status":"waiting_approval","window_hint":"Windows Terminal","note":"Approve command"}'
`, srv, srv)
	}
	return 0
}

func autoDiscoverCodexDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	candidates := []string{
		filepath.Join(home, ".codex", "sessions"),
		filepath.Join(home, ".codex"),
	}
	var out []string
	for _, dir := range candidates {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			out = append(out, dir)
			break
		}
	}
	return out
}

func autoDiscoverClaudeDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	candidates := []string{
		filepath.Join(home, ".claude", "projects"),
		filepath.Join(home, ".claude"),
	}
	var out []string
	for _, dir := range candidates {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			out = append(out, dir)
			break
		}
	}
	return out
}
