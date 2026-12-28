ALTER TABLE tasks ADD COLUMN attempt_count integer NOT NULL DEFAULT 1;
ALTER TABLE runs ADD COLUMN attempt_count integer NOT NULL DEFAULT 1,
  ADD COLUMN worker_id text, ADD COLUMN lease_until timestamptz,
  ADD COLUMN cancel_requested boolean NOT NULL DEFAULT false,
  ADD CONSTRAINT lease_pair CHECK ((worker_id IS NULL) = (lease_until IS NULL));
CREATE INDEX runs_expiring ON runs(lease_until) WHERE lease_until IS NOT NULL;

-- A committed run is publishable even if the API or broker is down.
CREATE TABLE run_outbox (
  run_id uuid NOT NULL REFERENCES runs(id),
  dead boolean NOT NULL DEFAULT false,
  available_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(run_id, dead)
);
CREATE INDEX outbox_due ON run_outbox(available_at);
CREATE TABLE run_steps (
  run_id uuid NOT NULL REFERENCES runs(id), step_id text NOT NULL,
  status text NOT NULL, started_at timestamptz NOT NULL, finished_at timestamptz,
  PRIMARY KEY(run_id,step_id)
);

-- Keep cancellation independent of run row locks held by event writers.
-- A foreign key on run_id would take a conflicting key-share lock here.
CREATE TABLE run_cancellations (
  run_id uuid PRIMARY KEY, requested_at timestamptz NOT NULL DEFAULT now()
);
