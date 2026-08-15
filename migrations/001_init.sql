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

CREATE TABLE IF NOT EXISTS plan_tags (
    plan_id  BIGINT  NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
    tag_id   BIGINT  NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (plan_id, tag_id)
);

CREATE TABLE IF NOT EXISTS task_tags (
    task_id  BIGINT  NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    tag_id   BIGINT  NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (task_id, tag_id)
);

CREATE TABLE IF NOT EXISTS records (
    id               BIGSERIAL   PRIMARY KEY,
    task_id          BIGINT      NOT NULL REFERENCES tasks(id) ON DELETE RESTRICT,
    result           TEXT        NOT NULL,
    contact_method   TEXT        NOT NULL,
    next_suggestion  TEXT        NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_by       TEXT        NOT NULL DEFAULT ''
);

-- Plan change audit trail. JSONB preserves the exact before/after payload,
-- including the previous owner when responsibility changes.
CREATE TABLE IF NOT EXISTS plan_change_histories (
    id              BIGSERIAL PRIMARY KEY,
    plan_id         BIGINT NOT NULL REFERENCES plans(id) ON DELETE RESTRICT,
    operator        TEXT NOT NULL DEFAULT '',
    reason          TEXT NOT NULL DEFAULT '',
    changed_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    before_data     JSONB NOT NULL DEFAULT '{}'::jsonb,
    after_data      JSONB NOT NULL DEFAULT '{}'::jsonb,
    before_owner_id TEXT NOT NULL DEFAULT '',
    after_owner_id  TEXT NOT NULL DEFAULT '',
    change_content  JSONB NOT NULL DEFAULT '{}'::jsonb
);

-- No ON DELETE CASCADE on patients/plans: business data must be retained.

CREATE INDEX IF NOT EXISTS idx_patients_status        ON patients(status);
CREATE INDEX IF NOT EXISTS idx_plans_patient          ON plans(patient_id);
CREATE INDEX IF NOT EXISTS idx_plans_owner            ON plans(owner_id);
CREATE INDEX IF NOT EXISTS idx_tasks_owner_status     ON tasks(owner_id, status);
CREATE INDEX IF NOT EXISTS idx_tasks_planned_date     ON tasks(planned_date);
CREATE INDEX IF NOT EXISTS idx_tasks_status           ON tasks(status);
CREATE INDEX IF NOT EXISTS idx_tasks_plan             ON tasks(plan_id);
CREATE INDEX IF NOT EXISTS idx_records_task           ON records(task_id);
CREATE INDEX IF NOT EXISTS idx_plan_change_plan       ON plan_change_histories(plan_id, changed_at DESC);
