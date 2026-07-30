package calendar

type SyncCounts struct {
	Fetched  int `json:"fetched"`
	Added    int `json:"added"`
	Modified int `json:"modified"`
	Deleted  int `json:"deleted"`
}

type SyncCalendarResult struct {
	CalendarID string `json:"calendar_id"`
	Outcome    string `json:"outcome"`
	Mode       string `json:"mode,omitempty"`
	SyncCounts
	Error string `json:"error,omitempty"`
}

type SyncError struct {
	Stage      string `json:"stage"`
	CalendarID string `json:"calendar_id,omitempty"`
	Message    string `json:"message"`
}

type SyncHookPayload struct {
	SchemaVersion int                  `json:"schema_version"`
	HookType      string               `json:"hook_type"`
	CycleID       string               `json:"cycle_id"`
	Trigger       string               `json:"trigger"`
	StartedAt     string               `json:"started_at"`
	CompletedAt   string               `json:"completed_at"`
	DurationMs    int64                `json:"duration_ms"`
	Outcome       string               `json:"outcome"`
	Totals        SyncCounts           `json:"totals"`
	Calendars     []SyncCalendarResult `json:"calendars"`
	Errors        []SyncError          `json:"errors"`
}

func CountDiffs(diffs []DiffResult) SyncCounts {
	var counts SyncCounts
	for _, diff := range diffs {
		switch diff.Type {
		case DiffAdded:
			counts.Added++
		case DiffModified:
			counts.Modified++
		case DiffDeleted:
			counts.Deleted++
		}
	}
	return counts
}

func AddSyncCounts(a, b SyncCounts) SyncCounts {
	return SyncCounts{
		Fetched:  a.Fetched + b.Fetched,
		Added:    a.Added + b.Added,
		Modified: a.Modified + b.Modified,
		Deleted:  a.Deleted + b.Deleted,
	}
}
