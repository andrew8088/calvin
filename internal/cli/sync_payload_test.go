package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/andrew8088/calvin/internal/calendar"
)

func TestBuildSyncHookPayload(t *testing.T) {
	started := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
	completed := started.Add(1250 * time.Millisecond)
	payload := buildSyncHookPayload("00000000000000000000000000000001", "manual", started, completed, 1, []calendar.SyncCalendarResult{{
		CalendarID: "primary", Outcome: "success", Mode: "full", SyncCounts: calendar.SyncCounts{Fetched: 4, Added: 1, Modified: 1, Deleted: 1},
	}}, nil)
	if payload.Outcome != "success" || payload.DurationMs != 1250 || payload.Totals.Fetched != 4 || len(payload.Errors) != 0 {
		t.Fatalf("payload = %#v", payload)
	}
}

func TestBuildSyncHookPayloadOutcomes(t *testing.T) {
	now := time.Now()
	failed := buildSyncHookPayload("id", "scheduled", now, now, 0, []calendar.SyncCalendarResult{{Outcome: "failed"}}, []calendar.SyncError{{Stage: "calendar_sync"}})
	if failed.Outcome != "failed" {
		t.Fatalf("outcome = %q, want failed", failed.Outcome)
	}
	degraded := buildSyncHookPayload("id", "scheduled", now, now, 1, []calendar.SyncCalendarResult{{Outcome: "success"}, {Outcome: "failed"}}, []calendar.SyncError{{Stage: "calendar_sync"}})
	if degraded.Outcome != "degraded" {
		t.Fatalf("outcome = %q, want degraded", degraded.Outcome)
	}
}

func TestSafeSyncErrorRedactsSecrets(t *testing.T) {
	got := safeSyncError(errors.New("request failed?syncToken=secret&calendar=private Authorization: Bearer also-secret"))
	if got == "" || strings.Contains(got, "secret") {
		t.Fatalf("safeSyncError() leaked secret: %q", got)
	}
}
