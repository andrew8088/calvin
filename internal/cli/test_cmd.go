package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/andrew8088/calvin/internal/auth"
	"github.com/andrew8088/calvin/internal/calendar"
	"github.com/andrew8088/calvin/internal/config"
	"github.com/andrew8088/calvin/internal/db"
	"github.com/andrew8088/calvin/internal/hooks"
	"github.com/spf13/cobra"
)

var testEventID string
var testHookType string

var testCmd = &cobra.Command{
	Use:     "test <hook-name>",
	Short:   "Test a hook with real or mock event data",
	Args:    cobra.ExactArgs(1),
	Example: "  calvin test example-notify\n  calvin test my-hook --event abc123",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runTest(args[0])
	},
}

func init() {
	testCmd.Flags().StringVar(&testEventID, "event", "", "Use a specific event ID from cache")
	testCmd.Flags().StringVar(&testHookType, "type", "", "Hook type when names are ambiguous")
}

func runTest(hookName string) error {
	hook, err := findHook(hookName, testHookType)
	if err != nil {
		return err
	}
	hookType := hook.Type
	if hookType == "after-sync" && testEventID != "" {
		return newExitError(2, "test", "invalid_flag", "--event cannot be used with after-sync hooks", nil, nil)
	}

	payload, payloadSource, err := buildTestPayload(hookType)
	if err != nil {
		return err
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	if !wantsJSON() {
		fmt.Println()
		fmt.Printf("  %s Testing %s/%s\n", bold("▶"), hookType, hookName)
		fmt.Println()
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	subjectID := "test-event"
	if hookType == "after-sync" {
		subjectID = mockSyncCycleID
	}
	result := hooks.RunTest(context.Background(), cfg, hook, subjectID, payloadBytes)

	details := map[string]any{
		"hook_name":      hookName,
		"hook_type":      hookType,
		"payload_source": payloadSource,
		"stdout":         result.Stdout,
		"stderr":         result.Stderr,
		"status":         result.Status,
		"duration_ms":    result.DurationMs,
		"exit_code":      result.ExitCode,
		"success":        result.Status == "success",
	}
	if eventPayload, ok := payload.(calendar.HookPayload); ok {
		details["event_title"] = eventPayload.Title
	}
	if !wantsJSON() {
		printTestOutput(result)
	}
	if result.Status != "success" {
		code := "hook_failed"
		if result.Status == "timeout" {
			code = "hook_timeout"
		}
		return newExitError(1, "test", code, fmt.Sprintf("hook %s %s", hookName, result.Status), details, result.Err)
	}

	if wantsJSON() {
		return writeCommandJSON("test", details)
	}

	fmt.Printf("  %s Hook passed (exit 0)\n", symPass())
	fmt.Println()

	return nil
}

func printTestOutput(result hooks.Result) {
	if result.Stdout != "" {
		fmt.Printf("  %s\n", bold("stdout"))
		fmt.Printf("  %s\n", result.Stdout)
	}
	if result.Stderr != "" {
		fmt.Fprintf(os.Stderr, "  %s\n", bold("stderr"))
		fmt.Fprintf(os.Stderr, "  %s\n", red(result.Stderr))
	}
}

func findHook(name, hookType string) (hooks.Hook, error) {
	if hookType != "" && !hooks.IsValidType(hookType) {
		return hooks.Hook{}, newExitError(2, "test", "invalid_hook_type", fmt.Sprintf("invalid hook type: %s", hookType), map[string]any{"valid_types": hooks.ValidTypes}, nil)
	}
	allHooks := make(map[string][]hooks.Hook)
	if hookType != "" {
		hookList, err := hooks.DiscoverType(hookType)
		if err != nil {
			return hooks.Hook{}, err
		}
		allHooks[hookType] = hookList
	} else {
		var err error
		allHooks, err = hooks.Discover()
		if err != nil {
			return hooks.Hook{}, err
		}
	}

	var matches []hooks.Hook
	for _, candidateType := range hooks.ValidTypes {
		if hookType != "" && hookType != candidateType {
			continue
		}
		for _, h := range allHooks[candidateType] {
			if h.Name == name {
				matches = append(matches, h)
			}
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		types := make([]string, 0, len(matches))
		for _, match := range matches {
			types = append(types, match.Type)
		}
		return hooks.Hook{}, newExitError(2, "test", "ambiguous_hook", fmt.Sprintf("hook name %q exists in multiple types", name), map[string]any{"matches": types}, nil)
	}

	for _, candidateType := range hooks.ValidTypes {
		if hookType != "" && hookType != candidateType {
			continue
		}
		path := filepath.Join(config.HooksDir(), candidateType, name)
		if _, err := os.Stat(path); err == nil {
			errMsg(
				fmt.Sprintf("Hook found but not executable: %s", name),
				path,
				fmt.Sprintf("chmod +x %s", path),
			)
			return hooks.Hook{}, fmt.Errorf("hook not executable")
		}
	}

	errMsg(
		fmt.Sprintf("Hook not found: %s", name),
		"No hook with that name exists in any hook directory.",
		"calvin hooks list",
	)
	return hooks.Hook{}, fmt.Errorf("hook not found: %s", name)
}

func buildTestPayload(hookType string) (any, string, error) {
	if hookType == "after-sync" {
		return mockSyncPayload(), "mock", nil
	}
	if testEventID != "" {
		payload, err := payloadFromDB(testEventID, hookType)
		return payload, "cache", err
	}

	if auth.HasToken() {
		payload, err := payloadFromCalendar(hookType)
		if err == nil {
			return payload, "calendar", nil
		}
	}

	return mockPayload(hookType), "mock", nil
}

const mockSyncCycleID = "00000000000000000000000000000001"

func mockSyncPayload() calendar.SyncHookPayload {
	started := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
	return buildSyncHookPayload(mockSyncCycleID, "manual", started, started.Add(1250*time.Millisecond), 1, []calendar.SyncCalendarResult{{
		CalendarID: "primary",
		Outcome:    "success",
		Mode:       "full",
		SyncCounts: calendar.SyncCounts{Fetched: 4, Added: 1, Modified: 1, Deleted: 1},
	}}, nil)
}

func payloadFromDB(eventID, hookType string) (calendar.HookPayload, error) {
	dbPath := config.DBPath()
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		errMsg(
			"No cached events",
			"Calvin hasn't synced yet.",
			"calvin start",
		)
		return calendar.HookPayload{}, fmt.Errorf("no database")
	}

	database, err := db.Open(dbPath, true)
	if err != nil {
		return calendar.HookPayload{}, err
	}
	defer database.Close()

	event, err := database.GetEvent(eventID)
	if err != nil {
		return calendar.HookPayload{}, err
	}
	if event == nil {
		errMsg(
			fmt.Sprintf("Event %s not found", eventID),
			"That event ID isn't in Calvin's cache.",
			"calvin events",
		)
		return calendar.HookPayload{}, fmt.Errorf("event not found")
	}

	return calendar.EventToPayload(*event, hookType, nil, nil), nil
}

func payloadFromCalendar(hookType string) (calendar.HookPayload, error) {
	cfg, err := config.Load()
	if err != nil {
		return calendar.HookPayload{}, err
	}

	ts, err := auth.TokenSource(cfg)
	if err != nil {
		return calendar.HookPayload{}, err
	}

	syncer := calendar.NewSyncer(ts)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	event, err := syncer.FetchNextEvent(ctx, "primary")
	if err != nil {
		return calendar.HookPayload{}, err
	}
	if event == nil {
		return calendar.HookPayload{}, fmt.Errorf("no upcoming events")
	}

	if !wantsJSON() {
		fmt.Printf("  %s Using real event from your calendar\n", dim("ℹ"))
	}
	return calendar.EventToPayload(*event, hookType, nil, nil), nil
}

func mockPayload(hookType string) calendar.HookPayload {
	if !wantsJSON() {
		fmt.Printf("  %s Using mock event data\n", dim("ℹ"))
	}
	now := time.Now()
	start := now.Add(5 * time.Minute)
	end := start.Add(30 * time.Minute)
	link := "https://meet.google.com/abc-defg-hij"
	return calendar.HookPayload{
		SchemaVersion:   1,
		ID:              "mock-event-001",
		Title:           "Weekly Team Standup",
		Start:           start.Format(time.RFC3339),
		End:             end.Format(time.RFC3339),
		Location:        "",
		Description:     "Weekly sync with the team",
		MeetingLink:     &link,
		MeetingProvider: "google_meet",
		Attendees: []calendar.Attendee{
			{Email: "you@example.com", Name: "You", Response: "accepted"},
			{Email: "teammate@example.com", Name: "Teammate", Response: "accepted"},
		},
		Organizer: "you@example.com",
		Calendar:  "primary",
		Status:    "confirmed",
		HookType:  hookType,
	}
}
