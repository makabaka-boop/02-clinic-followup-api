// Package pg implements domain.Store against PostgreSQL. All atomic business
// operations (creating a plan together with its generated tasks, completing a
// task together with its record) run inside a single database transaction.
// Updates use optimistic concurrency via a version column.
package pg

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/errs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

type DBTX interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func Open(databaseURL string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	return stdlib.OpenDB(*cfg), nil
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func New(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) WithNow(now func() time.Time) *Store { s.now = now; return s }
func (s *Store) SetNow(now func() time.Time)         { s.now = now }

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) Migrate(ctx context.Context, schema string) error {
	_, err := s.db.ExecContext(ctx, schema)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

func pgErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errs.NotFound("resource not found")
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505": // unique_violation
			return errs.Conflict("resource already exists")
		case "23503": // foreign_key_violation
			return errs.Validation("referenced resource does not exist")
		}
	}
	return errs.Internal("database error: %v", err)
}

func (s *Store) inTx(ctx context.Context, fn func(DBTX) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return pgErr(err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return pgErr(tx.Commit())
}

func (s *Store) CreatePatient(ctx context.Context, p *domain.Patient) error {
	return s.createPatient(ctx, s.db, p)
}

func (s *Store) createPatient(ctx context.Context, q DBTX, p *domain.Patient) error {
	if p.Status == "" {
		p.Status = domain.StatusActive
	}
	err := q.QueryRowContext(ctx, `INSERT INTO patients
(name,phone,gender,birth_date,notes,status,created_by,updated_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
RETURNING id,version,created_at,updated_at`,
		p.Name, p.Phone, p.Gender, p.BirthDate, p.Notes, p.Status, p.CreatedBy, p.UpdatedBy,
	).Scan(&p.ID, &p.Version, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return pgErr(err)
	}
	if len(p.Tags) > 0 {
		return setEntityTags(ctx, q, "patient", p.ID, p.Tags)
	}
	return nil
}

func (s *Store) GetPatient(ctx context.Context, id int64) (*domain.Patient, error) {
	p := &domain.Patient{}
	err := s.db.QueryRowContext(ctx, `SELECT id,name,phone,gender,birth_date,notes,status,version,
created_at,updated_at,created_by,updated_by FROM patients WHERE id=$1`, id).Scan(
		&p.ID, &p.Name, &p.Phone, &p.Gender, &p.BirthDate, &p.Notes, &p.Status,
		&p.Version, &p.CreatedAt, &p.UpdatedAt, &p.CreatedBy, &p.UpdatedBy)
	if err != nil {
		return nil, pgErr(err)
	}
	tags, err := entityTags(ctx, s.db, "patient", id)
	if err != nil {
		return nil, err
	}
	p.Tags = tags
	return p, nil
}

func (s *Store) UpdatePatient(ctx context.Context, p *domain.Patient) error {
	return s.inTx(ctx, func(q DBTX) error {
		err := q.QueryRowContext(ctx, `UPDATE patients SET name=$1,phone=$2,gender=$3,birth_date=$4,
notes=$5,status=CASE WHEN $6='' THEN status ELSE $6 END,updated_by=$7,updated_at=now(),version=version+1 WHERE id=$8 AND version=$9 AND status=$10
RETURNING status,version,updated_at`,
			p.Name, p.Phone, p.Gender, p.BirthDate, p.Notes, p.Status, p.UpdatedBy, p.ID, p.Version, domain.StatusActive,
		).Scan(&p.Status, &p.Version, &p.UpdatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return notFoundOrConflict(ctx, q, "patients", "id", p.ID, "patient")
			}
			return pgErr(err)
		}
		if err := setEntityTags(ctx, q, "patient", p.ID, p.Tags); err != nil {
			return err
		}
		if p.Status == domain.StatusArchived {
			_, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1
WHERE patient_id=$2 AND status IN ($3,$4)`,
				domain.TaskCancelled, p.ID, domain.TaskPending, domain.TaskOverdue)
			return pgErr(err)
		}
		return nil
	})
}

func (s *Store) ArchivePatient(ctx context.Context, id int64, version int, op string) error {
	return s.inTx(ctx, func(q DBTX) error {
		res, err := q.ExecContext(ctx, `UPDATE patients SET status=$1,updated_by=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`,
			domain.StatusArchived, op, id, version)
		if err != nil {
			return pgErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFoundOrConflict(ctx, q, "patients", "id", id, "patient")
		}
		// Cancel all pending/overdue tasks so they stop ageing and are
		// excluded from stats after the patient is archived.
		if _, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1
WHERE patient_id=$2 AND status IN ($3,$4)`,
			domain.TaskCancelled, id, domain.TaskPending, domain.TaskOverdue); err != nil {
			return pgErr(err)
		}
		return nil
	})
}

