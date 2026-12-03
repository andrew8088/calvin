package calendar

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	googlecalendar "google.golang.org/api/calendar/v3"
	"google.golang.org/api/option"
)

func TestBackfillWindow(t *testing.T) {
	toronto, err := time.LoadLocation("America/Toronto")
	if err != nil {
		t.Skipf("time zone database unavailable: %v", err)
	}

	tests := []struct {
		name      string
		now       time.Time
		days      int
		wantStart time.Time
	}{
		{
			name:      "one day is today so far",
			now:       time.Date(2026, 12, 3, 11, 58, 30, 0, time.UTC),
			days:      1,
			wantStart: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		},
		{
			name:      "seven days reaches back six days before today",
			now:       time.Date(2026, 12, 3, 11, 58, 30, 0, time.UTC),
			days:      7,
			wantStart: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC),
		},
		{
			name:      "crosses a month boundary",
			now:       time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC),
			days:      3,
			wantStart: time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC),
		},
		{
			// Clocks spring forward on 2026-03-08, so the span is 23 hours short
			// of three whole days.
			name:      "stays at local midnight across spring forward",
			now:       time.Date(2026, 3, 9, 10, 0, 0, 0, toronto),
			days:      3,
			wantStart: time.Date(2026, 3, 7, 0, 0, 0, 0, toronto),
		},
		{
			// Clocks fall back on 2026-11-01.
			name:      "stays at local midnight across fall back",
			now:       time.Date(2026, 11, 2, 10, 0, 0, 0, toronto),
			days:      3,
			wantStart: time.Date(2026, 10, 31, 0, 0, 0, 0, toronto),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end := BackfillWindow(tt.now, tt.days)

			if !start.Equal(tt.wantStart) {
				t.Errorf("start = %s, want %s", start.Format(time.RFC3339), tt.wantStart.Format(time.RFC3339))
			}
			if h, m, s := start.Clock(); h != 0 || m != 0 || s != 0 {
				t.Errorf("start = %s, want local midnight", start.Format(time.RFC3339))
			}
			if start.Location() != tt.now.Location() {
				t.Errorf("start location = %s, want %s", start.Location(), tt.now.Location())
			}
			if !end.Equal(tt.now) {
				t.Errorf("end = %s, want %s", end.Format(time.RFC3339), tt.now.Format(time.RFC3339))
			}
		})
	}
}

func TestFetchBetweenSendsBoundedQueryWithoutSyncToken(t *testing.T) {
	start := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 3, 11, 58, 0, 0, time.UTC)
	syncer := NewSyncer(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "token"}))

	syncer.newService = func(ctx context.Context, _ oauth2.TokenSource) (*googlecalendar.Service, error) {
		client := &http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				query := req.URL.Query()
				if got := query.Get("timeMin"); got != start.Format(time.RFC3339) {
					t.Errorf("timeMin = %q, want %q", got, start.Format(time.RFC3339))
				}
				if got := query.Get("timeMax"); got != end.Format(time.RFC3339) {
					t.Errorf("timeMax = %q, want %q", got, end.Format(time.RFC3339))
				}
				if got := query.Get("syncToken"); got != "" {
					t.Errorf("syncToken = %q, want empty", got)
				}
				if got := query.Get("orderBy"); got != "" {
					t.Errorf("orderBy = %q, want empty", got)
				}
				if got := query.Get("singleEvents"); got != "true" {
					t.Errorf("singleEvents = %q, want true", got)
				}
				if got := query.Get("showDeleted"); got != "true" {
					t.Errorf("showDeleted = %q, want true", got)
				}

				return jsonResponse(req, `{
					"items": [
						{
							"id": "evt-held",
							"summary": "Standup",
							"start": {"dateTime": "2026-12-01T12:00:00Z"},
							"end": {"dateTime": "2026-12-01T12:30:00Z"}
						},
						{
							"id": "evt-called-off",
							"summary": "Retro",
							"status": "cancelled",
							"start": {"dateTime": "2026-12-02T15:00:00Z"},
							"end": {"dateTime": "2026-12-02T16:00:00Z"}
						}
					]
				}`), nil
			}),
		}

		return googlecalendar.NewService(
			ctx,
			option.WithHTTPClient(client),
			option.WithEndpoint("https://calendar.test/"),
		)
	}

	events, err := syncer.FetchBetween(context.Background(), "work@company.com", start, end)
	if err != nil {
		t.Fatalf("FetchBetween: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].ID != "evt-held" || events[0].Status != "confirmed" {
		t.Errorf("first event = %s (%s), want evt-held (confirmed)", events[0].ID, events[0].Status)
	}
	if events[1].ID != "evt-called-off" || events[1].Status != "cancelled" {
		t.Errorf("second event = %s (%s), want evt-called-off (cancelled)", events[1].ID, events[1].Status)
	}
	if events[0].Calendar != "work@company.com" || events[1].Calendar != "work@company.com" {
		t.Errorf("events should carry the calendar ID, got %+v", events)
	}
}

