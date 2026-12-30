ALTER TABLE projects ADD COLUMN creation_key text, ADD COLUMN creation_hash text,
    ADD CONSTRAINT projects_owner_creation_key UNIQUE (owner_id, creation_key);
