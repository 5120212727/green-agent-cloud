-- Compatible with the original GORM schema. Existing data stays in place.
CREATE TABLE IF NOT EXISTS tasks (
    id uuid PRIMARY KEY, workspace text NOT NULL, prompt text NOT NULL,
    model text, max_steps bigint, created_at timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
    id uuid PRIMARY KEY, task_id uuid NOT NULL, status text NOT NULL,
    workspace text, prompt text, model text, max_steps bigint,
    created_at timestamptz NOT NULL, started_at timestamptz,
    finished_at timestamptz, error text
);
CREATE TABLE IF NOT EXISTS run_events (
    id uuid PRIMARY KEY, run_id uuid NOT NULL, sequence bigint NOT NULL,
    event_type text NOT NULL, step_id text, payload jsonb, created_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_runs_task_id ON runs(task_id);
CREATE INDEX IF NOT EXISTS idx_runs_status ON runs(status);
