-- Keep current plan labels independently from historical task labels.
CREATE TABLE IF NOT EXISTS plan_tags (
    plan_id  BIGINT  NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
    tag_id   BIGINT  NOT NULL REFERENCES tags(id)  ON DELETE CASCADE,
    PRIMARY KEY (plan_id, tag_id)
);

INSERT INTO plan_tags(plan_id, tag_id)
SELECT DISTINCT t.plan_id, tt.tag_id
FROM tasks t
JOIN task_tags tt ON tt.task_id = t.id
WHERE t.status IN ('pending', 'overdue')
ON CONFLICT DO NOTHING;
