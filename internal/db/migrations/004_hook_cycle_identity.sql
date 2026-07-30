ALTER TABLE hook_executions RENAME TO hook_executions_old;

CREATE TABLE hook_executions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id TEXT,
    cycle_id TEXT,
    hook_name TEXT NOT NULL,
    hook_type TEXT NOT NULL,
    status TEXT NOT NULL,
    stdout TEXT NOT NULL DEFAULT '',
    stderr TEXT NOT NULL DEFAULT '',
    duration_ms INTEGER NOT NULL DEFAULT 0,
    executed_at TEXT NOT NULL DEFAULT (datetime('now')),
    CHECK (
        (event_id IS NOT NULL AND length(event_id) > 0 AND cycle_id IS NULL) OR
        (cycle_id IS NOT NULL AND length(cycle_id) > 0 AND event_id IS NULL)
    )
);

INSERT INTO hook_executions (
    id, event_id, cycle_id, hook_name, hook_type, status, stdout, stderr, duration_ms, executed_at
)
SELECT id, event_id, NULL, hook_name, hook_type, status, stdout, stderr, duration_ms, executed_at
FROM hook_executions_old;

DROP TABLE hook_executions_old;

CREATE INDEX idx_hook_exec_event ON hook_executions(event_id);
CREATE INDEX idx_hook_exec_cycle ON hook_executions(cycle_id);
CREATE INDEX idx_hook_exec_dedup ON hook_executions(event_id, hook_name, hook_type);
CREATE INDEX idx_hook_exec_history ON hook_executions(executed_at DESC, id DESC);
