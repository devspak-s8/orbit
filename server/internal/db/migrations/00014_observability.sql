-- +goose Up
-- Observability module (orbit.obs): HTTP uptime monitors, per-check result
-- history, incident intervals, and one public status page per workspace
-- (docs/plans/v1.3.0-observability.md).

CREATE TABLE monitors (
    id                  UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id        UUID        NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name                TEXT        NOT NULL,
    url                 TEXT        NOT NULL,
    interval_sec        INT         NOT NULL DEFAULT 60 CHECK (interval_sec BETWEEN 60 AND 86400),
    expected_status     INT         NOT NULL DEFAULT 200,
    expected_substring  TEXT        NOT NULL DEFAULT '',
    enabled             BOOLEAN     NOT NULL DEFAULT TRUE,
    show_on_status_page BOOLEAN     NOT NULL DEFAULT FALSE,
    -- Runtime state. next_due_at is the durable cursor: a restarted server
    -- resumes the checker exactly where it stopped.
    last_status         TEXT        NOT NULL DEFAULT 'never' CHECK (last_status IN ('never', 'up', 'down')),
    consecutive_failures INT        NOT NULL DEFAULT 0,
    last_checked_at     TIMESTAMPTZ,
    next_due_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by          UUID        REFERENCES users(id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX monitors_due_idx ON monitors (next_due_at) WHERE enabled;
CREATE INDEX monitors_workspace_idx ON monitors (workspace_id, created_at DESC);

CREATE TABLE monitor_results (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    monitor_id  UUID        NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
    ok          BOOLEAN     NOT NULL,
    status_code INT         NOT NULL DEFAULT 0,
    error       TEXT        NOT NULL DEFAULT '',
    duration_ms INT         NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX monitor_results_monitor_idx ON monitor_results (monitor_id, created_at DESC);

CREATE TABLE monitor_incidents (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    monitor_id  UUID        NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
    workspace_id UUID       NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    started_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ,
    last_error  TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX monitor_incidents_monitor_idx ON monitor_incidents (monitor_id, started_at DESC);

CREATE TABLE status_pages (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id  UUID        NOT NULL UNIQUE REFERENCES workspaces(id) ON DELETE CASCADE,
    title         TEXT        NOT NULL DEFAULT 'Status',
    token         TEXT        NOT NULL UNIQUE,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS status_pages;
DROP TABLE IF EXISTS monitor_incidents;
DROP TABLE IF EXISTS monitor_results;
DROP TABLE IF EXISTS monitors;
