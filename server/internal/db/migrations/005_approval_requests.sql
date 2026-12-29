-- Approval requests pause high-risk tool calls until a user resolves them.
CREATE TABLE IF NOT EXISTS approval_requests (
    id uuid PRIMARY KEY,
    run_id uuid NOT NULL REFERENCES runs(id),
    step_id text,
    tool_call_id text NOT NULL,
    tool_name text NOT NULL,
    arguments jsonb NOT NULL DEFAULT '{}'::jsonb,
    risk_level text NOT NULL,
    status text NOT NULL DEFAULT 'pending',
    requested_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz,
    resolved_by uuid REFERENCES users(id),
    resolution_reason text,
    CONSTRAINT approval_status_valid CHECK (status IN ('pending','approved','rejected','expired','cancelled')),
    CONSTRAINT approval_risk_valid CHECK (risk_level IN ('low','medium','high','critical')),
    CONSTRAINT approval_resolution_consistent CHECK (
        (status = 'pending' AND resolved_at IS NULL AND resolved_by IS NULL)
        OR status <> 'pending'
    ),
    UNIQUE(run_id, tool_call_id)
);
CREATE INDEX IF NOT EXISTS approvals_by_run ON approval_requests(run_id, requested_at);
CREATE INDEX IF NOT EXISTS approvals_pending ON approval_requests(status, requested_at) WHERE status = 'pending';