func (s *Store) ListPatients(ctx context.Context, f domain.PatientFilter) ([]domain.Patient, int, error) {
	f.Page, f.PerPage = normalizePaging(f.Page, f.PerPage)
	where, args := []string{"1=1"}, []any{}
	i := 1
	if f.Status != "" {
		where = append(where, fmt.Sprintf("p.status=$%d", i))
		args = append(args, f.Status)
		i++
	}
	if f.Tag != "" {
		where = append(where, fmt.Sprintf(
			"p.id IN (SELECT pt.patient_id FROM patient_tags pt JOIN tags g ON g.id=pt.tag_id WHERE g.name=$%d)", i))
		args = append(args, f.Tag)
		i++
	}
	if f.Q != "" {
		where = append(where, fmt.Sprintf("(p.name ILIKE $%d OR p.phone ILIKE $%d)", i, i))
		args = append(args, "%"+f.Q+"%")
		i++
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM patients p WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.name,p.phone,p.gender,p.birth_date,p.notes,
p.status,p.version,p.created_at,p.updated_at,p.created_by,p.updated_by FROM patients p WHERE `+whereSQL+`
ORDER BY p.id DESC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	items, err := scanPatients(ctx, rows)
	if err != nil {
		return nil, 0, err
	}
	// Hydrate tags for the current page, consistent with GetPatient and the
	// mock store.
	for k := range items {
		tags, err := entityTags(ctx, s.db, "patient", items[k].ID)
		if err != nil {
			return nil, 0, err
		}
		items[k].Tags = tags
	}
	return items, total, nil
}

func (s *Store) CreatePlanWithTasks(ctx context.Context, plan *domain.Plan, tasks []domain.Task) error {
	return s.inTx(ctx, func(q DBTX) error {
		err := q.QueryRowContext(ctx, `INSERT INTO plans
(patient_id,name,interval_days,start_date,end_date,owner_id,status,notes,created_by,updated_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id,version,created_at,updated_at`,
			plan.PatientID, plan.Name, plan.IntervalDays, plan.StartDate, plan.EndDate,
			plan.OwnerID, plan.Status, plan.Notes, plan.CreatedBy, plan.UpdatedBy,
		).Scan(&plan.ID, &plan.Version, &plan.CreatedAt, &plan.UpdatedAt)
		if err != nil {
			return pgErr(err)
		}
		for k := range tasks {
			t := &tasks[k]
			t.PlanID, t.PatientID, t.OwnerID = plan.ID, plan.PatientID, plan.OwnerID
			err := q.QueryRowContext(ctx, `INSERT INTO tasks (plan_id,patient_id,owner_id,planned_date,status)
VALUES ($1,$2,$3,$4,$5) RETURNING id,version,created_at,updated_at`,
				t.PlanID, t.PatientID, t.OwnerID, t.PlannedDate, t.Status,
			).Scan(&t.ID, &t.Version, &t.CreatedAt, &t.UpdatedAt)
			if err != nil {
				return pgErr(err)
			}
			if len(plan.Tags) > 0 {
				if err := setEntityTags(ctx, q, "task", t.ID, plan.Tags); err != nil {
					return err
				}
			}
		}
		if len(plan.Tags) > 0 {
			if err := setEntityTags(ctx, q, "plan", plan.ID, plan.Tags); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) GetPlan(ctx context.Context, id int64) (*domain.Plan, error) {
	p := &domain.Plan{}
	err := s.db.QueryRowContext(ctx, `SELECT id,patient_id,name,interval_days,start_date,end_date,owner_id,
status,notes,version,created_at,updated_at,created_by,updated_by FROM plans WHERE id=$1`, id).Scan(
		&p.ID, &p.PatientID, &p.Name, &p.IntervalDays, &p.StartDate, &p.EndDate,
		&p.OwnerID, &p.Status, &p.Notes, &p.Version, &p.CreatedAt, &p.UpdatedAt, &p.CreatedBy, &p.UpdatedBy)
	if err != nil {
		return nil, pgErr(err)
	}
	tags, err := entityTags(ctx, s.db, "plan", id)
	if err != nil {
		return nil, err
	}
	p.Tags = tags
	return p, nil
}

func (s *Store) UpdatePlan(ctx context.Context, p *domain.Plan) error {
	err := s.db.QueryRowContext(ctx, `UPDATE plans SET name=$1,interval_days=$2,start_date=$3,end_date=$4,
owner_id=$5,notes=$6,updated_by=$7,updated_at=now(),version=version+1 WHERE id=$8 AND version=$9 AND status=$10
RETURNING version,updated_at`,
		p.Name, p.IntervalDays, p.StartDate, p.EndDate, p.OwnerID, p.Notes, p.UpdatedBy,
		p.ID, p.Version, domain.StatusActive,
	).Scan(&p.Version, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return notFoundOrConflict(ctx, s.db, "plans", "id", p.ID, "plan")
		}
		return pgErr(err)
	}
	return nil
}

func (s *Store) PreviewPlanChange(ctx context.Context, planID int64, proposed *domain.Plan) (*domain.PlanChangePreview, error) {
	cur, err := s.GetPlan(ctx, planID)
	if err != nil {
		return nil, err
	}
	if cur.Version != proposed.Version || cur.Status == domain.StatusArchived {
		return nil, errs.Conflict("plan was modified, archived, or version mismatch")
	}
	items, _, err := s.ListTasks(ctx, domain.TaskFilter{PlanID: planID, Page: 1, PerPage: domain.MaxGeneratedTasks + 1})
	if err != nil {
		return nil, err
	}
	// Reject ranges that would generate an unbounded number of tasks before
	// running the diff so previews cannot be abused for resource exhaustion.
	if n := domain.CountGeneratedTasks(proposed); n > domain.MaxGeneratedTasks {
		return nil, errs.Validation("plan generates %d tasks, exceeding the limit of %d", n, domain.MaxGeneratedTasks)
	}
	pp := *proposed
	pp.ID, pp.PatientID, pp.Status = planID, cur.PatientID, cur.Status
	return domain.BuildPlanChangePreview(cur, &pp, items, s.now()), nil
}

func (s *Store) ApplyPlanChange(ctx context.Context, planID int64, proposed *domain.Plan, operator, reason string) (*domain.PlanChangeResult, error) {
	var result *domain.PlanChangeResult
	err := s.inTx(ctx, func(q DBTX) error {
		cur, err := loadPlan(ctx, q, planID, true)
		if err != nil {
			return err
		}
		if cur.Version != proposed.Version || cur.Status == domain.StatusArchived {
			return errs.Conflict("plan was modified, archived, or version mismatch")
		}
		if n := domain.CountGeneratedTasks(proposed); n > domain.MaxGeneratedTasks {
			return errs.Validation("plan generates %d tasks, exceeding the limit of %d", n, domain.MaxGeneratedTasks)
		}
		tasks, err := loadPlanTasks(ctx, q, planID)
		if err != nil {
			return err
		}
		pp := *proposed
		pp.ID, pp.PatientID, pp.Status = planID, cur.PatientID, cur.Status
		preview := domain.BuildPlanChangePreview(cur, &pp, tasks, s.now())
		now := s.now()
		var updated domain.Plan
		if err := q.QueryRowContext(ctx, `UPDATE plans SET name=$1,interval_days=$2,start_date=$3,end_date=$4,owner_id=$5,notes=$6,updated_by=$7,updated_at=$8,version=version+1 WHERE id=$9 AND version=$10 AND status=$11 RETURNING id,patient_id,name,interval_days,start_date,end_date,owner_id,status,notes,version,created_at,updated_at,created_by,updated_by`,
			pp.Name, pp.IntervalDays, pp.StartDate, pp.EndDate, pp.OwnerID, pp.Notes, operator, now, planID, proposed.Version, domain.StatusActive).Scan(&updated.ID, &updated.PatientID, &updated.Name, &updated.IntervalDays, &updated.StartDate, &updated.EndDate, &updated.OwnerID, &updated.Status, &updated.Notes, &updated.Version, &updated.CreatedAt, &updated.UpdatedAt, &updated.CreatedBy, &updated.UpdatedBy); err != nil {
			return pgErr(err)
		}
		updated.Tags = append([]string(nil), pp.Tags...)
		*proposed = updated
		if err := setEntityTags(ctx, q, "plan", planID, pp.Tags); err != nil {
			return err
		}
		result = &domain.PlanChangeResult{Plan: &updated, Stats: preview.Stats, RescheduleStats: preview.Stats}
		for _, c := range preview.ToCancel {
			if _, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=$2,version=version+1 WHERE id=$3 AND status NOT IN ($4,$5)`, domain.TaskCancelled, now, c.TaskID, domain.TaskCompleted, domain.TaskCancelled); err != nil {
				return pgErr(err)
			}
			if err := setEntityTags(ctx, q, "task", c.TaskID, pp.Tags); err != nil {
				return err
			}
			if t, ok := findTask(tasks, c.TaskID); ok {
				t.Status = domain.TaskCancelled
				t.Version++
				t.UpdatedAt = now
				result.Cancelled = append(result.Cancelled, *t)
			}
		}
		for _, c := range preview.ToAdjust {
			if _, err := q.ExecContext(ctx, `UPDATE tasks SET planned_date=$1,owner_id=$2,updated_at=$3,version=version+1 WHERE id=$4 AND status NOT IN ($5,$6)`, c.PlannedDate, pp.OwnerID, now, c.TaskID, domain.TaskCompleted, domain.TaskCancelled); err != nil {
				return pgErr(err)
			}
			if err := setEntityTags(ctx, q, "task", c.TaskID, pp.Tags); err != nil {
				return err
			}
			if t, ok := findTask(tasks, c.TaskID); ok {
				t.PlannedDate = c.PlannedDate
				t.OwnerID = pp.OwnerID
				t.Tags = append([]string(nil), pp.Tags...)
				t.Version++
				t.UpdatedAt = now
				result.Adjusted = append(result.Adjusted, *t)
			}
		}
		for _, c := range preview.ToAdd {
			var t domain.Task
			if err := q.QueryRowContext(ctx, `INSERT INTO tasks(plan_id,patient_id,owner_id,planned_date,status,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$6) RETURNING id,version,created_at,updated_at`, planID, pp.PatientID, pp.OwnerID, c.PlannedDate, domain.TaskPending, now).Scan(&t.ID, &t.Version, &t.CreatedAt, &t.UpdatedAt); err != nil {
				return pgErr(err)
			}
			t.PlanID, t.PatientID, t.OwnerID, t.PlannedDate, t.Status, t.Tags = planID, pp.PatientID, pp.OwnerID, c.PlannedDate, domain.TaskPending, append([]string(nil), pp.Tags...)
			if err := setEntityTags(ctx, q, "task", t.ID, pp.Tags); err != nil {
				return err
			}
			result.Added = append(result.Added, t)
		}
		beforeJSON, _ := json.Marshal(planData(cur))
		afterJSON, _ := json.Marshal(planData(&updated))
		content := map[string]any{"stats": preview.Stats, "before": planData(cur), "after": planData(&updated)}
		contentJSON, _ := json.Marshal(content)
		var h domain.PlanChangeHistory
		if err := q.QueryRowContext(ctx, `INSERT INTO plan_change_histories(plan_id,operator,reason,changed_at,before_data,after_data,before_owner_id,after_owner_id,change_content) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id,changed_at`, planID, operator, reason, now, beforeJSON, afterJSON, cur.OwnerID, updated.OwnerID, contentJSON).Scan(&h.ID, &h.ChangedAt); err != nil {
			return pgErr(err)
		}
		h.PlanID, h.Operator, h.ChangedBy, h.Reason, h.ChangeReason, h.ChangedAt, h.CreatedAt, h.Before, h.After, h.BeforeOwnerID, h.AfterOwnerID, h.ChangeContent = planID, operator, operator, reason, reason, now, now, planData(cur), planData(&updated), cur.OwnerID, updated.OwnerID, content
		result.History = &h
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) ListPlanChangeHistory(ctx context.Context, planID int64) ([]domain.PlanChangeHistory, error) {
	if _, err := s.GetPlan(ctx, planID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,plan_id,operator,reason,changed_at,before_data,after_data,before_owner_id,after_owner_id,change_content FROM plan_change_histories WHERE plan_id=$1 ORDER BY changed_at DESC,id DESC`, planID)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var out []domain.PlanChangeHistory
	for rows.Next() {
		var h domain.PlanChangeHistory
		var beforeJSON, afterJSON, contentJSON []byte
		if err := rows.Scan(&h.ID, &h.PlanID, &h.Operator, &h.Reason, &h.ChangedAt, &beforeJSON, &afterJSON, &h.BeforeOwnerID, &h.AfterOwnerID, &contentJSON); err != nil {
			return nil, pgErr(err)
		}
		_ = json.Unmarshal(beforeJSON, &h.Before)
		_ = json.Unmarshal(afterJSON, &h.After)
		_ = json.Unmarshal(contentJSON, &h.ChangeContent)
		out = append(out, h)
	}
	return out, pgErr(rows.Err())
}

func planData(p *domain.Plan) domain.PlanChangeData {
	return domain.PlanChangeData{Name: p.Name, IntervalDays: p.IntervalDays, StartDate: p.StartDate, EndDate: p.EndDate, OwnerID: p.OwnerID, Notes: p.Notes, Tags: append([]string(nil), p.Tags...)}
}
func loadPlan(ctx context.Context, q DBTX, id int64, lock bool) (*domain.Plan, error) {
	p := &domain.Plan{}
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	err := q.QueryRowContext(ctx, `SELECT id,patient_id,name,interval_days,start_date,end_date,owner_id,status,notes,version,created_at,updated_at,created_by,updated_by FROM plans WHERE id=$1`+suffix, id).Scan(&p.ID, &p.PatientID, &p.Name, &p.IntervalDays, &p.StartDate, &p.EndDate, &p.OwnerID, &p.Status, &p.Notes, &p.Version, &p.CreatedAt, &p.UpdatedAt, &p.CreatedBy, &p.UpdatedBy)
	if err != nil {
		return nil, pgErr(err)
	}
	tags, err := entityTags(ctx, q, "plan", id)
	if err != nil {
		return nil, err
	}
	p.Tags = tags
	return p, nil
}
func loadPlanTasks(ctx context.Context, q DBTX, planID int64) ([]domain.Task, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,plan_id,patient_id,owner_id,planned_date,status,completed_at,record_id,version,created_at,updated_at FROM tasks WHERE plan_id=$1 ORDER BY planned_date,id FOR UPDATE`, planID)
	if err != nil {
		return nil, pgErr(err)
	}
	var out []domain.Task
	for rows.Next() {
		var t domain.Task
		if err := rows.Scan(&t.ID, &t.PlanID, &t.PatientID, &t.OwnerID, &t.PlannedDate, &t.Status, &t.CompletedAt, &t.RecordID, &t.Version, &t.CreatedAt, &t.UpdatedAt); err != nil {
			rows.Close()
			return nil, pgErr(err)
		}
		out = append(out, t)
	}
	rows.Close()
	if err := pgErr(rows.Err()); err != nil {
		return nil, err
	}
	// Hydrate tags after closing the rows cursor to avoid "conn busy" errors
	// when running nested queries on the same transaction connection.
	for i := range out {
		tags, err := entityTags(ctx, q, "task", out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Tags = tags
	}
	return out, nil
}
func findTask(tasks []domain.Task, id int64) (*domain.Task, bool) {
	for i := range tasks {
		if tasks[i].ID == id {
			return &tasks[i], true
		}
	}
	return nil, false
}

func (s *Store) ArchivePlan(ctx context.Context, id int64, version int, op string) error {
	return s.inTx(ctx, func(q DBTX) error {
		res, err := q.ExecContext(ctx, `UPDATE plans SET status=$1,updated_by=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`,
			domain.StatusArchived, op, id, version)
		if err != nil {
			return pgErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return notFoundOrConflict(ctx, q, "plans", "id", id, "plan")
		}
		// Cancel all pending/overdue tasks so they stop ageing and are
		// excluded from stats after the plan is archived.
		if _, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1
WHERE plan_id=$2 AND status IN ($3,$4)`,
			domain.TaskCancelled, id, domain.TaskPending, domain.TaskOverdue); err != nil {
			return pgErr(err)
		}
		return nil
	})
}

func (s *Store) ListPlans(ctx context.Context, f domain.PlanFilter) ([]domain.Plan, int, error) {
	f.Page, f.PerPage = normalizePaging(f.Page, f.PerPage)
	where, args := []string{"1=1"}, []any{}
	i := 1
	if f.PatientID != 0 {
		where = append(where, fmt.Sprintf("patient_id=$%d", i))
		args = append(args, f.PatientID)
		i++
	}
	if f.OwnerID != "" {
		where = append(where, fmt.Sprintf("owner_id=$%d", i))
		args = append(args, f.OwnerID)
		i++
	}
	if f.Status != "" {
		where = append(where, fmt.Sprintf("status=$%d", i))
		args = append(args, f.Status)
		i++
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM plans WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT id,patient_id,name,interval_days,start_date,end_date,owner_id,
status,notes,version,created_at,updated_at,created_by,updated_by FROM plans WHERE `+whereSQL+`
ORDER BY id DESC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Plan
	for rows.Next() {
		var p domain.Plan
		if err := rows.Scan(&p.ID, &p.PatientID, &p.Name, &p.IntervalDays, &p.StartDate, &p.EndDate,
			&p.OwnerID, &p.Status, &p.Notes, &p.Version, &p.CreatedAt, &p.UpdatedAt, &p.CreatedBy, &p.UpdatedBy); err != nil {
			return nil, 0, pgErr(err)
		}
		items = append(items, p)
	}
	if err := pgErr(rows.Err()); err != nil {
		return nil, 0, err
	}
	// Hydrate tags for the current page, consistent with GetPlan and the
	// mock store.
	for k := range items {
		tags, err := entityTags(ctx, s.db, "plan", items[k].ID)
		if err != nil {
			return nil, 0, err
		}
		items[k].Tags = tags
	}
	return items, total, nil
}

func (s *Store) GetTask(ctx context.Context, id int64) (*domain.Task, error) {
	t := &domain.Task{}
	err := s.db.QueryRowContext(ctx, `SELECT id,plan_id,patient_id,owner_id,planned_date,status,completed_at,
record_id,version,created_at,updated_at FROM tasks WHERE id=$1`, id).Scan(
		&t.ID, &t.PlanID, &t.PatientID, &t.OwnerID, &t.PlannedDate, &t.Status,
		&t.CompletedAt, &t.RecordID, &t.Version, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, pgErr(err)
	}
	tags, err := entityTags(ctx, s.db, "task", id)
	if err != nil {
		return nil, err
	}
	t.Tags = tags
	return t, nil
}

func (s *Store) ListTasks(ctx context.Context, f domain.TaskFilter) ([]domain.Task, int, error) {
	f.Page, f.PerPage = normalizePaging(f.Page, f.PerPage)
	where, args := []string{"1=1"}, []any{}
	i := 1
	if f.PlanID != 0 {
		where = append(where, fmt.Sprintf("t.plan_id=$%d", i))
		args = append(args, f.PlanID)
		i++
	}
	if f.OwnerID != "" {
		where = append(where, fmt.Sprintf("t.owner_id=$%d", i))
		args = append(args, f.OwnerID)
		i++
	}
	if f.Status != "" {
		where = append(where, fmt.Sprintf("t.status=$%d", i))
		args = append(args, f.Status)
		i++
	}
	if !f.PlannedFrom.IsZero() {
		where = append(where, fmt.Sprintf("t.planned_date>=$%d", i))
		args = append(args, f.PlannedFrom)
		i++
	}
	if !f.PlannedTo.IsZero() {
		where = append(where, fmt.Sprintf("t.planned_date<=$%d", i))
		args = append(args, f.PlannedTo)
		i++
	}
	if len(f.Tags) > 0 {
		ph := make([]string, len(f.Tags))
		for k := range f.Tags {
			ph[k] = fmt.Sprintf("$%d", i)
			args = append(args, f.Tags[k])
			i++
		}
		// Match tasks that have ALL requested tags (AND semantics), consistent
		// with the mock store's allTags behaviour.
		where = append(where, fmt.Sprintf(
			"t.id IN (SELECT tt.task_id FROM task_tags tt JOIN tags g ON g.id=tt.tag_id WHERE g.name IN (%s) GROUP BY tt.task_id HAVING COUNT(DISTINCT g.name)=%d)",
			strings.Join(ph, ","), len(f.Tags)))
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks t WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT t.id,t.plan_id,t.patient_id,t.owner_id,t.planned_date,t.status,
t.completed_at,t.record_id,t.version,t.created_at,t.updated_at FROM tasks t WHERE `+whereSQL+`
ORDER BY t.planned_date ASC,t.id ASC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Task
	for rows.Next() {
		var t domain.Task
		if err := rows.Scan(&t.ID, &t.PlanID, &t.PatientID, &t.OwnerID, &t.PlannedDate, &t.Status,
			&t.CompletedAt, &t.RecordID, &t.Version, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, 0, pgErr(err)
		}
		items = append(items, t)
	}
	if err := pgErr(rows.Err()); err != nil {
		return nil, 0, err
	}
	// Hydrate tags for the current page.
	for k := range items {
		tags, err := entityTags(ctx, s.db, "task", items[k].ID)
		if err != nil {
			return nil, 0, err
		}
		items[k].Tags = tags
	}
	return items, total, nil
}

func (s *Store) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record) error {
	return s.inTx(ctx, func(q DBTX) error {
		var status string
		err := q.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status)
		if err != nil {
			return pgErr(err)
		}
		if status == domain.TaskCompleted {
			return errs.Conflict("task already completed; duplicate submission rejected")
		}
		if status == domain.TaskCancelled {
			return errs.Validation("task %d is cancelled; cannot be completed", taskID)
		}
		err = q.QueryRowContext(ctx, `INSERT INTO records (task_id,result,contact_method,next_suggestion,created_by)
VALUES ($1,$2,$3,$4,$5) RETURNING id,created_at`,
			taskID, rec.Result, rec.ContactMethod, rec.NextSuggestion, rec.CreatedBy,
		).Scan(&rec.ID, &rec.CreatedAt)
		if err != nil {
			return pgErr(err)
		}
		res, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,completed_at=now(),record_id=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`,
			domain.TaskCompleted, rec.ID, taskID, version)
		if err != nil {
			return pgErr(err)
		}
		return checkRows(res, "task")
	})
}

func (s *Store) BatchMarkOverdue(ctx context.Context, cutoff time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1
WHERE status=$2 AND planned_date<$3`,
		domain.TaskOverdue, domain.TaskPending, cutoff)
	if err != nil {
		return 0, pgErr(err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *Store) ListRecords(ctx context.Context, taskID int64) ([]domain.Record, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1)`, taskID).Scan(&exists); err != nil {
		return nil, pgErr(err)
	}
	if !exists {
		return nil, errs.NotFound("task %d not found", taskID)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,result,contact_method,next_suggestion,
created_at,created_by FROM records WHERE task_id=$1 ORDER BY id DESC`, taskID)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Record
	for rows.Next() {
		var r domain.Record
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Result, &r.ContactMethod, &r.NextSuggestion, &r.CreatedAt, &r.CreatedBy); err != nil {
			return nil, pgErr(err)
		}
		items = append(items, r)
	}
	return items, pgErr(rows.Err())
}

func (s *Store) ListTags(ctx context.Context) ([]domain.Tag, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, color, created_at FROM tags ORDER BY name`)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Tag
	for rows.Next() {
		var t domain.Tag
		if err := rows.Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt); err != nil {
			return nil, pgErr(err)
		}
		items = append(items, t)
	}
	return items, pgErr(rows.Err())
}

func (s *Store) Stats(ctx context.Context, from, to time.Time) (*domain.Stats, error) {
	st := &domain.Stats{From: from, To: to}
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE status<>$6),COUNT(*) FILTER (WHERE status=$1),
COUNT(*) FILTER (WHERE status=$2),COUNT(*) FILTER (WHERE status=$3)
FROM tasks WHERE planned_date BETWEEN $4 AND $5`,
		domain.TaskCompleted, domain.TaskOverdue, domain.TaskPending, from, to, domain.TaskCancelled,
	).Scan(&st.Total, &st.Completed, &st.Overdue, &st.Pending)
	if err != nil {
		return nil, pgErr(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE planned_date BETWEEN $1 AND $2 AND status=$3`, from, to, domain.TaskCancelled).Scan(&st.Cancelled); err != nil {
		return nil, pgErr(err)
	}
	if st.Total > 0 {
		st.CompletionRate = round2(float64(st.Completed) / float64(st.Total))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT owner_id,COUNT(*),COUNT(*) FILTER (WHERE status=$1),
COUNT(*) FILTER (WHERE status=$2),COUNT(*) FILTER (WHERE status=$3)
FROM tasks WHERE planned_date BETWEEN $4 AND $5 AND status<>$6 GROUP BY owner_id ORDER BY COUNT(*) DESC`,
		domain.TaskCompleted, domain.TaskOverdue, domain.TaskPending, from, to, domain.TaskCancelled)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var ow domain.OwnerWorkload
		if err := rows.Scan(&ow.OwnerID, &ow.Total, &ow.Completed, &ow.Overdue, &ow.Pending); err != nil {
			return nil, pgErr(err)
		}
		if ow.Total > 0 {
			ow.Rate = round2(float64(ow.Completed) / float64(ow.Total))
		}
		st.OwnerWorkload = append(st.OwnerWorkload, ow)
	}
	return st, pgErr(rows.Err())
}

func ensureTags(ctx context.Context, q DBTX, names []string) (map[string]int64, error) {
	m := make(map[string]int64, len(names))
	for _, n := range names {
		if n == "" {
			continue
		}
		var id int64
		err := q.QueryRowContext(ctx,
			`INSERT INTO tags(name) VALUES($1) ON CONFLICT(name) DO UPDATE SET name=EXCLUDED.name RETURNING id`,
			n).Scan(&id)
		if err != nil {
			return nil, pgErr(err)
		}
		m[n] = id
	}
	return m, nil
}

func setEntityTags(ctx context.Context, q DBTX, kind string, id int64, names []string) error {
	table := kind + "_tags"
	col := kind + "_id"
	if _, err := q.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE %s=$1", table, col), id); err != nil {
		return pgErr(err)
	}
	ids, err := ensureTags(ctx, q, names)
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == "" {
			continue
		}
		if _, err := q.ExecContext(ctx, fmt.Sprintf("INSERT INTO %s(%s,tag_id) VALUES($1,$2) ON CONFLICT DO NOTHING", table, col), id, ids[n]); err != nil {
			return pgErr(err)
		}
	}
	return nil
}

