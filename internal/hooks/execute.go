package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/andrew8088/calvin/internal/calendar"
	"github.com/andrew8088/calvin/internal/config"
	"github.com/andrew8088/calvin/internal/db"
	"github.com/andrew8088/calvin/internal/logging"
)

type Executor struct {
	cfg       *config.Config
	database  *db.DB
	semaphore chan struct{}
	dbmu      sync.Mutex
}

func NewExecutor(cfg *config.Config, database *db.DB) *Executor {
	return &Executor{
		cfg:       cfg,
		database:  database,
		semaphore: make(chan struct{}, cfg.MaxConcurrentHooks),
	}
}

type Result struct {
	HookName   string
	HookType   string
	EventID    string
	CycleID    string
	Status     string
	Stdout     string
	Stderr     string
	DurationMs int64
	ExitCode   int
	Err        error
}

type executionSubject struct {
	eventID string
	cycleID string
	fileEnv string
}

func (e *Executor) FireHooks(ctx context.Context, event calendar.Event, hookType string, hooks []Hook, prev, next *calendar.Event) []Result {
	payload := calendar.EventToPayload(event, hookType, prev, next)
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		log := logging.Get()
		log.Error("hooks", fmt.Sprintf("failed to marshal hook payload: %v", err))
		return nil
	}

	var wg sync.WaitGroup
	results := make([]Result, len(hooks))

	for i, hook := range hooks {
		wg.Add(1)
		go func(idx int, h Hook) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					log := logging.Get()
					log.Error("hooks", fmt.Sprintf("panic in hook %s: %v", h.Name, r))
					results[idx] = Result{
						HookName: h.Name,
						HookType: hookType,
						EventID:  event.ID,
						Status:   "failed",
						Stderr:   fmt.Sprintf("panic: %v", r),
					}
				}
			}()
			results[idx] = e.executeOne(ctx, h, hookType, executionSubject{eventID: event.ID, fileEnv: "CALVIN_EVENT_FILE"}, payloadBytes, true)
		}(i, hook)
	}

	wg.Wait()
	return results
}

func (e *Executor) FireSyncHooks(ctx context.Context, payload calendar.SyncHookPayload, hookList []Hook) []Result {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		logging.Get().Error("hooks", fmt.Sprintf("failed to marshal after-sync payload: %v", err))
		return nil
	}

	var wg sync.WaitGroup
	results := make([]Result, len(hookList))
	for i, hook := range hookList {
		wg.Add(1)
		go func(idx int, h Hook) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					logging.Get().Error("hooks", fmt.Sprintf("panic in hook %s: %v", h.Name, r))
					results[idx] = Result{
						HookName: h.Name,
						HookType: "after-sync",
						CycleID:  payload.CycleID,
						Status:   "failed",
						Stderr:   fmt.Sprintf("panic: %v", r),
						ExitCode: -1,
					}
				}
			}()
			results[idx] = e.executeOne(ctx, h, "after-sync", executionSubject{cycleID: payload.CycleID, fileEnv: "CALVIN_SYNC_FILE"}, payloadBytes, true)
		}(i, hook)
	}
	wg.Wait()
	return results
}

