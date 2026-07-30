package cli

import (
	"fmt"
	"os"

	"github.com/andrew8088/calvin/internal/config"
	"github.com/andrew8088/calvin/internal/db"
	"github.com/andrew8088/calvin/internal/hooks"
	"github.com/spf13/cobra"
)

var hooksHistoryType string
var hooksHistoryLimit int

var hooksHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "List recorded hook executions",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runHooksHistory()
	},
}

func init() {
	hooksHistoryCmd.Flags().StringVar(&hooksHistoryType, "type", "", "Filter by hook type")
	hooksHistoryCmd.Flags().IntVar(&hooksHistoryLimit, "limit", 20, "Maximum executions to return")
}

func runHooksHistory() error {
	if hooksHistoryLimit <= 0 {
		return newExitError(2, "hooks history", "invalid_limit", "--limit must be positive", nil, nil)
	}
	if hooksHistoryType != "" && !hooks.IsValidType(hooksHistoryType) {
		return newExitError(2, "hooks history", "invalid_hook_type", fmt.Sprintf("invalid hook type: %s", hooksHistoryType), map[string]any{"valid_types": hooks.ValidTypes}, nil)
	}
	if _, err := os.Stat(config.DBPath()); os.IsNotExist(err) {
		return renderHookHistory(nil)
	}
	database, err := db.Open(config.DBPath(), false)
	if err != nil {
		return err
	}
	defer database.Close()
	executions, err := database.ListHookExecutions(hooksHistoryType, hooksHistoryLimit)
	if err != nil {
		return err
	}
	return renderHookHistory(executions)
}

func renderHookHistory(executions []db.HookExecution) error {
	if executions == nil {
		executions = []db.HookExecution{}
	}
	if wantsJSON() {
		return writeCommandJSON("hooks history", map[string]any{"executions": executions})
	}
	if len(executions) == 0 {
		fmt.Println("  No hook executions recorded.")
		return nil
	}
	for _, execution := range executions {
		identity := execution.EventID
		identityLabel := "event"
		if execution.CycleID != "" {
			identity = execution.CycleID
			identityLabel = "cycle"
		}
		fmt.Printf("  %s/%s  %s  %dms  %s=%s  %s\n", execution.HookType, execution.HookName, execution.Status, execution.DurationMs, identityLabel, identity, execution.ExecutedAt)
		if execution.Stdout != "" {
			fmt.Printf("      stdout: %s\n", truncate(execution.Stdout, 200))
		}
		if execution.Stderr != "" && execution.Status != "success" {
			fmt.Printf("      stderr: %s\n", truncate(execution.Stderr, 200))
		}
	}
	return nil
}
