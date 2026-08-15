-- 002_risk_alerts.sql -- patient risk grading & alert closed-loop schema.
-- Adds structured-indicator rules, submitted metric values, risk alerts and an
-- immutable alert audit log. Business data is never physically deleted.
-- Optimistic concurrency is enforced via a version column on mutable rows.

CREATE TABLE IF NOT EXISTS metric_rules (
    id                BIGSERIAL       PRIMARY KEY,
    metric            TEXT            NOT NULL UNIQUE,
    name              TEXT            NOT NULL,
    unit              TEXT            NOT NULL DEFAULT '',
    low_threshold     DOUBLE PRECISION,
    medium_threshold  DOUBLE PRECISION,
    high_threshold    DOUBLE PRECISION,
    enabled           BOOLEAN         NOT NULL DEFAULT true,
    version           INT             NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ     NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ     NOT NULL DEFAULT now(),
    created_by        TEXT            NOT NULL DEFAULT '',
    updated_by        TEXT            NOT NULL DEFAULT '',
    -- When two adjacent thresholds are both set they must stay ordered.
    CHECK (low_threshold    IS NULL OR medium_threshold IS NULL OR low_threshold    <= medium_threshold),
    CHECK (medium_threshold IS NULL OR high_threshold   IS NULL OR medium_threshold <= high_threshold),
    CHECK (low_threshold    IS NULL OR high_threshold   IS NULL OR low_threshold    <= high_threshold)
);

CREATE TABLE IF NOT EXISTS task_metrics (
    id          BIGSERIAL       PRIMARY KEY,
    task_id     BIGINT          NOT NULL REFERENCES tasks(id)    ON DELETE RESTRICT,
    record_id   BIGINT          NOT NULL REFERENCES records(id)  ON DELETE RESTRICT,
    patient_id  BIGINT          NOT NULL REFERENCES patients(id) ON DELETE RESTRICT,
    metric      TEXT            NOT NULL,
    value       DOUBLE PRECISION NOT NULL,
    created_at  TIMESTAMPTZ     NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS alerts (
    id              BIGSERIAL       PRIMARY KEY,
    patient_id      BIGINT          NOT NULL REFERENCES patients(id)    ON DELETE RESTRICT,
    task_id         BIGINT          NOT NULL REFERENCES tasks(id)       ON DELETE RESTRICT,
    record_id       BIGINT          NOT NULL REFERENCES records(id)     ON DELETE RESTRICT,
    metric          TEXT            NOT NULL,
    rule_id         BIGINT          NOT NULL REFERENCES metric_rules(id) ON DELETE RESTRICT,
    value           DOUBLE PRECISION NOT NULL,
    level           TEXT            NOT NULL,   -- low / medium / high
    status          TEXT            NOT NULL DEFAULT 'pending',  -- pending / acknowledged / resolved
    message         TEXT            NOT NULL DEFAULT '',
    version         INT             NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ     NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ     NOT NULL DEFAULT now(),
    acknowledged_at TIMESTAMPTZ,
    resolved_at     TIMESTAMPTZ,
    created_by      TEXT            NOT NULL DEFAULT '',
    CHECK (level  IN ('low','medium','high')),
    CHECK (status IN ('pending','acknowledged','resolved'))
);

CREATE TABLE IF NOT EXISTS alert_logs (
    id           BIGSERIAL   PRIMARY KEY,
    alert_id     BIGINT      NOT NULL REFERENCES alerts(id) ON DELETE RESTRICT,
    action       TEXT        NOT NULL,    -- created / acknowledged / resolved
    from_status  TEXT        NOT NULL DEFAULT '',
    to_status    TEXT        NOT NULL DEFAULT '',
    from_level   TEXT        NOT NULL DEFAULT '',
    to_level     TEXT        NOT NULL DEFAULT '',
    operator     TEXT        NOT NULL DEFAULT '',
    note         TEXT        NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_metric_rules_enabled  ON metric_rules(enabled);
CREATE INDEX IF NOT EXISTS idx_alerts_patient        ON alerts(patient_id);
CREATE INDEX IF NOT EXISTS idx_alerts_task           ON alerts(task_id);
CREATE INDEX IF NOT EXISTS idx_alerts_status         ON alerts(status);
CREATE INDEX IF NOT EXISTS idx_alerts_level          ON alerts(level);
CREATE INDEX IF NOT EXISTS idx_alerts_created_at     ON alerts(created_at);
CREATE INDEX IF NOT EXISTS idx_alert_logs_alert      ON alert_logs(alert_id);
CREATE INDEX IF NOT EXISTS idx_task_metrics_task     ON task_metrics(task_id);
CREATE INDEX IF NOT EXISTS idx_task_metrics_record   ON task_metrics(record_id);
