package calendar

import (
	"context"
	"fmt"
	"time"
)

// BackfillWindow returns the span a backfill of the given number of calendar
// days covers. Days count today, so one day is local midnight today up to now
// and seven days reaches back to midnight six days ago.
//
// The start is found by calendar arithmetic rather than by subtracting 24-hour
// blocks, so it stays at local midnight across a daylight-saving change.
func BackfillWindow(now time.Time, days int) (start, end time.Time) {
	first := now.AddDate(0, 0, -(days - 1))
	return time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, now.Location()), now
}

// FetchBetween returns every event on the calendar that overlaps the span from
// start to end, cancelled ones included.
//
// Unlike Sync it is a plain bounded read: it neither sends nor returns a sync
// token, so it cannot disturb incremental sync state.
func (s *Syncer) FetchBetween(ctx context.Context, calendarID string, start, end time.Time) ([]Event, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	srv, err := s.service(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating calendar service: %w", err)
	}

	plan := syncQueryPlan{
		timeMin: start.Format(time.RFC3339),
		timeMax: end.Format(time.RFC3339),
	}

	var events []Event
	pageToken := ""
	for {
		call := applySyncRequestSpec(srv.Events.List(calendarID), plan.requestSpec(pageToken))

		result, err := call.Context(ctx).Do()
		if err != nil {
			return nil, fmt.Errorf("fetching events: %w", err)
		}

		for _, item := range result.Items {
			event, ok := convertEvent(item, calendarID)
			if !ok {
				continue
			}
			events = append(events, event)
		}

		if result.NextPageToken == "" {
			return events, nil
		}
		pageToken = result.NextPageToken
	}
}