func TestFetchBetweenFollowsPagesWithTheSameBounds(t *testing.T) {
	start := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 3, 11, 58, 0, 0, time.UTC)
	syncer := NewSyncer(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "token"}))

	var seenPageTokens []string
	syncer.newService = func(ctx context.Context, _ oauth2.TokenSource) (*googlecalendar.Service, error) {
		client := &http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				query := req.URL.Query()
				seenPageTokens = append(seenPageTokens, query.Get("pageToken"))
				if got := query.Get("timeMin"); got != start.Format(time.RFC3339) {
					t.Errorf("timeMin = %q, want %q", got, start.Format(time.RFC3339))
				}
				if got := query.Get("timeMax"); got != end.Format(time.RFC3339) {
					t.Errorf("timeMax = %q, want %q", got, end.Format(time.RFC3339))
				}

				if query.Get("pageToken") == "" {
					return jsonResponse(req, `{
						"items": [
							{
								"id": "evt-1",
								"summary": "Planning",
								"start": {"dateTime": "2026-11-27T10:00:00Z"},
								"end": {"dateTime": "2026-11-27T11:00:00Z"}
							}
						],
						"nextPageToken": "page-2"
					}`), nil
				}
				return jsonResponse(req, `{
					"items": [
						{
							"id": "evt-2",
							"summary": "Retro",
							"start": {"dateTime": "2026-11-30T12:00:00Z"},
							"end": {"dateTime": "2026-11-30T13:00:00Z"}
						}
					]
				}`), nil
			}),
		}

		return googlecalendar.NewService(
			ctx,
			option.WithHTTPClient(client),
			option.WithEndpoint("https://calendar.test/"),
		)
	}

	events, err := syncer.FetchBetween(context.Background(), "primary", start, end)
	if err != nil {
		t.Fatalf("FetchBetween: %v", err)
	}
	if len(events) != 2 || events[0].ID != "evt-1" || events[1].ID != "evt-2" {
		t.Fatalf("events = %+v, want evt-1 then evt-2", events)
	}
	if len(seenPageTokens) != 2 || seenPageTokens[0] != "" || seenPageTokens[1] != "page-2" {
		t.Fatalf("page tokens = %q, want an empty first request then page-2", seenPageTokens)
	}
}

func TestFetchBetweenReportsAPIFailure(t *testing.T) {
	syncer := NewSyncer(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "token"}))

	syncer.newService = func(ctx context.Context, _ oauth2.TokenSource) (*googlecalendar.Service, error) {
		client := &http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				resp := jsonResponse(req, `{"error": {"code": 403, "message": "Forbidden"}}`)
				resp.StatusCode = http.StatusForbidden
				return resp, nil
			}),
		}

		return googlecalendar.NewService(
			ctx,
			option.WithHTTPClient(client),
			option.WithEndpoint("https://calendar.test/"),
		)
	}

	_, err := syncer.FetchBetween(context.Background(), "primary", time.Now().Add(-time.Hour), time.Now())
	if err == nil {
		t.Fatal("expected an error when the API refuses the request")
	}
	if !strings.Contains(err.Error(), "fetching events") {
		t.Errorf("error = %q, want it to say what was being done", err)
	}
}
