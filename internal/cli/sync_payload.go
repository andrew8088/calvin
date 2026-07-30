package cli

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"time"

	"github.com/andrew8088/calvin/internal/calendar"
)

var sensitiveSyncValue = regexp.MustCompile(`(?i)(access_token|refresh_token|syncToken|token)(=|:)[^&\s]+`)
var sensitiveQueryValue = regexp.MustCompile(`([?&][^=&\s]+)=([^&\s]+)`)
var authorizationValue = regexp.MustCompile(`(?i)(authorization\s*:\s*)([^\s]+(?:\s+[^\s]+)?)`)

func newCycleID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func safeSyncError(err error) string {
	message := sensitiveSyncValue.ReplaceAllString(err.Error(), "$1$2[redacted]")
	message = sensitiveQueryValue.ReplaceAllString(message, "$1=[redacted]")
	return authorizationValue.ReplaceAllString(message, "$1[redacted]")
}

func syncMode(full bool) string {
	if full {
		return "full"
	}
	return "incremental"
}

func buildSyncHookPayload(cycleID, trigger string, started, completed time.Time, committed int, calendars []calendar.SyncCalendarResult, errors []calendar.SyncError) calendar.SyncHookPayload {
	totals := calendar.SyncCounts{}
	for _, result := range calendars {
		totals = calendar.AddSyncCounts(totals, result.SyncCounts)
	}
	outcome := "degraded"
	if committed == 0 {
		outcome = "failed"
	} else if len(errors) == 0 && committed == len(calendars) {
		outcome = "success"
	}
	if errors == nil {
		errors = []calendar.SyncError{}
	}
	return calendar.SyncHookPayload{
		SchemaVersion: 1,
		HookType:      "after-sync",
		CycleID:       cycleID,
		Trigger:       trigger,
		StartedAt:     started.UTC().Format(time.RFC3339Nano),
		CompletedAt:   completed.UTC().Format(time.RFC3339Nano),
		DurationMs:    completed.Sub(started).Milliseconds(),
		Outcome:       outcome,
		Totals:        totals,
		Calendars:     calendars,
		Errors:        errors,
	}
}
