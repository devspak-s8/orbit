-- +goose Up
-- File Studio (orbit.files): uploads and attachments. Content-addressed on
-- disk (sha256-keyed under ORBIT_DATA_DIR); owner_type/owner_id link files
-- to tasks, records, or pages across modules without cross-module FKs.

CREATE TABLE files (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID        NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name         TEXT        NOT NULL,
    mime         TEXT        NOT NULL,
    size         BIGINT      NOT NULL,
    sha256       TEXT        NOT NULL,
    storage_key  TEXT        NOT NULL,
    -- Multiple rows may reference the same content hash (dedup across
    -- names/workspaces is the point of content addressing); the lookup
    -- index below serves orphan checks.
    owner_type   TEXT        NOT NULL DEFAULT 'workspace'
                             CHECK (owner_type IN ('workspace', 'task', 'record', 'page')),
    owner_id     UUID,
    created_by   UUID        REFERENCES users(id) ON DELETE SET NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX files_workspace_idx ON files (workspace_id, owner_type, owner_id, created_at DESC);
CREATE INDEX files_sha_idx ON files (sha256);

-- +goose Down
DROP TABLE IF EXISTS files;
