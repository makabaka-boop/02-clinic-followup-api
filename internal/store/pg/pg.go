// Package pg implements domain.Store against PostgreSQL. All atomic business
// operations (creating a plan together with its generated tasks, completing a
// task together with its record) run inside a single database transaction.
// Updates use optimistic concurrency via a version column.
package pg

import (
	"context"
	"database/sql"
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
notes=$5,status=COALESCE(NULLIF($6,''),status),updated_by=$7,updated_at=now(),version=version+1
WHERE id=$8 AND version=$9 AND status<>$10
RETURNING version,updated_at`,
			p.Name, p.Phone, p.Gender, p.BirthDate, p.Notes, p.Status, p.UpdatedBy, p.ID, p.Version, domain.StatusArchived,
		).Scan(&p.Version, &p.UpdatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Conflict("patient was modified by another user (version mismatch)")
			}
			return pgErr(err)
		}
		if err := setEntityTags(ctx, q, "patient", p.ID, p.Tags); err != nil {
			return err
		}
		if p.Status == domain.StatusArchived {
			if _, err := q.ExecContext(ctx, `UPDATE plans SET status=$1,updated_by=$2,updated_at=now(),version=version+1 WHERE patient_id=$3 AND status<>$1`, domain.StatusArchived, p.UpdatedBy, p.ID); err != nil {
				return pgErr(err)
			}
			if _, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1 WHERE patient_id=$2 AND status NOT IN ($1,$3)`, domain.TaskCancelled, p.ID, domain.TaskCompleted); err != nil {
				return pgErr(err)
			}
		}
		return nil
	})
}

