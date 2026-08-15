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
		// status is governed by the archive endpoint; a PATCH that omits it
		// must not clobber the existing value. Archived patients are immutable.
		err := q.QueryRowContext(ctx, `UPDATE patients SET name=$1,phone=$2,gender=$3,birth_date=$4,
notes=$5,status=COALESCE(NULLIF($6,''),status),updated_by=$7,updated_at=now(),version=version+1
WHERE id=$8 AND version=$9 AND status<>$10
RETURNING status,version,updated_at`,
			p.Name, p.Phone, p.Gender, p.BirthDate, p.Notes, p.Status, p.UpdatedBy, p.ID, p.Version,
			domain.StatusArchived,
		).Scan(&p.Status, &p.Version, &p.UpdatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Conflict("patient was modified, archived, or version mismatch")
			}
			return pgErr(err)
		}
		return setEntityTags(ctx, q, "patient", p.ID, p.Tags)
	})
}

func (s *Store) ArchivePatient(ctx context.Context, id int64, version int, op string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE patients SET status=$1,updated_by=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`,
		domain.StatusArchived, op, id, version)
	if err != nil {
		return pgErr(err)
	}
	return checkRows(res, "patient")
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
	// Hydrate tags for the current page so list responses match detail views.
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

func (s *Store) UpdatePlanWithTasks(ctx context.Context, p *domain.Plan, tasks []domain.Task) error {
	return s.inTx(ctx, func(q DBTX) error {
		var oldStart, oldEnd time.Time
		var oldInterval int
		if err := q.QueryRowContext(ctx, `SELECT start_date,end_date,interval_days FROM plans WHERE id=$1`, p.ID).
			Scan(&oldStart, &oldEnd, &oldInterval); err != nil {
			return pgErr(err)
		}
		err := q.QueryRowContext(ctx, `UPDATE plans SET name=$1,interval_days=$2,start_date=$3,end_date=$4,
owner_id=$5,notes=$6,updated_by=$7,updated_at=now(),version=version+1 WHERE id=$8 AND version=$9 AND status<>$10
RETURNING version,updated_at`,
			p.Name, p.IntervalDays, p.StartDate, p.EndDate, p.OwnerID, p.Notes, p.UpdatedBy,
			p.ID, p.Version, domain.StatusArchived,
		).Scan(&p.Version, &p.UpdatedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errs.Conflict("plan was modified, archived, or version mismatch")
			}
			return pgErr(err)
		}
		// Push the new owner to every non-completed task so assignments stay in sync.
		if _, err := q.ExecContext(ctx, `UPDATE tasks SET owner_id=$1,updated_at=now(),version=version+1
WHERE plan_id=$2 AND status<>$3`, p.OwnerID, p.ID, domain.TaskCompleted); err != nil {
			return pgErr(err)
		}
		dateChanged := !sameDay(oldStart, p.StartDate) || !sameDay(oldEnd, p.EndDate) || oldInterval != p.IntervalDays
		if dateChanged {
			// Regenerate pending tasks while preserving completed ones as history.
			// Sever pending retry links first so the self-referential source_task_id
			// FK (ON DELETE RESTRICT) does not block removal of the old tasks.
			if _, err := q.ExecContext(ctx, `UPDATE tasks SET source_task_id=NULL
WHERE plan_id=$1 AND status<>$2`, p.ID, domain.TaskCompleted); err != nil {
				return pgErr(err)
			}
			if _, err := q.ExecContext(ctx, `DELETE FROM task_tags WHERE task_id IN
(SELECT id FROM tasks WHERE plan_id=$1 AND status<>$2)`, p.ID, domain.TaskCompleted); err != nil {
				return pgErr(err)
			}
			if _, err := q.ExecContext(ctx, `DELETE FROM tasks WHERE plan_id=$1 AND status<>$2`,
				p.ID, domain.TaskCompleted); err != nil {
				return pgErr(err)
			}
			for k := range tasks {
				t := &tasks[k]
				t.PlanID, t.PatientID, t.OwnerID = p.ID, p.PatientID, p.OwnerID
				if err := q.QueryRowContext(ctx, `INSERT INTO tasks (plan_id,patient_id,owner_id,planned_date,status)
VALUES ($1,$2,$3,$4,$5) RETURNING id,version,created_at,updated_at`,
					t.PlanID, t.PatientID, t.OwnerID, t.PlannedDate, t.Status,
				).Scan(&t.ID, &t.Version, &t.CreatedAt, &t.UpdatedAt); err != nil {
					return pgErr(err)
				}
				if len(p.Tags) > 0 {
					if err := setEntityTags(ctx, q, "task", t.ID, p.Tags); err != nil {
						return err
					}
				}
			}
		} else {
			// Re-sync tags on non-completed tasks (completed tasks keep their history).
			rows, err := q.QueryContext(ctx, `SELECT id FROM tasks WHERE plan_id=$1 AND status<>$2`,
				p.ID, domain.TaskCompleted)
			if err != nil {
				return pgErr(err)
			}
			var ids []int64
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return pgErr(err)
				}
				ids = append(ids, id)
			}
			rows.Close()
			if err := pgErr(rows.Err()); err != nil {
				return err
			}
			for _, id := range ids {
				if err := setEntityTags(ctx, q, "task", id, p.Tags); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func sameDay(a, b time.Time) bool {
	a, b = truncateUTC(a), truncateUTC(b)
	return a.Equal(b)
}

func truncateUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func (s *Store) ArchivePlan(ctx context.Context, id int64, version int, op string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE plans SET status=$1,updated_by=$2,updated_at=now(),
version=version+1 WHERE id=$3 AND version=$4 AND status<>$1`,
		domain.StatusArchived, op, id, version)
	if err != nil {
		return pgErr(err)
	}
	return checkRows(res, "plan")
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
	// Hydrate tags for the current page so list responses match detail views.
	for k := range items {
		tags, err := planTags(ctx, s.db, items[k].ID)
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
	record_id,version,created_at,updated_at,COALESCE(source_task_id,0),retry_sequence,COALESCE(followup_task_id,0) FROM tasks WHERE id=$1`, id).Scan(
		&t.ID, &t.PlanID, &t.PatientID, &t.OwnerID, &t.PlannedDate, &t.Status,
		&t.CompletedAt, &t.RecordID, &t.Version, &t.CreatedAt, &t.UpdatedAt, &t.SourceTaskID, &t.RetrySequence, &t.FollowupTaskID)
	if err != nil {
		return nil, pgErr(err)
	}
	tags, err := entityTags(ctx, s.db, "task", id)
	if err != nil {
		return nil, err
	}
	t.Tags = tags
	// Source/follow-up IDs are returned directly; recursive hydration would
	// create cycles between parent and child tasks.
	var tr domain.TransferLog
	if e := s.db.QueryRowContext(ctx, `SELECT id,task_id,from_owner_id,to_owner_id,reason,operator,created_at FROM task_transfers WHERE task_id=$1 ORDER BY id DESC LIMIT 1`, id).Scan(&tr.ID, &tr.TaskID, &tr.FromOwnerID, &tr.ToOwnerID, &tr.Reason, &tr.Operator, &tr.CreatedAt); e == nil {
		t.LastTransfer = &tr
	}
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
	if f.RetryOnly {
		where = append(where, "t.retry_sequence>0")
	}
	if !f.PlannedFrom.IsZero() {
		where = append(where, fmt.Sprintf("t.planned_date>=$%d", i))
		args = append(args, f.PlannedFrom)
		i++
	}
	if !f.PlannedTo.IsZero() {
		// End date is inclusive for both normal and retry-only listings so
		// tasks planned on that day are not dropped.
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
		// A task must carry ALL requested tags (combination filter), not any of them.
		where = append(where, fmt.Sprintf(
			"t.id IN (SELECT tt.task_id FROM task_tags tt JOIN tags g ON g.id=tt.tag_id WHERE g.name IN (%s) GROUP BY tt.task_id HAVING COUNT(*)=%d)",
			strings.Join(ph, ","), len(f.Tags)))
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks t WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT t.id,t.plan_id,t.patient_id,t.owner_id,t.planned_date,t.status,
	t.completed_at,t.record_id,t.version,t.created_at,t.updated_at,COALESCE(t.source_task_id,0),t.retry_sequence,COALESCE(t.followup_task_id,0) FROM tasks t WHERE `+whereSQL+`
ORDER BY t.planned_date ASC,t.id ASC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Task
	for rows.Next() {
		var t domain.Task
		if err := rows.Scan(&t.ID, &t.PlanID, &t.PatientID, &t.OwnerID, &t.PlannedDate, &t.Status,
			&t.CompletedAt, &t.RecordID, &t.Version, &t.CreatedAt, &t.UpdatedAt, &t.SourceTaskID, &t.RetrySequence, &t.FollowupTaskID); err != nil {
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
	return s.CompleteTaskWithOutcome(ctx, taskID, version, rec, nil)
}

func (s *Store) CompleteTaskWithOutcome(ctx context.Context, taskID int64, version int, rec *domain.Record, retryDate *time.Time) error {
	return s.inTx(ctx, func(q DBTX) error {
		var status, owner string
		var seq int
		err := q.QueryRowContext(ctx, `SELECT status,owner_id,retry_sequence FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status, &owner, &seq)
		if err != nil {
			return pgErr(err)
		}
		if status == domain.TaskCompleted {
			return errs.Conflict("task already completed; duplicate submission rejected")
		}
		// Persist the scheduled retry date from the outcome; keep the record
		// struct in sync so callers see the same value that was stored.
		rec.RetryDate = retryDate
		err = q.QueryRowContext(ctx, `INSERT INTO records (task_id,result,contact_method,next_suggestion,retry_date,created_by)
VALUES ($1,$2,$3,$4,$5,$6) RETURNING id,created_at`,
			taskID, rec.Result, rec.ContactMethod, rec.NextSuggestion, rec.RetryDate, rec.CreatedBy,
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
		if err := checkRows(res, "task"); err != nil {
			return err
		}
		if rec.Result == domain.ResultNoAnswer && retryDate != nil {
			var nextID int64
			err = q.QueryRowContext(ctx, `INSERT INTO tasks(plan_id,patient_id,owner_id,planned_date,status,source_task_id,retry_sequence)
SELECT plan_id,patient_id,owner_id,$1,$2,id,retry_sequence+1 FROM tasks WHERE id=$3 RETURNING id`, *retryDate, domain.TaskPending, taskID).Scan(&nextID)
			if err != nil {
				return pgErr(err)
			}
			_, err = q.ExecContext(ctx, `UPDATE tasks SET followup_task_id=$1 WHERE id=$2`, nextID, taskID)
			if err != nil {
				return pgErr(err)
			}
			// Inherit the source task's tags so retry tasks are discoverable by tag.
			sourceTags, err := entityTags(ctx, q, "task", taskID)
			if err != nil {
				return err
			}
			if len(sourceTags) > 0 {
				if err := setEntityTags(ctx, q, "task", nextID, sourceTags); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Store) ListRetryChain(ctx context.Context, taskID int64) ([]domain.Task, error) {
	// Walk from the given task up to the chain root, then recurse forward
	// through follow-up tasks so the full history is returned regardless of
	// which node in the chain was queried.
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE
upward AS (
	SELECT id,plan_id,patient_id,owner_id,planned_date,status,completed_at,record_id,version,created_at,updated_at,COALESCE(source_task_id,0) AS source_task_id,retry_sequence,COALESCE(followup_task_id,0) AS followup_task_id
	FROM tasks WHERE id=$1
	UNION ALL
	SELECT t.id,t.plan_id,t.patient_id,t.owner_id,t.planned_date,t.status,t.completed_at,t.record_id,t.version,t.created_at,t.updated_at,COALESCE(t.source_task_id,0),t.retry_sequence,COALESCE(t.followup_task_id,0)
	FROM tasks t JOIN upward u ON t.id=u.source_task_id
),
root AS (SELECT * FROM upward WHERE source_task_id=0),
chain AS (
	SELECT * FROM root
	UNION ALL
	SELECT t.id,t.plan_id,t.patient_id,t.owner_id,t.planned_date,t.status,t.completed_at,t.record_id,t.version,t.created_at,t.updated_at,COALESCE(t.source_task_id,0),t.retry_sequence,COALESCE(t.followup_task_id,0)
	FROM tasks t JOIN chain c ON t.source_task_id=c.id
)
SELECT id,plan_id,patient_id,owner_id,planned_date,status,completed_at,record_id,version,created_at,updated_at,source_task_id,retry_sequence,followup_task_id FROM chain ORDER BY retry_sequence`, taskID)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var out []domain.Task
	for rows.Next() {
		var t domain.Task
		if err := rows.Scan(&t.ID, &t.PlanID, &t.PatientID, &t.OwnerID, &t.PlannedDate, &t.Status, &t.CompletedAt, &t.RecordID, &t.Version, &t.CreatedAt, &t.UpdatedAt, &t.SourceTaskID, &t.RetrySequence, &t.FollowupTaskID); err != nil {
			return nil, pgErr(err)
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, errs.NotFound("task %d not found", taskID)
	}
	return out, pgErr(rows.Err())
}

func (s *Store) ReassignTask(ctx context.Context, taskID int64, version int, toOwner, reason, operator string) (*domain.TransferLog, error) {
	var out domain.TransferLog
	err := s.inTx(ctx, func(q DBTX) error {
		var from string
		var status string
		if err := q.QueryRowContext(ctx, `SELECT owner_id,status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&from, &status); err != nil {
			return pgErr(err)
		}
		if status != domain.TaskPending && status != domain.TaskOverdue {
			return errs.Validation("only pending or overdue tasks can be reassigned")
		}
		res, err := q.ExecContext(ctx, `UPDATE tasks SET owner_id=$1,version=version+1,updated_at=now() WHERE id=$2 AND version=$3`, toOwner, taskID, version)
		if err != nil {
			return pgErr(err)
		}
		if err := checkRows(res, "task"); err != nil {
			return err
		}
		if err := q.QueryRowContext(ctx, `INSERT INTO task_transfers(task_id,from_owner_id,to_owner_id,reason,operator) VALUES($1,$2,$3,$4,$5) RETURNING id,created_at`, taskID, from, toOwner, reason, operator).Scan(&out.ID, &out.CreatedAt); err != nil {
			return pgErr(err)
		}
		out.TaskID = taskID
		out.FromOwnerID = from
		out.ToOwnerID = toOwner
		out.Reason = reason
		out.Operator = operator
		return nil
	})
	return &out, err
}

