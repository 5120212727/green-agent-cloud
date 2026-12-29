-- The original Go string field stored absent reasons as empty strings.
UPDATE approval_requests SET resolution_reason = NULL
WHERE status = 'pending' AND resolution_reason = '';

-- Non-null steps identify execution instances within the run.
ALTER TABLE approval_requests
    ADD CONSTRAINT approval_run_step_fk FOREIGN KEY (run_id, step_id)
        REFERENCES run_steps(run_id, step_id),
    DROP CONSTRAINT approval_resolution_consistent,
    ADD CONSTRAINT approval_resolution_consistent CHECK (
        (status = 'pending' AND resolved_at IS NULL AND resolved_by IS NULL AND resolution_reason IS NULL)
        OR (status <> 'pending' AND resolved_at IS NOT NULL AND resolved_at >= requested_at
            AND (status IN ('expired', 'cancelled') OR resolved_by IS NOT NULL))
    ),
    ADD CONSTRAINT approval_actor_valid CHECK (resolved_by <> '00000000-0000-0000-0000-000000000000');