func (s *Store) ArchivePatient(ctx context.Context, id int64, version int, op string) error {
	return s.inTx(ctx, func(q DBTX) error {
		res, err := q.ExecContext(ctx, `UPDATE patients SET status=$1,updated_by=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`, domain.StatusArchived, op, id, version)
		if err != nil {
			return pgErr(err)
		}
		if err := checkRows(res, "patient"); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE plans SET status=$1,updated_by=$2,updated_at=now(),version=version+1
WHERE patient_id=$3 AND status<>$1`, domain.StatusArchived, op, id); err != nil {
			return pgErr(err)
		}
		_, err = q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1
WHERE patient_id=$2 AND status NOT IN ($1,$3)`, domain.TaskCancelled, id, domain.TaskCompleted)
		return pgErr(err)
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
	for k := range items {
		items[k].Tags, err = entityTags(ctx, s.db, "patient", items[k].ID)
		if err != nil {
			return nil, 0, err
		}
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
	tags, err := planTags(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	p.Tags = tags
	return p, nil
}

func (s *Store) UpdatePlan(ctx context.Context, p *domain.Plan, generated []domain.Task) error {
	return s.inTx(ctx, func(q DBTX) error {
		err := q.QueryRowContext(ctx, `UPDATE plans SET name=$1,interval_days=$2,start_date=$3,end_date=$4,
owner_id=$5,notes=$6,updated_by=$7,updated_at=now(),version=version+1 WHERE id=$8 AND version=$9 AND status=$10
RETURNING id,patient_id,name,interval_days,start_date,end_date,owner_id,status,notes,version,created_at,updated_at,created_by,updated_by`,
			p.Name, p.IntervalDays, p.StartDate, p.EndDate, p.OwnerID, p.Notes, p.UpdatedBy,
			p.ID, p.Version, domain.StatusActive,
		).Scan(&p.ID, &p.PatientID, &p.Name, &p.IntervalDays, &p.StartDate, &p.EndDate, &p.OwnerID,
			&p.Status, &p.Notes, &p.Version, &p.CreatedAt, &p.UpdatedAt, &p.CreatedBy, &p.UpdatedBy)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Conflict("plan was modified, archived, or version mismatch")
			}
			return pgErr(err)
		}

		rows, err := q.QueryContext(ctx, `SELECT id,planned_date,status FROM tasks WHERE plan_id=$1 ORDER BY planned_date,id FOR UPDATE`, p.ID)
		if err != nil {
			return pgErr(err)
		}
		type existingTask struct {
			id     int64
			date   time.Time
			status string
		}
		var mutable []existingTask
		completedDates := map[string]bool{}
		for rows.Next() {
			var t existingTask
			if err := rows.Scan(&t.id, &t.date, &t.status); err != nil {
				rows.Close()
				return pgErr(err)
			}
			if t.status == domain.TaskCompleted {
				completedDates[t.date.Format("2006-01-02")] = true
			} else if t.status != domain.TaskCancelled {
				mutable = append(mutable, t)
			}
		}
		if err := rows.Close(); err != nil {
			return pgErr(err)
		}
		var desired []domain.Task
		for _, t := range generated {
			key := t.PlannedDate.Format("2006-01-02")
			if completedDates[key] {
				delete(completedDates, key)
				continue
			}
			desired = append(desired, t)
		}
		n := len(mutable)
		if len(desired) < n {
			n = len(desired)
		}
		for i := 0; i < n; i++ {
			if _, err := q.ExecContext(ctx, `UPDATE tasks SET planned_date=$1,owner_id=$2,status=$3,updated_at=now(),version=version+1 WHERE id=$4`, desired[i].PlannedDate, p.OwnerID, domain.TaskPending, mutable[i].id); err != nil {
				return pgErr(err)
			}
		}
		for _, t := range mutable[n:] {
			if _, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1 WHERE id=$2`, domain.TaskCancelled, t.id); err != nil {
				return pgErr(err)
			}
		}
		for _, src := range desired[n:] {
			var id int64
			if err := q.QueryRowContext(ctx, `INSERT INTO tasks(plan_id,patient_id,owner_id,planned_date,status) VALUES($1,$2,$3,$4,$5) RETURNING id`, p.ID, p.PatientID, p.OwnerID, src.PlannedDate, domain.TaskPending).Scan(&id); err != nil {
				return pgErr(err)
			}
			if err := setEntityTags(ctx, q, "task", id, p.Tags); err != nil {
				return err
			}
		}
		allRows, err := q.QueryContext(ctx, `SELECT id FROM tasks WHERE plan_id=$1`, p.ID)
		if err != nil {
			return pgErr(err)
		}
		var ids []int64
		for allRows.Next() {
			var id int64
			if err := allRows.Scan(&id); err != nil {
				allRows.Close()
				return pgErr(err)
			}
			ids = append(ids, id)
		}
		if err := allRows.Close(); err != nil {
			return pgErr(err)
		}
		for _, id := range ids {
			if err := setEntityTags(ctx, q, "task", id, p.Tags); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ArchivePlan(ctx context.Context, id int64, version int, op string) error {
	return s.inTx(ctx, func(q DBTX) error {
		res, err := q.ExecContext(ctx, `UPDATE plans SET status=$1,updated_by=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`, domain.StatusArchived, op, id, version)
		if err != nil {
			return pgErr(err)
		}
		if err := checkRows(res, "plan"); err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, `UPDATE tasks SET status=$1,updated_at=now(),version=version+1
WHERE plan_id=$2 AND status NOT IN ($1,$3)`, domain.TaskCancelled, id, domain.TaskCompleted)
		return pgErr(err)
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
	for k := range items {
		items[k].Tags, err = planTags(ctx, s.db, items[k].ID)
		if err != nil {
			return nil, 0, err
		}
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
		where = append(where, fmt.Sprintf(
			"t.id IN (SELECT tt.task_id FROM task_tags tt JOIN tags g ON g.id=tt.tag_id WHERE g.name IN (%s) GROUP BY tt.task_id HAVING COUNT(DISTINCT g.name)=%d)",
			strings.Join(ph, ","), len(f.Tags)))
	}
	if f.HasOpenAlert {
		where = append(where, "t.id IN (SELECT a.task_id FROM alerts a WHERE a.status IN ('pending','acknowledged'))")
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

func (s *Store) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record, metrics []domain.MetricValue, alerts []domain.Alert) error {
	return s.inTx(ctx, func(q DBTX) error {
		var patientID int64
		var status, planStatus, patientStatus string
		err := q.QueryRowContext(ctx, `SELECT t.patient_id,t.status,p.status,pa.status FROM tasks t
JOIN plans p ON p.id=t.plan_id JOIN patients pa ON pa.id=t.patient_id WHERE t.id=$1 FOR UPDATE OF t`, taskID).Scan(&patientID, &status, &planStatus, &patientStatus)
		if err != nil {
			return pgErr(err)
		}
		if status != domain.TaskPending && status != domain.TaskOverdue {
			return errs.Conflict("task in status %s cannot be completed", status)
		}
		if planStatus != domain.StatusActive || patientStatus != domain.StatusActive {
			return errs.Conflict("task belongs to an archived patient or plan")
		}
		err = q.QueryRowContext(ctx, `INSERT INTO records (task_id,result,contact_method,next_suggestion,created_by)
VALUES ($1,$2,$3,$4,$5) RETURNING id,created_at`,
			taskID, rec.Result, rec.ContactMethod, rec.NextSuggestion, rec.CreatedBy,
		).Scan(&rec.ID, &rec.CreatedAt)
		if err != nil {
			return pgErr(err)
		}
		for k := range metrics {
			mv := metrics[k]
			if _, err := q.ExecContext(ctx, `INSERT INTO task_metrics (task_id,record_id,patient_id,metric,value)
VALUES ($1,$2,$3,$4,$5)`, taskID, rec.ID, patientID, mv.Metric, mv.Value); err != nil {
				return pgErr(err)
			}
		}
		res, err := q.ExecContext(ctx, `UPDATE tasks SET status=$1,completed_at=now(),record_id=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`,
			domain.TaskCompleted, rec.ID, taskID, version)
		if err != nil {
			return pgErr(err)
		}
		if err := checkRows(res, "task"); err != nil {
			return err
		}
		for k := range alerts {
			a := &alerts[k]
			a.PatientID = patientID
			a.TaskID = taskID
			a.RecordID = &rec.ID
			a.Status = domain.AlertPending
			a.CreatedBy = rec.CreatedBy
			err := q.QueryRowContext(ctx, `INSERT INTO alerts
(patient_id,task_id,record_id,metric,rule_id,value,level,status,message,created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id,version,created_at,updated_at`,
				a.PatientID, a.TaskID, rec.ID, a.Metric, a.RuleID, a.Value, a.Level, a.Status, a.Message, a.CreatedBy,
			).Scan(&a.ID, &a.Version, &a.CreatedAt, &a.UpdatedAt)
			if err != nil {
				return pgErr(err)
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO alert_logs
(alert_id,action,from_status,to_status,from_level,to_level,operator,note) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
				a.ID, domain.AlertActionCreated, "", domain.AlertPending, "", a.Level, a.CreatedBy, ""); err != nil {
				return pgErr(err)
			}
		}
		return nil
	})
}

func (s *Store) BatchMarkOverdue(ctx context.Context, cutoff time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks t SET status=$1,updated_at=now(),version=t.version+1
FROM plans p,patients pa WHERE t.plan_id=p.id AND t.patient_id=pa.id AND t.status=$2 AND t.planned_date<$3
AND p.status=$4 AND pa.status=$4`,
		domain.TaskOverdue, domain.TaskPending, cutoff, domain.StatusActive)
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
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(*) FILTER (WHERE status=$1),
COUNT(*) FILTER (WHERE status=$2),COUNT(*) FILTER (WHERE status=$3)
FROM tasks WHERE planned_date BETWEEN $4 AND $5 AND status<>$6`,
		domain.TaskCompleted, domain.TaskOverdue, domain.TaskPending, from, to, domain.TaskCancelled,
	).Scan(&st.Total, &st.Completed, &st.Overdue, &st.Pending)
	if err != nil {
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

func planTags(ctx context.Context, q DBTX, planID int64) ([]string, error) {
	return queryNames(ctx, q, `SELECT DISTINCT g.name FROM task_tags tt JOIN tags g ON g.id=tt.tag_id
JOIN tasks t ON t.id=tt.task_id WHERE t.plan_id=$1 ORDER BY g.name`, planID)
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

// --- metric rules -------------------------------------------------------

func (s *Store) CreateMetricRule(ctx context.Context, r *domain.MetricRule) error {
	err := s.db.QueryRowContext(ctx, `INSERT INTO metric_rules
(metric,name,unit,low_threshold,medium_threshold,high_threshold,enabled,created_by,updated_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
RETURNING id,version,created_at,updated_at`,
		r.Metric, r.Name, r.Unit, r.LowThreshold, r.MediumThreshold, r.HighThreshold, r.Enabled, r.CreatedBy, r.UpdatedBy,
	).Scan(&r.ID, &r.Version, &r.CreatedAt, &r.UpdatedAt)
	return pgErr(err)
}

func (s *Store) GetMetricRule(ctx context.Context, id int64) (*domain.MetricRule, error) {
	r := &domain.MetricRule{}
	err := s.db.QueryRowContext(ctx, `SELECT id,metric,name,unit,low_threshold,medium_threshold,high_threshold,
enabled,version,created_at,updated_at,created_by,updated_by FROM metric_rules WHERE id=$1`, id).Scan(
		&r.ID, &r.Metric, &r.Name, &r.Unit, &r.LowThreshold, &r.MediumThreshold, &r.HighThreshold,
		&r.Enabled, &r.Version, &r.CreatedAt, &r.UpdatedAt, &r.CreatedBy, &r.UpdatedBy)
	if err != nil {
		return nil, pgErr(err)
	}
	return r, nil
}

func (s *Store) UpdateMetricRule(ctx context.Context, r *domain.MetricRule) error {
	err := s.db.QueryRowContext(ctx, `UPDATE metric_rules SET metric=$1,name=$2,unit=$3,low_threshold=$4,
medium_threshold=$5,high_threshold=$6,enabled=$7,updated_by=$8,updated_at=now(),version=version+1
WHERE id=$9 AND version=$10 RETURNING version,updated_at`,
		r.Metric, r.Name, r.Unit, r.LowThreshold, r.MediumThreshold, r.HighThreshold, r.Enabled,
		r.UpdatedBy, r.ID, r.Version,
	).Scan(&r.Version, &r.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errs.Conflict("metric rule was modified by another user (version mismatch)")
		}
		return pgErr(err)
	}
	return nil
}

func (s *Store) ListMetricRules(ctx context.Context, f domain.MetricRuleFilter) ([]domain.MetricRule, int, error) {
	f.Page, f.PerPage = normalizePaging(f.Page, f.PerPage)
	where, args := []string{"1=1"}, []any{}
	i := 1
	if f.Metric != "" {
		where = append(where, fmt.Sprintf("metric=$%d", i))
		args = append(args, f.Metric)
		i++
	}
	if f.Enabled == "true" || f.Enabled == "false" {
		where = append(where, fmt.Sprintf("enabled=$%d", i))
		args = append(args, f.Enabled == "true")
		i++
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM metric_rules WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT id,metric,name,unit,low_threshold,medium_threshold,high_threshold,
enabled,version,created_at,updated_at,created_by,updated_by FROM metric_rules WHERE `+whereSQL+`
ORDER BY id ASC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	var items []domain.MetricRule
	for rows.Next() {
		var r domain.MetricRule
		if err := rows.Scan(&r.ID, &r.Metric, &r.Name, &r.Unit, &r.LowThreshold, &r.MediumThreshold, &r.HighThreshold,
			&r.Enabled, &r.Version, &r.CreatedAt, &r.UpdatedAt, &r.CreatedBy, &r.UpdatedBy); err != nil {
			return nil, 0, pgErr(err)
		}
		items = append(items, r)
	}
	return items, total, pgErr(rows.Err())
}

func (s *Store) ListEnabledMetricRules(ctx context.Context) ([]domain.MetricRule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,metric,name,unit,low_threshold,medium_threshold,high_threshold,
enabled,version,created_at,updated_at,created_by,updated_by FROM metric_rules WHERE enabled=true ORDER BY id ASC`)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var items []domain.MetricRule
	for rows.Next() {
		var r domain.MetricRule
		if err := rows.Scan(&r.ID, &r.Metric, &r.Name, &r.Unit, &r.LowThreshold, &r.MediumThreshold, &r.HighThreshold,
			&r.Enabled, &r.Version, &r.CreatedAt, &r.UpdatedAt, &r.CreatedBy, &r.UpdatedBy); err != nil {
			return nil, pgErr(err)
		}
		items = append(items, r)
	}
	return items, pgErr(rows.Err())
}

// --- alerts & risk ------------------------------------------------------

func (s *Store) ListAlerts(ctx context.Context, f domain.AlertFilter) ([]domain.Alert, int, error) {
	f.Page, f.PerPage = normalizePaging(f.Page, f.PerPage)
	where, args := []string{"1=1"}, []any{}
	i := 1
	if f.PatientID != 0 {
		where = append(where, fmt.Sprintf("a.patient_id=$%d", i))
		args = append(args, f.PatientID)
		i++
	}
	if f.TaskID != 0 {
		where = append(where, fmt.Sprintf("a.task_id=$%d", i))
		args = append(args, f.TaskID)
		i++
	}
	if f.Level != "" {
		where = append(where, fmt.Sprintf("a.level=$%d", i))
		args = append(args, f.Level)
		i++
	}
	if f.Status != "" {
		where = append(where, fmt.Sprintf("a.status=$%d", i))
		args = append(args, f.Status)
		i++
	}
	if !f.From.IsZero() {
		where = append(where, fmt.Sprintf("a.created_at>=$%d", i))
		args = append(args, f.From)
		i++
	}
	if !f.To.IsZero() {
		where = append(where, fmt.Sprintf("a.created_at<=$%d", i))
		args = append(args, f.To)
		i++
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM alerts a WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.patient_id,a.task_id,a.record_id,a.metric,a.rule_id,a.value,
a.level,a.status,a.message,a.version,a.created_at,a.updated_at,a.acknowledged_at,a.resolved_at,a.created_by
FROM alerts a WHERE `+whereSQL+` ORDER BY a.id DESC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Alert
	for rows.Next() {
		var a domain.Alert
		if err := rows.Scan(&a.ID, &a.PatientID, &a.TaskID, &a.RecordID, &a.Metric, &a.RuleID, &a.Value,
			&a.Level, &a.Status, &a.Message, &a.Version, &a.CreatedAt, &a.UpdatedAt, &a.AcknowledgedAt, &a.ResolvedAt, &a.CreatedBy); err != nil {
			return nil, 0, pgErr(err)
		}
		items = append(items, a)
	}
	return items, total, pgErr(rows.Err())
}

func (s *Store) GetAlert(ctx context.Context, id int64) (*domain.Alert, error) {
	a := &domain.Alert{}
	err := s.db.QueryRowContext(ctx, `SELECT id,patient_id,task_id,record_id,metric,rule_id,value,level,status,message,
version,created_at,updated_at,acknowledged_at,resolved_at,created_by FROM alerts WHERE id=$1`, id).Scan(
		&a.ID, &a.PatientID, &a.TaskID, &a.RecordID, &a.Metric, &a.RuleID, &a.Value, &a.Level, &a.Status, &a.Message,
		&a.Version, &a.CreatedAt, &a.UpdatedAt, &a.AcknowledgedAt, &a.ResolvedAt, &a.CreatedBy)
	if err != nil {
		return nil, pgErr(err)
	}
	return a, nil
}

// transitionAlert performs a pending->acknowledged or acknowledged->resolved
// transition inside a transaction, enforcing the state machine and an
// optimistic version check, then appends an audit log entry.
func (s *Store) transitionAlert(ctx context.Context, id int64, version int, op, note, wantStatus, toStatus, action string) error {
	return s.inTx(ctx, func(q DBTX) error {
		var prevStatus, prevLevel string
		err := q.QueryRowContext(ctx, `SELECT status,level FROM alerts WHERE id=$1 FOR UPDATE`, id).Scan(&prevStatus, &prevLevel)
		if err != nil {
			return pgErr(err)
		}
		if prevStatus != wantStatus {
			return errs.Conflict("alert %d is %s; cannot %s (expected %s)", id, prevStatus, action, wantStatus)
		}
		var tsExpr string
		switch toStatus {
		case domain.AlertAcknowledged:
			tsExpr = "acknowledged_at=now()"
		case domain.AlertResolved:
			tsExpr = "resolved_at=now()"
		}
		res, err := q.ExecContext(ctx, `UPDATE alerts SET status=$1,`+tsExpr+`,version=version+1,updated_at=now()
WHERE id=$2 AND version=$3 AND status=$4`,
			toStatus, id, version, wantStatus)
		if err != nil {
			return pgErr(err)
		}
		if err := checkRows(res, "alert"); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO alert_logs
(alert_id,action,from_status,to_status,from_level,to_level,operator,note) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			id, action, prevStatus, toStatus, prevLevel, prevLevel, op, note); err != nil {
			return pgErr(err)
		}
		return nil
	})
}

func (s *Store) AcknowledgeAlert(ctx context.Context, id int64, version int, op, note string) error {
	return s.transitionAlert(ctx, id, version, op, note, domain.AlertPending, domain.AlertAcknowledged, domain.AlertActionAcknowledged)
}

func (s *Store) ResolveAlert(ctx context.Context, id int64, version int, op, note string) error {
	return s.transitionAlert(ctx, id, version, op, note, domain.AlertAcknowledged, domain.AlertResolved, domain.AlertActionResolved)
}

func (s *Store) ListAlertLogs(ctx context.Context, alertID int64) ([]domain.AlertLog, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM alerts WHERE id=$1)`, alertID).Scan(&exists); err != nil {
		return nil, pgErr(err)
	}
	if !exists {
		return nil, errs.NotFound("alert %d not found", alertID)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,alert_id,action,from_status,to_status,from_level,to_level,operator,note,created_at
FROM alert_logs WHERE alert_id=$1 ORDER BY id ASC`, alertID)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var items []domain.AlertLog
	for rows.Next() {
		var l domain.AlertLog
		if err := rows.Scan(&l.ID, &l.AlertID, &l.Action, &l.FromStatus, &l.ToStatus, &l.FromLevel, &l.ToLevel, &l.Operator, &l.Note, &l.CreatedAt); err != nil {
			return nil, pgErr(err)
		}
		items = append(items, l)
	}
	return items, pgErr(rows.Err())
}

func (s *Store) RiskStats(ctx context.Context, f domain.RiskStatsFilter) (*domain.RiskStats, error) {
	where, args := []string{"1=1"}, []any{}
	i := 1
	if f.PatientID != 0 {
		where = append(where, fmt.Sprintf("patient_id=$%d", i))
		args = append(args, f.PatientID)
		i++
	}
	if !f.From.IsZero() {
		where = append(where, fmt.Sprintf("created_at>=$%d", i))
		args = append(args, f.From)
		i++
	}
	if !f.To.IsZero() {
		where = append(where, fmt.Sprintf("created_at<=$%d", i))
		args = append(args, f.To)
		i++
	}
	whereSQL := strings.Join(where, " AND ")
	st := &domain.RiskStats{PatientID: f.PatientID, From: f.From, To: f.To}
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),
COUNT(*) FILTER (WHERE status='pending'),
COUNT(*) FILTER (WHERE status='acknowledged'),
COUNT(*) FILTER (WHERE status='resolved')
FROM alerts WHERE `+whereSQL,
		args...,
	).Scan(&st.Total, &st.Pending, &st.Acknowledged, &st.Resolved)
	if err != nil {
		return nil, pgErr(err)
	}
	st.Unprocessed = st.Pending + st.Acknowledged

	rows, err := s.db.QueryContext(ctx, `SELECT level,COUNT(*) FROM alerts WHERE `+
		whereSQL+` GROUP BY level ORDER BY level ASC`, args...)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var lc domain.LevelCount
		if err := rows.Scan(&lc.Level, &lc.Count); err != nil {
			return nil, pgErr(err)
		}
		st.ByLevel = append(st.ByLevel, lc)
	}
	return st, pgErr(rows.Err())
}

func (s *Store) PatientRiskSummary(ctx context.Context, patientID int64) (*domain.RiskSummary, error) {
	rs := &domain.RiskSummary{PatientID: patientID}
	rows, err := s.db.QueryContext(ctx, `SELECT level,COUNT(*) FROM alerts
WHERE patient_id=$1 AND status IN ('pending','acknowledged') GROUP BY level`, patientID)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var level string
		var n int
		if err := rows.Scan(&level, &n); err != nil {
			return nil, pgErr(err)
		}
		rs.OpenCount += n
		switch level {
		case domain.AlertHigh:
			rs.HighOpenCount = n
		case domain.AlertMedium:
			rs.MediumOpenCount = n
		case domain.AlertLow:
			rs.LowOpenCount = n
		}
	}
	if err := pgErr(rows.Err()); err != nil {
		return nil, err
	}
	rs.HighestOpenLevel = highestLevel(rs.HighOpenCount, rs.MediumOpenCount, rs.LowOpenCount)
	return rs, nil
}

func highestLevel(high, medium, low int) string {
	switch {
	case high > 0:
		return domain.AlertHigh
	case medium > 0:
		return domain.AlertMedium
	case low > 0:
		return domain.AlertLow
	}
	return ""
}
