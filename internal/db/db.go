package db

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"strings"
	"sync/atomic"

	"time"

	"github.com/andrew8088/calvin/internal/calendar"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

//go:embed migrations/*.sql
var migrations embed.FS

type DB struct {
	pool *sqlitex.Pool
}

type Tx struct {
	conn *sqlite.Conn
}

var memoryDBCounter atomic.Uint64

func Open(path string, readOnly bool) (*DB, error) {
	path = dbURI(path)

	flags := sqlite.OpenReadWrite | sqlite.OpenCreate | sqlite.OpenWAL | sqlite.OpenURI
	if readOnly {
		flags = sqlite.OpenReadOnly | sqlite.OpenWAL | sqlite.OpenURI
	}

	pool, err := sqlitex.NewPool(path, sqlitex.PoolOptions{
		Flags:    flags,
		PoolSize: 1,
		PrepareConn: func(conn *sqlite.Conn) error {
			return sqlitex.ExecuteTransient(conn, "PRAGMA busy_timeout = 5000", nil)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}

	if !readOnly {
		conn, err := pool.Take(context.Background())
		if err != nil {
			pool.Close()
			return nil, fmt.Errorf("taking migration connection: %w", err)
		}
		if err := migrate(conn); err != nil {
			pool.Put(conn)
			pool.Close()
			return nil, fmt.Errorf("running migrations: %w", err)
		}
		pool.Put(conn)
	}

	return &DB{pool: pool}, nil
}

func (d *DB) Close() error {
	return d.pool.Close()
}

func (d *DB) Checkpoint() error {
	return d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, "PRAGMA wal_checkpoint(TRUNCATE)", nil)
	})
}

func dbURI(path string) string {
	if path != ":memory:" {
		return path
	}
	return fmt.Sprintf("file:calvin-%d?mode=memory&cache=shared", memoryDBCounter.Add(1))
}

func (d *DB) withConn(ctx context.Context, fn func(*sqlite.Conn) error) error {
	conn, err := d.pool.Take(ctx)
	if err != nil {
		return err
	}
	defer d.pool.Put(conn)
	return fn(conn)
}

func migrate(conn *sqlite.Conn) error {
	if err := sqlitex.ExecuteTransient(conn, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`, nil); err != nil {
		return err
	}

	var current int
	if err := sqlitex.ExecuteTransient(conn, `SELECT COALESCE(MAX(version), 0) FROM schema_version`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			current = stmt.ColumnInt(0)
			return nil
		},
	}); err != nil {
		return err
	}

	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}

	for i, entry := range entries {
		version := i + 1
		if version <= current {
			continue
		}
		data, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return fmt.Errorf("reading migration %s: %w", entry.Name(), err)
		}
		if err := sqlitex.ExecuteScript(conn, string(data), nil); err != nil {
			return fmt.Errorf("executing migration %s: %w", entry.Name(), err)
		}
		if err := sqlitex.ExecuteTransient(conn, `INSERT INTO schema_version (version) VALUES (?)`, &sqlitex.ExecOptions{
			Args: []any{version},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) UpsertEvent(e calendar.Event, syncGen int64) error {
	return d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return upsertEvent(conn, e, syncGen)
	})
}

func upsertEvent(conn *sqlite.Conn, e calendar.Event, syncGen int64) error {
	hash := attendeesHash(e.Attendees)
	allDay := 0
	if e.AllDay {
		allDay = 1
	}
	return sqlitex.ExecuteTransient(conn, `
		INSERT INTO events (id, title, start_time, end_time, all_day, location, description,
			meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
			status, attendees_hash, sync_generation)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title=excluded.title, start_time=excluded.start_time, end_time=excluded.end_time,
			all_day=excluded.all_day, location=excluded.location, description=excluded.description,
			meeting_link=excluded.meeting_link, meeting_provider=excluded.meeting_provider,
			attendees_json=excluded.attendees_json, organizer=excluded.organizer,
			calendar_id=excluded.calendar_id, status=excluded.status,
			attendees_hash=excluded.attendees_hash, sync_generation=excluded.sync_generation,
			updated_at=datetime('now')
	`, &sqlitex.ExecOptions{
		Args: []any{
			e.ID, e.Title, e.Start.Format(time.RFC3339), e.End.Format(time.RFC3339),
			allDay, e.Location, e.Description, e.MeetingLink, e.MeetingProvider,
			attendeesJSON(e.Attendees), e.Organizer, e.Calendar, e.Status, hash, syncGen,
		},
	})
}

func (d *DB) GetEvent(id string) (*calendar.Event, error) {
	var event *calendar.Event
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT id, title, start_time, end_time, all_day, location, description,
				meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
				status, attendees_hash
			FROM events WHERE id = ?
		`, &sqlitex.ExecOptions{
			Args: []any{id},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				e, err := scanEvent(stmt)
				if err != nil {
					return err
				}
				event = &e
				return nil
			},
		})
	})
	return event, err
}

