-- 001_init.sql -- initial schema for the clinic follow-up API.
-- Business data is never physically deleted; patients and plans are archived.
-- Optimistic concurrency is enforced via a version column on mutable rows.

CREATE TABLE IF NOT EXISTS patients (
    id          BIGSERIAL    PRIMARY KEY,
    name        TEXT         NOT NULL,
    phone       TEXT         NOT NULL,
    gender      TEXT         NOT NULL DEFAULT '',
    birth_date  DATE,
    notes       TEXT         NOT NULL DEFAULT '',
    status      TEXT         NOT NULL DEFAULT 'active',
    version     INT          NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT now(),
    created_by  TEXT         NOT NULL DEFAULT '',
    updated_by  TEXT         NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS tags (
    id          BIGSERIAL    PRIMARY KEY,
    name        TEXT         NOT NULL UNIQUE,
    color       TEXT         NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS patient_tags (
    patient_id  BIGINT  NOT NULL REFERENCES patients(id) ON DELETE RESTRICT,
    tag_id      BIGINT  NOT NULL REFERENCES tags(id)     ON DELETE CASCADE,
    PRIMARY KEY (patient_id, tag_id)
);

CREATE TABLE IF NOT EXISTS plans (
    id             BIGSERIAL   PRIMARY KEY,
    patient_id     BIGINT      NOT NULL REFERENCES patients(id) ON DELETE RESTRICT,
    name           TEXT        NOT NULL,
    interval_days  INT         NOT NULL,
    start_date     DATE        NOT NULL,
    end_date       DATE        NOT NULL,
    owner_id       TEXT        NOT NULL,
    status         TEXT        NOT NULL DEFAULT 'active',
    notes          TEXT        NOT NULL DEFAULT '',
    version        INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by     TEXT        NOT NULL DEFAULT '',
    updated_by     TEXT        NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS tasks (
    id            BIGSERIAL    PRIMARY KEY,
    plan_id       BIGINT       NOT NULL REFERENCES plans(id)    ON DELETE RESTRICT,
    patient_id    BIGINT       NOT NULL REFERENCES patients(id) ON DELETE RESTRICT,
    owner_id      TEXT         NOT NULL,
    planned_date  DATE         NOT NULL,
    status        TEXT         NOT NULL DEFAULT 'pending',
    completed_at  TIMESTAMPTZ,
    record_id     BIGINT,
    version       INT          NOT NULL DEFAULT 0,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT now()
);

ALTER TABLE tasks ADD COLUMN IF NOT EXISTS source_task_id BIGINT REFERENCES tasks(id) ON DELETE RESTRICT;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS retry_sequence INT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS followup_task_id BIGINT REFERENCES tasks(id) ON DELETE SET NULL;

CREATE TABLE IF NOT EXISTS task_tags (
    task_id  BIGINT  NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    tag_id   BIGINT  NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (task_id, tag_id)
);

CREATE TABLE IF NOT EXISTS task_transfers (
    id BIGSERIAL PRIMARY KEY,
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    from_owner_id TEXT NOT NULL,
    to_owner_id TEXT NOT NULL,
    reason TEXT NOT NULL,
    operator TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS records (
    id               BIGSERIAL   PRIMARY KEY,
    task_id          BIGINT      NOT NULL REFERENCES tasks(id) ON DELETE RESTRICT,
    result           TEXT        NOT NULL,
    contact_method   TEXT        NOT NULL,
    next_suggestion  TEXT        NOT NULL DEFAULT '',
    retry_date       DATE,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by       TEXT        NOT NULL DEFAULT ''
);

-- Persist the scheduled retry date captured when a no_answer outcome is recorded.
ALTER TABLE records ADD COLUMN IF NOT EXISTS retry_date DATE;

-- No ON DELETE CASCADE on patients/plans: business data must be retained.

CREATE INDEX IF NOT EXISTS idx_patients_status        ON patients(status);
CREATE INDEX IF NOT EXISTS idx_plans_patient          ON plans(patient_id);
CREATE INDEX IF NOT EXISTS idx_plans_owner            ON plans(owner_id);
CREATE INDEX IF NOT EXISTS idx_tasks_owner_status     ON tasks(owner_id, status);
CREATE INDEX IF NOT EXISTS idx_tasks_planned_date     ON tasks(planned_date);
CREATE INDEX IF NOT EXISTS idx_tasks_status           ON tasks(status);
CREATE INDEX IF NOT EXISTS idx_tasks_plan             ON tasks(plan_id);
CREATE INDEX IF NOT EXISTS idx_records_task           ON records(task_id);
CREATE INDEX IF NOT EXISTS idx_tasks_source           ON tasks(source_task_id);
CREATE INDEX IF NOT EXISTS idx_transfers_task         ON task_transfers(task_id, id DESC);
