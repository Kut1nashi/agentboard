package hub

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Kut1nashi/agentboard/internal/model"
)

func TestHubApprovalAttentionLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	h := New(Config{
		WarnWait: 60 * time.Second,
		Now:      func() time.Time { return now },
	})

	// 1. running
	s, err := h.ApplyHook(model.HookEvent{
		SessionID: "s-1",
		Agent:     "codex",
		Project:   "agentboard",
		Status:    "running",
		Note:      "editing parser",
		TokensIn:  10000,
		TokensOut: 500,
	})
	if err != nil {
		t.Fatalf("ApplyHook running failed: %v", err)
	}
	if s.Status != model.StatusRunning || s.Attention {
		t.Fatalf("unexpected state: %+v", s)
	}

	// 2. waiting_approval (t = 0s, not yet attention)
	now = now.Add(10 * time.Second)
	s, err = h.ApplyHook(model.HookEvent{
		SessionID: "s-1",
		Agent:     "codex",
		Status:    "waiting_approval",
		Note:      "approve shell command",
	})
	if err != nil {
		t.Fatalf("ApplyHook waiting_approval failed: %v", err)
	}
	if s.Status != model.StatusWaitingApproval || s.Attention || s.WaitSeconds != 0 {
		t.Fatalf("expected non-attention wait at 0s, got %+v", s)
	}

	// 3. Repeated waiting_approval event must NOT reset WaitingSince timer.
	now = now.Add(30 * time.Second)
	s, err = h.ApplyHook(model.HookEvent{
		SessionID: "s-1",
		Agent:     "codex",
		Status:    "waiting_approval",
		Note:      "still waiting",
	})
	if err != nil {
		t.Fatalf("ApplyHook repeated waiting failed: %v", err)
	}
	if s.WaitSeconds != 30 || s.Attention {
		t.Fatalf("expected wait=30s attention=false, got wait=%d attention=%v", s.WaitSeconds, s.Attention)
	}

	// 4. Advance past warn threshold (total 65s).
	now = now.Add(35 * time.Second)
	changed := h.RefreshTimers()
	if !changed {
		t.Fatalf("expected RefreshTimers to report change")
	}
	snap := h.Snapshot()
	if snap.Summary.Attention != 1 || snap.Summary.Waiting != 1 {
		t.Fatalf("unexpected summary: %+v", snap.Summary)
	}
	if !snap.Sessions[0].Attention || snap.Sessions[0].WaitSeconds != 65 {
		t.Fatalf("expected attention=true wait=65, got %+v", snap.Sessions[0])
	}

	// 5. done clears attention and wait timer.
	now = now.Add(5 * time.Second)
	s, err = h.ApplyHook(model.HookEvent{
		SessionID: "s-1",
		Agent:     "codex",
		Status:    "done",
		Note:      "all checks passed",
	})
	if err != nil {
		t.Fatalf("ApplyHook done failed: %v", err)
	}
	if s.Status != model.StatusDone || s.Attention || s.WaitSeconds != 0 {
		t.Fatalf("expected cleared done state, got %+v", s)
	}
}