func (d *DB) ListEventsForDay(day time.Time) ([]calendar.Event, error) {
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
	end := start.Add(24 * time.Hour)
	return d.ListEventsBetween(start, end)
}

func (d *DB) ListUpcomingEvents(from time.Time, limit int) ([]calendar.Event, error) {
	var events []calendar.Event
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT id, title, start_time, end_time, all_day, location, description,
				meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
				status, attendees_hash
			FROM events WHERE start_time >= ? AND status != 'cancelled'
			ORDER BY start_time ASC LIMIT ?
		`, &sqlitex.ExecOptions{
			Args: []any{from.Format(time.RFC3339), limit},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				e, err := scanEvent(stmt)
				if err != nil {
					return err
				}
				events = append(events, e)
				return nil
			},
		})
	})
	return events, err
}

func (d *DB) ListEventsBetween(start, end time.Time) ([]calendar.Event, error) {
	var events []calendar.Event
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT id, title, start_time, end_time, all_day, location, description,
				meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
				status, attendees_hash
			FROM events
			WHERE start_time >= ? AND start_time < ? AND status != 'cancelled'
			ORDER BY start_time ASC
		`, &sqlitex.ExecOptions{
			Args: []any{start.Format(time.RFC3339), end.Format(time.RFC3339)},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				e, err := scanEvent(stmt)
				if err != nil {
					return err
				}
				events = append(events, e)
				return nil
			},
		})
	})
	return events, err
}

