package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/andrew8088/calvin/internal/calendar"
	"github.com/andrew8088/calvin/internal/config"
)

type backfillFetch struct {
	calendarID string
	start, end time.Time
}

type fakeEventFetcher struct {
	events map[string][]calendar.Event
	err    error
	calls  []backfillFetch
}

func (f *fakeEventFetcher) FetchBetween(_ context.Context, calendarID string, start, end time.Time) ([]calendar.Event, error) {
	f.calls = append(f.calls, backfillFetch{calendarID: calendarID, start: start, end: end})
	if f.err != nil {
		return nil, f.err
	}
	return f.events[calendarID], nil
}

func backfillTestEvent(id, calendarID, title, status string) calendar.Event {
	return calendar.Event{
		ID:       id,
		Title:    title,
		Start:    time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		End:      time.Date(2026, 12, 1, 12, 30, 0, 0, time.UTC),
		Calendar: calendarID,
		Status:   status,
	}
}

func TestBackfillCalendarsUpsertsEventsAndLeavesSyncStateAlone(t *testing.T) {
	database := openStartTestDB(t)
	start := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 3, 11, 58, 0, 0, time.UTC)

	if err := database.SetSyncToken("primary", "stored-token"); err != nil {
		t.Fatalf("SetSyncToken: %v", err)
	}
	for _, cached := range []calendar.Event{
		backfillTestEvent("evt-renamed", "primary", "Old title", "confirmed"),
		backfillTestEvent("evt-called-off", "primary", "Retro", "confirmed"),
	} {
		if err := database.UpsertEvent(cached, 3); err != nil {
			t.Fatalf("UpsertEvent: %v", err)
		}
	}

	fetcher := &fakeEventFetcher{events: map[string][]calendar.Event{
		"primary": {
			backfillTestEvent("evt-renamed", "primary", "New title", "confirmed"),
			backfillTestEvent("evt-called-off", "primary", "Retro", "cancelled"),
			backfillTestEvent("evt-missed", "primary", "Planning", "confirmed"),
		},
	}}

	results, err := backfillCalendars(context.Background(), fetcher, database, []config.CalendarConfig{{ID: "primary"}}, start, end)
	if err != nil {
		t.Fatalf("backfillCalendars: %v", err)
	}

	want := backfillCalendarResult{CalendarID: "primary", Fetched: 3, Added: 1, Modified: 1, Deleted: 1}
	if len(results) != 1 || results[0] != want {
		t.Fatalf("results = %+v, want [%+v]", results, want)
	}
	if len(fetcher.calls) != 1 || !fetcher.calls[0].start.Equal(start) || !fetcher.calls[0].end.Equal(end) {
		t.Fatalf("fetches = %+v, want one covering %s to %s", fetcher.calls, start, end)
	}

	renamed, err := database.GetEvent("evt-renamed")
	if err != nil || renamed == nil {
		t.Fatalf("GetEvent(evt-renamed) = %v, %v", renamed, err)
	}
	if renamed.Title != "New title" {
		t.Errorf("evt-renamed title = %q, want New title", renamed.Title)
	}
	calledOff, err := database.GetEvent("evt-called-off")
	if err != nil || calledOff == nil {
		t.Fatalf("GetEvent(evt-called-off) = %v, %v", calledOff, err)
	}
	if calledOff.Status != "cancelled" {
		t.Errorf("evt-called-off status = %q, want cancelled", calledOff.Status)
	}
	missed, err := database.GetEvent("evt-missed")
	if err != nil || missed == nil {
		t.Fatalf("GetEvent(evt-missed) = %v, %v", missed, err)
	}

	token, err := database.GetSyncToken("primary")
	if err != nil {
		t.Fatalf("GetSyncToken: %v", err)
	}
	if token != "stored-token" {
		t.Errorf("sync token = %q, want it left as stored-token", token)
	}
	generation, err := database.GetSyncGeneration()
	if err != nil {
		t.Fatalf("GetSyncGeneration: %v", err)
	}
	if generation != 3 {
		t.Errorf("sync generation = %d, want it left at 3", generation)
	}
}

func TestBackfillCalendarsCoversEveryConfiguredCalendar(t *testing.T) {
	database := openStartTestDB(t)
	fetcher := &fakeEventFetcher{events: map[string][]calendar.Event{
		"primary":          {backfillTestEvent("evt-home", "primary", "Dentist", "confirmed")},
		"work@company.com": {backfillTestEvent("evt-work", "work@company.com", "Standup", "confirmed")},
	}}
	calendars := []config.CalendarConfig{{ID: "primary"}, {ID: "work@company.com"}}

	results, err := backfillCalendars(context.Background(), fetcher, database, calendars, time.Now().Add(-time.Hour), time.Now())
	if err != nil {
		t.Fatalf("backfillCalendars: %v", err)
	}

	if len(results) != 2 || results[0].CalendarID != "primary" || results[1].CalendarID != "work@company.com" {
		t.Fatalf("results = %+v, want primary then work@company.com", results)
	}
	for _, result := range results {
		if result.Fetched != 1 || result.Added != 1 {
			t.Errorf("%s: fetched %d, added %d, want 1 and 1", result.CalendarID, result.Fetched, result.Added)
		}
	}
	for _, id := range []string{"evt-home", "evt-work"} {
		event, err := database.GetEvent(id)
		if err != nil || event == nil {
			t.Errorf("GetEvent(%s) = %v, %v", id, event, err)
		}
	}
}

func TestBackfillCalendarsReportsWhichCalendarFailed(t *testing.T) {
	database := openStartTestDB(t)
	refused := errors.New("fetching events: googleapi: Error 403: Forbidden")
	fetcher := &fakeEventFetcher{err: refused}

	results, err := backfillCalendars(context.Background(), fetcher, database, []config.CalendarConfig{{ID: "work@company.com"}}, time.Now().Add(-time.Hour), time.Now())
	if !errors.Is(err, refused) {
		t.Fatalf("err = %v, want it to wrap the fetch failure", err)
	}
	if !strings.Contains(err.Error(), "work@company.com") {
		t.Errorf("err = %q, want it to name the calendar", err)
	}
	if results != nil {
		t.Errorf("results = %+v, want none", results)
	}
}

func TestBackfillCommandIsDescribedInTheCatalog(t *testing.T) {
	entry, ok := buildCommandCatalog(rootCmd)["backfill"]
	if !ok {
		t.Fatal("missing command metadata for backfill")
	}
	if !entry.MutatesState {
		t.Error("backfill mutates_state should be true")
	}
	if entry.ExitCodes[2] == "" {
		t.Error("backfill should document its usage-error exit code")
	}
	if !hasCatalogFlag(entry.Flags, "days") {
		t.Errorf("backfill flags = %#v, want --days", entry.Flags)
	}
}

func TestBackfillRejectsNonPositiveDays(t *testing.T) {
	stdout, stderr, err := runCLI(t, "backfill", "--days", "0", "--json")
	if exitCode(err) != 2 || stdout != "" || !json.Valid([]byte(stderr)) || !strings.Contains(stderr, "invalid_days") {
		t.Fatalf("exit=%d stdout=%s stderr=%s", exitCode(err), stdout, stderr)
	}
}

func TestBackfillJSONModeWithoutAuthFails(t *testing.T) {
	stdout, stderr, err := runCLI(t, "backfill", "--json")
	if exitCode(err) == 0 || stdout != "" || !json.Valid([]byte(stderr)) {
		t.Fatalf("stdout=%s stderr=%s", stdout, stderr)
	}
}