func TestHubUrgencySortingAndSubscribe(t *testing.T) {
	now := time.Date(2026, 12, 29, 20, 0, 0, 0, time.UTC)
	h := New(Config{
		WarnWait: 30 * time.Second,
		Now:      func() time.Time { return now },
	})

	ch, unsub := h.Subscribe()
	defer unsub()

	_, _ = h.ApplyHook(model.HookEvent{SessionID: "done-1", Agent: "claude", Status: "done"})
	_, _ = h.ApplyHook(model.HookEvent{SessionID: "run-1", Agent: "codex", Status: "running"})
	_, _ = h.ApplyHook(model.HookEvent{SessionID: "err-1", Agent: "claude", Status: "error"})
	_, _ = h.ApplyHook(model.HookEvent{SessionID: "wait-1", Agent: "codex", Status: "waiting_approval"})

	snap := h.Snapshot()
	wantOrder := []string{"wait-1", "err-1", "run-1", "done-1"}
	if len(snap.Sessions) != len(wantOrder) {
		t.Fatalf("got %d sessions, want %d", len(snap.Sessions), len(wantOrder))
	}
	for i, want := range wantOrder {
		if snap.Sessions[i].SessionID != want {
			t.Errorf("pos %d = %s, want %s", i, snap.Sessions[i].SessionID, want)
		}
	}

	select {
	case ev := <-ch:
		if ev.Summary.Total == 0 {
			t.Errorf("expected non-empty snapshot event")
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for subscriber event")
	}
}

func TestHubConcurrentAccess(t *testing.T) {
	h := New(Config{WarnWait: 60 * time.Second})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = h.ApplyHook(model.HookEvent{
					SessionID: fmt.Sprintf("worker-%d", id),
					Agent:     "codex",
					Status:    "running",
					TokensIn:  int64(j * 100),
				})
				_ = h.Snapshot()
				_ = h.RefreshTimers()
			}
		}(i)
	}
	wg.Wait()
	if got := h.Snapshot().Summary.Total; got != 16 {
		t.Fatalf("expected 16 sessions, got %d", got)
	}
}

func TestHubConcurrentSubscribeUnsubscribeBroadcast(t *testing.T) {
	h := New(Config{WarnWait: 10 * time.Second})
	var wg sync.WaitGroup

	// Heavy concurrent Subscribe/Unsubscribe churn.
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				ch, unsub := h.Subscribe()
				// Opportunistically drain at most one event without blocking.
				select {
				case <-ch:
				default:
				}
				unsub()
			}
		}()
	}

	// Concurrent broadcasts across all publish paths.
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_, _ = h.ApplyHook(model.HookEvent{
					SessionID: fmt.Sprintf("churn-%d", id),
					Agent:     "codex",
					Status:    "running",
					TokensIn:  int64(j),
				})
				h.MergeScanned([]model.Session{{
					SessionID: fmt.Sprintf("scan-%d", id),
					Agent:     "claude",
					Status:    model.StatusRunning,
					TokensIn:  int64(j),
					UpdatedAt: time.Now().UTC(),
				}})
				_ = h.RefreshTimers()
			}
		}(i)
	}

	wg.Wait()

	h.mu.RLock()
	remaining := len(h.subscribers)
	h.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected 0 remaining subscribers, got %d", remaining)
	}
}

func TestHubSlowConsumerGetsLatestSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	h := New(Config{
		WarnWait: 60 * time.Second,
		Now:      func() time.Time { return now },
	})

	ch, unsub := h.Subscribe()
	defer unsub()

	const totalUpdates = 50
	for i := 1; i <= totalUpdates; i++ {
		now = now.Add(time.Second)
		status := "running"
		if i == totalUpdates {
			status = "done"
		}
		_, err := h.ApplyHook(model.HookEvent{
			SessionID: "slow-1",
			Agent:     "codex",
			Status:    status,
			Note:      fmt.Sprintf("step-%d", i),
			TokensIn:  int64(i * 10),
		})
		if err != nil {
			t.Fatalf("ApplyHook step %d failed: %v", i, err)
		}
	}

	wantSnap := h.Snapshot()
	if wantSnap.Seq != totalUpdates {
		t.Fatalf("expected Snapshot seq=%d, got %d", totalUpdates, wantSnap.Seq)
	}

	// Drain all queued snapshots and keep the last one delivered.
	var last model.Snapshot
	received := 0
	for {
		select {
		case s := <-ch:
			last = s
			received++
		default:
			goto drained
		}
	}
drained:
	if received == 0 {
		t.Fatalf("expected subscriber to receive snapshots")
	}
	if last.Seq != wantSnap.Seq {
		t.Fatalf("slow consumer missed latest snapshot: got seq=%d, want seq=%d", last.Seq, wantSnap.Seq)
	}
	if len(last.Sessions) != 1 || last.Sessions[0].Status != model.StatusDone || last.Sessions[0].Note != fmt.Sprintf("step-%d", totalUpdates) {
		t.Fatalf("slow consumer final session mismatch: %+v", last.Sessions)
	}
}