func (d *DB) ListEventsOverlapping(start, end time.Time) ([]calendar.Event, error) {
	var events []calendar.Event
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT id, title, start_time, end_time, all_day, location, description,
				meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
				status, attendees_hash
			FROM events
			WHERE end_time > ? AND start_time < ? AND status != 'cancelled'
			ORDER BY start_time ASC
		`, &sqlitex.ExecOptions{
			Args: []any{start.Format(time.RFC3339), end.Format(time.RFC3339)},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				e, err := scanEvent(stmt)
				if err != nil {
					return err
				}
				events = append(events, e)
				return nil
			},
		})
	})
	return events, err
}

// DeleteStaleSyncGenerationForCalendar removes the calendar's rows that a full
// sync did not refresh, and returns the IDs of the ones that were not already
// cancelled.
//
// Rows whose event ended at or before cutoff are left alone. A full sync only
// asks Google for events that have not ended yet, so its silence about an
// earlier event says nothing about whether that event still exists.
//
// End times are compared as instants, not as strings: rows keep whatever UTC
// offset Google returned, and text order is wrong across offsets.
func (d *DB) DeleteStaleSyncGenerationForCalendar(calendarID string, currentGen int64, cutoff time.Time) ([]string, error) {
	cutoffUTC := cutoff.UTC().Format(time.RFC3339)

	var deleted []string
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT id FROM events
			WHERE calendar_id = ? AND sync_generation < ? AND status != 'cancelled'
				AND datetime(end_time) > datetime(?)
		`, &sqlitex.ExecOptions{
			Args: []any{calendarID, currentGen, cutoffUTC},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				deleted = append(deleted, stmt.ColumnText(0))
				return nil
			},
		})
	})
	if err != nil {
		return nil, err
	}
	err = d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			DELETE FROM events
			WHERE calendar_id = ? AND sync_generation < ?
				AND datetime(end_time) > datetime(?)
		`, &sqlitex.ExecOptions{
			Args: []any{calendarID, currentGen, cutoffUTC},
		})
	})
	return deleted, err
}

func (d *DB) GetSyncToken(calendarID string) (string, error) {
	var token string
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `SELECT token FROM sync_state WHERE calendar_id = ?`, &sqlitex.ExecOptions{
			Args: []any{calendarID},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				token = stmt.ColumnText(0)
				return nil
			},
		})
	})
	return token, err
}

func (d *DB) SetSyncToken(calendarID, token string) error {
	return d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return setSyncToken(conn, calendarID, token)
	})
}

func setSyncToken(conn *sqlite.Conn, calendarID, token string) error {
	return sqlitex.ExecuteTransient(conn, `
		INSERT INTO sync_state (id, calendar_id, token, updated_at) VALUES (NULL, ?, ?, datetime('now'))
		ON CONFLICT(calendar_id) DO UPDATE SET token=excluded.token, updated_at=excluded.updated_at
	`, &sqlitex.ExecOptions{
		Args: []any{calendarID, token},
	})
}

func (d *DB) GetSyncGeneration() (int64, error) {
	var gen int64
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `SELECT COALESCE(MAX(sync_generation), 0) FROM events`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				gen = stmt.ColumnInt64(0)
				return nil
			},
		})
	})
	return gen, err
}

func (d *DB) RecordHookExecution(eventID, hookName, hookType, status, stdout, stderr string, durationMs int64) error {
	return d.recordHookExecution(eventID, "", hookName, hookType, status, stdout, stderr, durationMs)
}

func (d *DB) RecordSyncHookExecution(cycleID, hookName, status, stdout, stderr string, durationMs int64) error {
	return d.recordHookExecution("", cycleID, hookName, "after-sync", status, stdout, stderr, durationMs)
}

func (d *DB) recordHookExecution(eventID, cycleID, hookName, hookType, status, stdout, stderr string, durationMs int64) error {
	return d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
		INSERT INTO hook_executions (event_id, cycle_id, hook_name, hook_type, status, stdout, stderr, duration_ms, executed_at)
		VALUES (NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?, ?, datetime('now'))
	`, &sqlitex.ExecOptions{
			Args: []any{eventID, cycleID, hookName, hookType, status, stdout, stderr, durationMs},
		})
	})
}

func (d *DB) HasHookExecuted(eventID, hookName, hookType string) (bool, error) {
	var exists bool
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT 1 FROM hook_executions
			WHERE event_id = ? AND hook_name = ? AND hook_type = ? AND status = 'success'
			LIMIT 1
		`, &sqlitex.ExecOptions{
			Args: []any{eventID, hookName, hookType},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				exists = true
				return nil
			},
		})
	})
	return exists, err
}

func (d *DB) GetHookExecutions(eventID string) ([]HookExecution, error) {
	var execs []HookExecution
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT id, event_id, cycle_id, hook_name, hook_type, status, stdout, stderr, duration_ms, executed_at
			FROM hook_executions WHERE event_id = ?
			ORDER BY executed_at DESC, id DESC
		`, &sqlitex.ExecOptions{
			Args: []any{eventID},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				execs = append(execs, scanHookExecution(stmt))
				return nil
			},
		})
	})
	return execs, err
}

func (d *DB) ListHookExecutions(hookType string, limit int) ([]HookExecution, error) {
	var execs []HookExecution
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		query := `SELECT id, event_id, cycle_id, hook_name, hook_type, status, stdout, stderr, duration_ms, executed_at
			FROM hook_executions WHERE (? = '' OR hook_type = ?)
			ORDER BY executed_at DESC, id DESC LIMIT ?`
		return sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: []any{hookType, hookType, limit},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				execs = append(execs, scanHookExecution(stmt))
				return nil
			},
		})
	})
	return execs, err
}

