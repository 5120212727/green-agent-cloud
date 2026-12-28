CREATE TABLE users (
    id uuid PRIMARY KEY, username text NOT NULL, email text NOT NULL UNIQUE,
    password_hash text NOT NULL, created_at timestamptz NOT NULL
);
CREATE TABLE sessions (
    token_hash text PRIMARY KEY, user_id uuid NOT NULL REFERENCES users(id),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_expiry ON sessions(expires_at);
CREATE TABLE projects (
    id uuid PRIMARY KEY, owner_id uuid NOT NULL REFERENCES users(id),
    name text NOT NULL, repository_url text NOT NULL, default_branch text NOT NULL,
    created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL,
    deleted_at timestamptz, UNIQUE(id, owner_id)
);
CREATE INDEX projects_by_owner ON projects(owner_id, created_at);
ALTER TABLE tasks ADD COLUMN project_id uuid, ADD COLUMN creator_id uuid,
    ADD COLUMN title text NOT NULL DEFAULT '', ADD COLUMN branch text NOT NULL DEFAULT '',
    ADD COLUMN status text NOT NULL DEFAULT 'pending', ADD COLUMN idempotency_key text,
    ADD FOREIGN KEY (project_id, creator_id) REFERENCES projects(id, owner_id),
    ADD UNIQUE (project_id, idempotency_key);
-- Pre-auth tasks have no trustworthy owner. Keep them inaccessible and require
-- both references on every new record. Never assign them to the first signup.
ALTER TABLE tasks ADD CONSTRAINT tasks_owner_required
    CHECK (project_id IS NOT NULL AND creator_id IS NOT NULL) NOT VALID;
CREATE INDEX tasks_by_project ON tasks(project_id, created_at);
ALTER TABLE runs ALTER COLUMN task_id SET NOT NULL,
    ADD FOREIGN KEY (task_id) REFERENCES tasks(id);
ALTER TABLE run_events ADD FOREIGN KEY (run_id) REFERENCES runs(id),
    ADD UNIQUE(run_id, sequence);
