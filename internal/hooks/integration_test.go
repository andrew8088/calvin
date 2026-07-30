package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrew8088/calvin/internal/calendar"
	"github.com/andrew8088/calvin/internal/config"
	"github.com/andrew8088/calvin/internal/db"
	"github.com/andrew8088/calvin/internal/logging"
)

func setupTestEnv(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("XDG_DATA_HOME", tmp)
	os.MkdirAll(filepath.Join(tmp, "calvin"), 0755)
}

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(":memory:", false)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func writeScript(t *testing.T, dir, name, content string) Hook {
	t.Helper()
	path := filepath.Join(dir, name)
	os.WriteFile(path, []byte(content), 0755)
	return Hook{Name: name, Type: "before-event-start", Path: path}
}

func testCfg() *config.Config {
	cfg := config.Default()
	cfg.HookTimeoutSeconds = 5
	cfg.MaxConcurrentHooks = 2
	cfg.HookOutputMaxBytes = 1024
	return cfg
}

func testEvent() calendar.Event {
	return calendar.Event{
		ID:    "evt-1",
		Title: "Test Meeting",
		Start: time.Date(2026, 4, 14, 10, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 4, 14, 11, 0, 0, 0, time.UTC),
	}
}

func TestFireHooks_Success(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	hook := writeScript(t, dir, "echo-hook", "#!/bin/sh\necho hello")
	executor := NewExecutor(testCfg(), d)

	results := executor.FireHooks(context.Background(), testEvent(), "before-event-start", []Hook{hook}, nil, nil)

	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Status != "success" {
		t.Errorf("status = %q, want 'success'", results[0].Status)
	}
	if results[0].Stdout != "hello\n" {
		t.Errorf("stdout = %q, want 'hello\\n'", results[0].Stdout)
	}
	if results[0].EventID != "evt-1" {
		t.Errorf("EventID = %q", results[0].EventID)
	}
}

func TestFireHooks_Failure(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	hook := writeScript(t, dir, "fail-hook", "#!/bin/sh\necho oops >&2\nexit 1")
	executor := NewExecutor(testCfg(), d)

	results := executor.FireHooks(context.Background(), testEvent(), "before-event-start", []Hook{hook}, nil, nil)

	if results[0].Status != "failed" {
		t.Errorf("status = %q, want 'failed'", results[0].Status)
	}
	if results[0].Stderr != "oops\n" {
		t.Errorf("stderr = %q, want 'oops\\n'", results[0].Stderr)
	}
	if results[0].Err == nil {
		t.Error("expected non-nil Err")
	}
}

func TestFireHooks_Timeout(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	cfg := testCfg()
	cfg.HookTimeoutSeconds = 1

	hook := writeScript(t, dir, "slow-hook", "#!/bin/sh\nwhile true; do :; done")
	executor := NewExecutor(cfg, d)

	results := executor.FireHooks(context.Background(), testEvent(), "before-event-start", []Hook{hook}, nil, nil)

	if results[0].Status != "timeout" {
		t.Errorf("status = %q, want 'timeout'", results[0].Status)
	}
}

func TestFireHooks_Dedup(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	hook := writeScript(t, dir, "dedup-hook", "#!/bin/sh\necho first")
	executor := NewExecutor(testCfg(), d)
	event := testEvent()

	results := executor.FireHooks(context.Background(), event, "before-event-start", []Hook{hook}, nil, nil)
	if results[0].Status != "success" {
		t.Fatalf("first run: status = %q", results[0].Status)
	}

	results = executor.FireHooks(context.Background(), event, "before-event-start", []Hook{hook}, nil, nil)
	if results[0].Status != "skipped" {
		t.Errorf("second run: status = %q, want 'skipped'", results[0].Status)
	}
}

func TestFireHooks_ReceivesStdin(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	hook := writeScript(t, dir, "stdin-hook", "#!/bin/sh\ncat")
	executor := NewExecutor(testCfg(), d)

	results := executor.FireHooks(context.Background(), testEvent(), "before-event-start", []Hook{hook}, nil, nil)

	if results[0].Status != "success" {
		t.Fatalf("status = %q, stderr = %q", results[0].Status, results[0].Stderr)
	}
	if results[0].Stdout == "" {
		t.Error("expected non-empty stdout from stdin passthrough")
	}
}

