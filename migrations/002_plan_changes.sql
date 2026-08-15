-- Iteration 2: plan change audit and future task rescheduling.
-- Kept idempotent so existing installations can apply all embedded migrations.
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
CREATE INDEX IF NOT EXISTS idx_plan_change_plan ON plan_change_histories(plan_id, changed_at DESC);