func (d *DB) GetHookStats() (success, failed, timeout int, err error) {
	today := time.Now().Format("2006-01-02")
	err = d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT status, COUNT(*) FROM hook_executions
			WHERE executed_at >= ? GROUP BY status
		`, &sqlitex.ExecOptions{
			Args: []any{today},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				s := stmt.ColumnText(0)
				c := stmt.ColumnInt(1)
				switch s {
				case "success":
					success = c
				case "failed":
					failed = c
				case "timeout":
					timeout = c
				}
				return nil
			},
		})
	})
	return
}

func (d *DB) PruneOldExecutions(retentionDays int) error {
	return d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			DELETE FROM hook_executions WHERE executed_at < datetime('now', ?)
		`, &sqlitex.ExecOptions{
			Args: []any{fmt.Sprintf("-%d days", retentionDays)},
		})
	})
}

func (d *DB) GetAdjacentEvents(eventID string, eventStart, eventEnd time.Time) (prev, next *calendar.Event, err error) {
	err = d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		if err := sqlitex.ExecuteTransient(conn, `
			SELECT id, title, start_time, end_time, all_day, location, description,
				meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
				status, attendees_hash
			FROM events
			WHERE end_time <= ? AND id != ? AND status != 'cancelled'
			ORDER BY end_time DESC LIMIT 1
		`, &sqlitex.ExecOptions{
			Args: []any{eventStart.Format(time.RFC3339), eventID},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				e, err := scanEvent(stmt)
				if err != nil {
					return err
				}
				prev = &e
				return nil
			},
		}); err != nil {
			return err
		}

		return sqlitex.ExecuteTransient(conn, `
			SELECT id, title, start_time, end_time, all_day, location, description,
				meeting_link, meeting_provider, attendees_json, organizer, calendar_id,
				status, attendees_hash
			FROM events
			WHERE start_time >= ? AND id != ? AND status != 'cancelled'
			ORDER BY start_time ASC LIMIT 1
		`, &sqlitex.ExecOptions{
			Args: []any{eventEnd.Format(time.RFC3339), eventID},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				e, err := scanEvent(stmt)
				if err != nil {
					return err
				}
				next = &e
				return nil
			},
		})
	})
	if err != nil {
		return nil, nil, err
	}

	return prev, next, nil
}

func (d *DB) EventCount() (int, error) {
	var count int
	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().Add(24 * time.Hour).Format("2006-01-02")
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `
			SELECT COUNT(*) FROM events WHERE start_time >= ? AND start_time < ? AND status != 'cancelled'
		`, &sqlitex.ExecOptions{
			Args: []any{today, tomorrow},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				count = stmt.ColumnInt(0)
				return nil
			},
		})
	})
	return count, err
}

func (d *DB) IntegrityCheck() error {
	var result string
	err := d.withConn(context.Background(), func(conn *sqlite.Conn) error {
		return sqlitex.ExecuteTransient(conn, `PRAGMA integrity_check`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				result = stmt.ColumnText(0)
				return nil
			},
		})
	})
	if err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("integrity check failed: %s", result)
	}
	return nil
}

type HookExecution struct {
	ID         int64  `json:"id"`
	EventID    string `json:"event_id,omitempty"`
	CycleID    string `json:"cycle_id,omitempty"`
	HookName   string `json:"hook_name"`
	HookType   string `json:"hook_type"`
	Status     string `json:"status"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"duration_ms"`
	ExecutedAt string `json:"executed_at"`
}

func scanHookExecution(stmt *sqlite.Stmt) HookExecution {
	return HookExecution{
		ID:         stmt.ColumnInt64(0),
		EventID:    stmt.ColumnText(1),
		CycleID:    stmt.ColumnText(2),
		HookName:   stmt.ColumnText(3),
		HookType:   stmt.ColumnText(4),
		Status:     stmt.ColumnText(5),
		Stdout:     stmt.ColumnText(6),
		Stderr:     stmt.ColumnText(7),
		DurationMs: stmt.ColumnInt64(8),
		ExecutedAt: normalizeSQLiteTime(stmt.ColumnText(9)),
	}
}