func (s *Store) ListTransferHistory(ctx context.Context, f domain.TransferFilter) ([]domain.TransferLog, int, error) {
	f.Page, f.PerPage = normalizePaging(f.Page, f.PerPage)
	where := "1=1"
	args := []any{}
	i := 1
	if f.TaskID != 0 {
		where = fmt.Sprintf("task_id=$%d", i)
		args = append(args, f.TaskID)
		i++
	}
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_transfers WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, pgErr(err)
	}
	args = append(args, f.PerPage, (f.Page-1)*f.PerPage)
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,from_owner_id,to_owner_id,reason,operator,created_at FROM task_transfers WHERE `+where+` ORDER BY id DESC LIMIT $`+itoa(i)+` OFFSET $`+itoa(i+1), args...)
	if err != nil {
		return nil, 0, pgErr(err)
	}
	defer rows.Close()
	var out []domain.TransferLog
	for rows.Next() {
		var v domain.TransferLog
		if err := rows.Scan(&v.ID, &v.TaskID, &v.FromOwnerID, &v.ToOwnerID, &v.Reason, &v.Operator, &v.CreatedAt); err != nil {
			return nil, 0, pgErr(err)
		}
		out = append(out, v)
	}
	return out, total, pgErr(rows.Err())
}

func (s *Store) RetryWorkloadStats(ctx context.Context, from, to time.Time) ([]domain.RetryWorkload, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT owner_id,COUNT(*),COUNT(*) FILTER(WHERE status=$1),COUNT(*) FILTER(WHERE status IN ($2,$3)) FROM tasks WHERE retry_sequence>0 AND planned_date BETWEEN $4 AND $5 GROUP BY owner_id ORDER BY COUNT(*) DESC`, domain.TaskCompleted, domain.TaskPending, domain.TaskOverdue, from, to)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var out []domain.RetryWorkload
	for rows.Next() {
		var v domain.RetryWorkload
		if err := rows.Scan(&v.OwnerID, &v.Total, &v.Completed, &v.Pending); err != nil {
			return nil, pgErr(err)
		}
		out = append(out, v)
	}
	return out, pgErr(rows.Err())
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
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,result,contact_method,next_suggestion,retry_date,
created_at,created_by FROM records WHERE task_id=$1 ORDER BY id DESC`, taskID)
	if err != nil {
		return nil, pgErr(err)
	}
	defer rows.Close()
	var items []domain.Record
	for rows.Next() {
		var r domain.Record
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Result, &r.ContactMethod, &r.NextSuggestion, &r.RetryDate, &r.CreatedAt, &r.CreatedBy); err != nil {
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
FROM tasks WHERE planned_date BETWEEN $4 AND $5`,
		domain.TaskCompleted, domain.TaskOverdue, domain.TaskPending, from, to,
	).Scan(&st.Total, &st.Completed, &st.Overdue, &st.Pending)
	if err != nil {
		return nil, pgErr(err)
	}
	if st.Total > 0 {
		st.CompletionRate = round2(float64(st.Completed) / float64(st.Total))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT owner_id,COUNT(*),COUNT(*) FILTER (WHERE status=$1),
COUNT(*) FILTER (WHERE status=$2),COUNT(*) FILTER (WHERE status=$3)
FROM tasks WHERE planned_date BETWEEN $4 AND $5 GROUP BY owner_id ORDER BY COUNT(*) DESC`,
		domain.TaskCompleted, domain.TaskOverdue, domain.TaskPending, from, to)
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
