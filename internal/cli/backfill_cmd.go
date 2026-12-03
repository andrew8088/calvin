package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/andrew8088/calvin/internal/auth"
	"github.com/andrew8088/calvin/internal/calendar"
	"github.com/andrew8088/calvin/internal/config"
	"github.com/andrew8088/calvin/internal/db"
	"github.com/spf13/cobra"
)

var backfillDays int

var backfillCmd = &cobra.Command{
	Use:   "backfill",
	Short: "Fetch past events into the local cache",
	Long: `Fetches recent past events straight from Google Calendar and stores them in
the local cache: events that are missing are added, and ones that changed or
were cancelled are brought up to date.

The daemon only asks Google for events that have not ended yet, so days it was
not running stay missing or stale. Backfill fills them in. It works whether or
not the daemon is running and leaves sync state untouched.

--days counts calendar days including today, so --days 1 is today so far.`,
	Example: "  calvin backfill\n  calvin backfill --days 14",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runBackfill(time.Now(), backfillDays)
	},
}

func init() {
	backfillCmd.Flags().IntVar(&backfillDays, "days", 7, "Calendar days to fetch, counting today")
}

// eventFetcher is the part of calendar.Syncer that backfill needs.
type eventFetcher interface {
	FetchBetween(ctx context.Context, calendarID string, start, end time.Time) ([]calendar.Event, error)
}

type backfillCalendarResult struct {
	CalendarID string `json:"calendar_id"`
	Fetched    int    `json:"fetched"`
	Added      int    `json:"added"`
	Modified   int    `json:"modified"`
	Deleted    int    `json:"deleted"`
}

func runBackfill(now time.Time, days int) error {
	if days <= 0 {
		return newExitError(2, "backfill", "invalid_days", "--days must be positive", nil, nil)
	}

	cfg, err := config.Load()
	if err != nil {
		errMsg("Failed to load config", err.Error(), "calvin init")
		return err
	}

	if !auth.HasToken() {
		errMsg("No authentication token found",
			"Calvin needs access to your Google Calendar to work.",
			"calvin auth")
		return fmt.Errorf("no auth token")
	}

	ts, err := auth.TokenSource(cfg)
	if err != nil {
		return fmt.Errorf("loading token: %w", err)
	}

	database, err := db.Open(config.DBPath(), false)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	start, end := calendar.BackfillWindow(now, days)
	results, err := backfillCalendars(context.Background(), calendar.NewSyncer(ts), database, cfg.ResolvedCalendars(), start, end)
	if err != nil {
		return err
	}

	return renderBackfill(days, start, end, results)
}

// backfillCalendars fetches each calendar's events between start and end and
// upserts them. It writes at the current sync generation and never touches a
// sync token, so the daemon's next cycle carries on exactly where it was.
func backfillCalendars(ctx context.Context, fetcher eventFetcher, database *db.DB, calendars []config.CalendarConfig, start, end time.Time) ([]backfillCalendarResult, error) {
	generation, err := database.GetSyncGeneration()
	if err != nil {
		return nil, fmt.Errorf("reading sync generation: %w", err)
	}

	results := make([]backfillCalendarResult, 0, len(calendars))
	for _, cal := range calendars {
		events, err := fetcher.FetchBetween(ctx, cal.ID, start, end)
		if err != nil {
			return nil, fmt.Errorf("backfilling %s: %w", cal.ID, err)
		}

		diffs, err := diffEventsBeforeUpsert(database, events)
		if err != nil {
			return nil, fmt.Errorf("backfilling %s: %w", cal.ID, err)
		}

		if err := database.WithTransaction(ctx, func(tx *db.Tx) error {
			for _, event := range events {
				if err := tx.UpsertEvent(event, generation); err != nil {
					return fmt.Errorf("upserting event: %w", err)
				}
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("backfilling %s: %w", cal.ID, err)
		}

		counts := calendar.CountDiffs(diffs)
		results = append(results, backfillCalendarResult{
			CalendarID: cal.ID,
			Fetched:    len(events),
			Added:      counts.Added,
			Modified:   counts.Modified,
			Deleted:    counts.Deleted,
		})
	}

	return results, nil
}

func renderBackfill(days int, start, end time.Time, results []backfillCalendarResult) error {
	if wantsJSON() {
		return writeCommandJSON("backfill", map[string]any{
			"days":      days,
			"from":      start.Format(time.RFC3339),
			"to":        end.Format(time.RFC3339),
			"calendars": results,
		})
	}

	fmt.Printf("  %s Backfilled events since %s\n", symPass(), start.Format("Mon Jan 2"))
	for _, result := range results {
		fmt.Printf("    %s  %d fetched (%d new, %d changed, %d cancelled)\n",
			result.CalendarID, result.Fetched, result.Added, result.Modified, result.Deleted)
	}
	return nil
}
