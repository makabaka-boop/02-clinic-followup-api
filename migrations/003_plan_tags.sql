-- 003_plan_tags.sql -- store plan tags directly so they are not derived from
-- historical task tags. Previously plan tags were inferred from all task_tags
-- rows, meaning completed tasks' old tags polluted the current plan tag set
-- and subsequent change-history records. A dedicated plan_tags table makes
-- plan tags first-class, consistent with patient_tags and task_tags.
CREATE TABLE IF NOT EXISTS plan_tags (
    plan_id  BIGINT  NOT NULL REFERENCES plans(id) ON DELETE RESTRICT,
    tag_id   BIGINT  NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (plan_id, tag_id)
);
CREATE INDEX IF NOT EXISTS idx_plan_tags_plan ON plan_tags(plan_id);

-- Backfill plan_tags from current task tags so existing plans retain their
-- tag set after the migration. This is a one-time derivation; future plan
-- changes write directly to plan_tags.
INSERT INTO plan_tags(plan_id, tag_id)
SELECT t.plan_id, tt.tag_id
FROM task_tags tt
JOIN tasks t ON t.id = tt.task_id
WHERE t.status IN ('pending', 'overdue')
  AND NOT EXISTS (
    SELECT 1 FROM plan_tags pt WHERE pt.plan_id = t.plan_id AND pt.tag_id = tt.tag_id
)
ON CONFLICT DO NOTHING;