func TestFireHooks_SetsEventFileEnv(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	hook := writeScript(t, dir, "event-file-hook", "#!/bin/sh\nif [ -z \"$CALVIN_EVENT_FILE\" ]; then\n  echo missing >&2\n  exit 1\nfi\ncat \"$CALVIN_EVENT_FILE\"")
	executor := NewExecutor(testCfg(), d)

	results := executor.FireHooks(context.Background(), testEvent(), "before-event-start", []Hook{hook}, nil, nil)

	if results[0].Status != "success" {
		t.Fatalf("status = %q, stderr = %q", results[0].Status, results[0].Stderr)
	}
	if !strings.Contains(results[0].Stdout, `"title":"Test Meeting"`) {
		t.Fatalf("stdout missing event title JSON: %q", results[0].Stdout)
	}
}

func TestFireHooks_Concurrent(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	var hks []Hook
	for i := 0; i < 4; i++ {
		name := "hook-" + string(rune('a'+i))
		hks = append(hks, writeScript(t, dir, name, "#!/bin/sh\necho ok"))
	}

	cfg := testCfg()
	cfg.MaxConcurrentHooks = 4
	executor := NewExecutor(cfg, d)

	results := executor.FireHooks(context.Background(), testEvent(), "before-event-start", hks, nil, nil)

	successCount := 0
	for _, r := range results {
		if r.Status == "success" {
			successCount++
		}
	}
	if successCount != 4 {
		t.Errorf("expected 4 successes, got %d", successCount)
	}
}

func TestFireHooks_RecordsExecution(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()

	hook := writeScript(t, dir, "record-hook", "#!/bin/sh\necho recorded")
	executor := NewExecutor(testCfg(), d)

	executor.FireHooks(context.Background(), testEvent(), "before-event-start", []Hook{hook}, nil, nil)

	execs, err := d.GetHookExecutions("evt-1")
	if err != nil {
		t.Fatalf("GetHookExecutions: %v", err)
	}
	if len(execs) != 1 {
		t.Fatalf("expected 1 execution record, got %d", len(execs))
	}
	if execs[0].Status != "success" {
		t.Errorf("recorded status = %q", execs[0].Status)
	}
	if execs[0].HookName != "record-hook" {
		t.Errorf("recorded hook name = %q", execs[0].HookName)
	}
}

func TestFireSyncHooks_UsesCycleIdentityAndEnvironment(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	dir := t.TempDir()
	hook := writeScript(t, dir, "sync-hook", "#!/bin/sh\ntest \"$CALVIN_HOOK_TYPE\" = after-sync || exit 2\ntest \"$CALVIN_CYCLE_ID\" = 00000000000000000000000000000001 || exit 3\ntest -n \"$CALVIN_SYNC_FILE\" || exit 4\ncat \"$CALVIN_SYNC_FILE\"")
	hook.Type = "after-sync"
	executor := NewExecutor(testCfg(), d)
	payload := calendar.SyncHookPayload{SchemaVersion: 1, HookType: "after-sync", CycleID: "00000000000000000000000000000001", Errors: []calendar.SyncError{}}

	results := executor.FireSyncHooks(context.Background(), payload, []Hook{hook})
	if len(results) != 1 || results[0].Status != "success" || results[0].CycleID != payload.CycleID {
		t.Fatalf("results = %#v", results)
	}
	execs, err := d.ListHookExecutions("after-sync", 20)
	if err != nil || len(execs) != 1 || execs[0].CycleID != payload.CycleID {
		t.Fatalf("executions = %#v, err = %v", execs, err)
	}
}

func TestFireSyncHooks_WaitsForConcurrencySlot(t *testing.T) {
	setupTestEnv(t)
	logging.InitStdout()
	d := openTestDB(t)
	hook := writeScript(t, t.TempDir(), "queued-sync-hook", "#!/bin/sh\necho ran")
	hook.Type = "after-sync"
	cfg := testCfg()
	cfg.HookTimeoutSeconds = 1
	cfg.MaxConcurrentHooks = 1
	executor := NewExecutor(cfg, d)
	executor.semaphore <- struct{}{}

	done := make(chan []Result, 1)
	go func() {
		done <- executor.FireSyncHooks(context.Background(), calendar.SyncHookPayload{
			SchemaVersion: 1,
			HookType:      "after-sync",
			CycleID:       "00000000000000000000000000000001",
			Errors:        []calendar.SyncError{},
		}, []Hook{hook})
	}()
	time.Sleep(1100 * time.Millisecond)
	<-executor.semaphore

	results := <-done
	if len(results) != 1 || results[0].Status != "success" {
		t.Fatalf("results = %#v", results)
	}
}