func entityTags(ctx context.Context, q DBTX, kind string, id int64) ([]string, error) {
	table, col := kind+"_tags", kind+"_id"
	return queryNames(ctx, q, fmt.Sprintf(`SELECT g.name FROM %s x JOIN tags g ON g.id=x.tag_id WHERE x.%s=$1 ORDER BY g.name`, table, col), id)
}

func queryNames(ctx context.Context, q DBTX, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, pgErr(err)
		}
		names = append(names, n)
	}
	return names, pgErr(rows.Err())
}

func scanPatients(ctx context.Context, rows *sql.Rows) ([]domain.Patient, error) {
	var items []domain.Patient
	for rows.Next() {
		var p domain.Patient
		if err := rows.Scan(&p.ID, &p.Name, &p.Phone, &p.Gender, &p.BirthDate, &p.Notes, &p.Status,
			&p.Version, &p.CreatedAt, &p.UpdatedAt, &p.CreatedBy, &p.UpdatedBy); err != nil {
			return nil, pgErr(err)
		}
		items = append(items, p)
	}
	return items, pgErr(rows.Err())
}

func checkRows(res sql.Result, name string) error {
	if n, _ := res.RowsAffected(); n == 0 {
		return errs.Conflict("%s was modified by another user (version mismatch)", name)
	}
	return nil
}

// notFoundOrConflict distinguishes a missing row (404) from a version/status
// mismatch (409) after an UPDATE affected zero rows.
func notFoundOrConflict(ctx context.Context, q DBTX, table, col string, id int64, name string) error {
	var exists bool
	err := q.QueryRowContext(ctx, fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE %s=$1)", table, col), id).Scan(&exists)
	if err != nil {
		return pgErr(err)
	}
	if !exists {
		return errs.NotFound("%s %d not found", name, id)
	}
	return errs.Conflict("%s was modified, archived, or version mismatch", name)
}

func itoa(n int) string        { return fmt.Sprintf("%d", n) }
func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

func normalizePaging(page, perPage int) (int, int) {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = domain.DefaultPerPage
	}
	if perPage > domain.MaxPerPage {
		perPage = domain.MaxPerPage
	}
	return page, perPage
}