func (e *Executor) executeOne(ctx context.Context, hook Hook, hookType string, subject executionSubject, payload []byte, persist bool) Result {
	log := logging.Get()

	contextFile := ""
	cleanup := func() {}
	if path, done, err := WriteEventContextFile(payload); err != nil {
		log.Warn("hooks", fmt.Sprintf("failed to create event context file for %s: %v", hook.Name, err))
	} else {
		contextFile = path
		cleanup = done
	}
	defer cleanup()

	select {
	case e.semaphore <- struct{}{}:
		defer func() { <-e.semaphore }()
	case <-ctx.Done():
		log.Warn("hooks", fmt.Sprintf("hook canceled while waiting to run: %s", hook.Name))
		return Result{
			HookName: hook.Name,
			HookType: hookType,
			EventID:  subject.eventID,
			CycleID:  subject.cycleID,
			Status:   "skipped",
			Stderr:   ctx.Err().Error(),
			ExitCode: -1,
		}
	}

	if persist && subject.eventID != "" {
		e.dbmu.Lock()
		executed, err := e.database.HasHookExecuted(subject.eventID, hook.Name, hookType)
		e.dbmu.Unlock()
		if err != nil {
			log.Error("hooks", fmt.Sprintf("dedup check failed for %s: %v", hook.Name, err))
		}
		if executed {
			return Result{
				HookName: hook.Name,
				HookType: hookType,
				EventID:  subject.eventID,
				Status:   "skipped",
				Stderr:   "already executed",
			}
		}
	}

	timeout := time.Duration(e.cfg.HookTimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, hook.Path)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Dir = config.ConfigDir()
	cmd.Env = buildEnv(subject, hookType, contextFile)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 3 * time.Second

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &stdoutBuf, max: e.cfg.HookOutputMaxBytes}
	cmd.Stderr = &limitedWriter{buf: &stderrBuf, max: e.cfg.HookOutputMaxBytes}

	start := time.Now()
	err := cmd.Run()
	duration := time.Since(start)
	durationMs := duration.Milliseconds()

	result := Result{
		HookName:   hook.Name,
		HookType:   hookType,
		EventID:    subject.eventID,
		CycleID:    subject.cycleID,
		DurationMs: durationMs,
		ExitCode:   -1,
	}

	stdout := stdoutBuf.String()
	stderr := stderrBuf.String()
	stdout = markTruncated(stdout, e.cfg.HookOutputMaxBytes)
	stderr = markTruncated(stderr, e.cfg.HookOutputMaxBytes)
	result.Stdout = stdout
	result.Stderr = stderr

	if ctx.Err() != nil {
		result.Status = "timeout"
		result.Err = fmt.Errorf("hook timed out after %s", timeout)
		if persist {
			log.HookEvent(logging.LevelWarn, hook.Name, hookType, subjectIdentity(subject), "timeout",
				fmt.Sprintf("Hook timed out after %dms", durationMs), durationMs)
		}
	} else if err != nil {
		result.Status = "failed"
		result.Err = err
		result.ExitCode = -1
		if exitErr, ok := err.(*exec.ExitError); ok {
			result.ExitCode = exitErr.ExitCode()
		}
		if persist {
			log.HookEvent(logging.LevelError, hook.Name, hookType, subjectIdentity(subject), "failed",
				fmt.Sprintf("Hook failed: %v", err), durationMs)
		}
	} else {
		result.Status = "success"
		result.ExitCode = 0
		if persist {
			log.HookEvent(logging.LevelInfo, hook.Name, hookType, subjectIdentity(subject), "success",
				fmt.Sprintf("Hook completed in %dms", durationMs), durationMs)
		}
	}

	if persist {
		e.dbmu.Lock()
		var dbErr error
		if subject.cycleID != "" {
			dbErr = e.database.RecordSyncHookExecution(subject.cycleID, hook.Name, result.Status, result.Stdout, result.Stderr, durationMs)
		} else {
			dbErr = e.database.RecordHookExecution(subject.eventID, hook.Name, hookType, result.Status, result.Stdout, result.Stderr, durationMs)
		}
		e.dbmu.Unlock()
		if dbErr != nil {
			log.Error("hooks", fmt.Sprintf("failed to record hook execution: %v", dbErr))
		}
	}

	return result
}

func markTruncated(output string, limit int) string {
	if len(output) < limit {
		return output
	}
	const marker = "[truncated]"
	if limit <= len(marker) {
		return marker[:limit]
	}
	return output[:limit-len(marker)] + marker
}

func subjectIdentity(subject executionSubject) string {
	if subject.cycleID != "" {
		return subject.cycleID
	}
	return subject.eventID
}

func buildEnv(subject executionSubject, hookType, contextFile string) []string {
	env := os.Environ()
	env = append(env,
		"CALVIN_HOOK_TYPE="+hookType,
		"CALVIN_CONFIG_DIR="+config.ConfigDir(),
		"CALVIN_DATA_DIR="+config.DataDir(),
	)
	if subject.eventID != "" {
		env = append(env, "CALVIN_EVENT_ID="+subject.eventID)
	}
	if subject.cycleID != "" {
		env = append(env, "CALVIN_CYCLE_ID="+subject.cycleID)
	}
	if contextFile != "" {
		env = append(env, subject.fileEnv+"="+contextFile)
	}

	hasPath := false
	for i, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			hasPath = true
			path := strings.TrimPrefix(e, "PATH=")
			if !strings.Contains(path, "/usr/local/bin") {
				path = "/usr/local/bin:" + path
			}
			if !strings.Contains(path, "/opt/homebrew/bin") {
				path = "/opt/homebrew/bin:" + path
			}
			env[i] = "PATH=" + path
			break
		}
	}
	if !hasPath {
		env = append(env, "PATH=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin")
	}

	return env
}

type limitedWriter struct {
	buf     *bytes.Buffer
	max     int
	written int
}

func (w *limitedWriter) Write(p []byte) (n int, err error) {
	remaining := w.max - w.written
	if remaining <= 0 {
		return len(p), nil
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	n, err = w.buf.Write(p)
	w.written += n
	return len(p), err
}

func RunTest(ctx context.Context, cfg *config.Config, hook Hook, subjectID string, payload []byte) Result {
	subject := executionSubject{eventID: subjectID, fileEnv: "CALVIN_EVENT_FILE"}
	if hook.Type == "after-sync" {
		subject = executionSubject{cycleID: subjectID, fileEnv: "CALVIN_SYNC_FILE"}
	}
	executor := NewExecutor(cfg, nil)
	return executor.executeOne(ctx, hook, hook.Type, subject, payload, false)
}