func normalizeSQLiteTime(value string) string {
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UTC().Format(time.RFC3339)
		}
	}
	return value
}

func scanEvent(stmt *sqlite.Stmt) (calendar.Event, error) {
	startStr := stmt.ColumnText(2)
	endStr := stmt.ColumnText(3)
	allDay := stmt.ColumnInt(4) == 1
	start, err := time.Parse(time.RFC3339, startStr)
	if err != nil {
		return calendar.Event{}, fmt.Errorf("parsing start time: %w", err)
	}
	end, err := time.Parse(time.RFC3339, endStr)
	if err != nil {
		return calendar.Event{}, fmt.Errorf("parsing end time: %w", err)
	}

	return calendar.Event{
		ID:              stmt.ColumnText(0),
		Title:           stmt.ColumnText(1),
		Start:           start,
		End:             end,
		AllDay:          allDay,
		Location:        stmt.ColumnText(5),
		Description:     stmt.ColumnText(6),
		MeetingLink:     stmt.ColumnText(7),
		MeetingProvider: stmt.ColumnText(8),
		Attendees:       parseAttendees(stmt.ColumnText(9)),
		Organizer:       stmt.ColumnText(10),
		Calendar:        stmt.ColumnText(11),
		Status:          stmt.ColumnText(12),
		AttendeesHash:   stmt.ColumnText(13),
	}, nil
}

func attendeesHash(attendees []calendar.Attendee) string {
	h := sha256.New()
	for _, a := range attendees {
		fmt.Fprintf(h, "%s:%s:%s,", a.Email, a.Name, a.Response)
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

func attendeesJSON(attendees []calendar.Attendee) string {
	if len(attendees) == 0 {
		return "[]"
	}
	var parts []string
	for _, a := range attendees {
		parts = append(parts, fmt.Sprintf(`{"email":%q,"name":%q,"response":%q}`, a.Email, a.Name, a.Response))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func parseAttendees(jsonStr string) []calendar.Attendee {
	if jsonStr == "" || jsonStr == "[]" {
		return nil
	}
	var attendees []calendar.Attendee
	i := 0
	for i < len(jsonStr) {
		emailStart := strings.Index(jsonStr[i:], `"email":"`)
		if emailStart == -1 {
			break
		}
		emailStart += i + 9
		emailEnd := strings.Index(jsonStr[emailStart:], `"`)
		email := jsonStr[emailStart : emailStart+emailEnd]

		nameStart := strings.Index(jsonStr[emailStart:], `"name":"`)
		name := ""
		if nameStart != -1 {
			nameStart += emailStart + 8
			nameEnd := strings.Index(jsonStr[nameStart:], `"`)
			name = jsonStr[nameStart : nameStart+nameEnd]
		}

		respStart := strings.Index(jsonStr[emailStart:], `"response":"`)
		resp := ""
		if respStart != -1 {
			respStart += emailStart + 12
			respEnd := strings.Index(jsonStr[respStart:], `"`)
			resp = jsonStr[respStart : respStart+respEnd]
		}

		attendees = append(attendees, calendar.Attendee{Email: email, Name: name, Response: resp})
		nextObj := strings.Index(jsonStr[emailStart:], "}")
		if nextObj == -1 {
			break
		}
		i = emailStart + nextObj + 1
	}
	return attendees
}

func (tx *Tx) UpsertEvent(e calendar.Event, syncGen int64) error {
	return upsertEvent(tx.conn, e, syncGen)
}

func (tx *Tx) SetSyncToken(calendarID, token string) error {
	return setSyncToken(tx.conn, calendarID, token)
}

func (d *DB) WithTransaction(ctx context.Context, fn func(tx *Tx) error) (err error) {
	conn, err := d.pool.Take(ctx)
	if err != nil {
		return fmt.Errorf("take transaction connection: %w", err)
	}
	defer d.pool.Put(conn)

	endTx, err := sqlitex.ImmediateTransaction(conn)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer endTx(&err)

	err = fn(&Tx{conn: conn})
	return err
}
