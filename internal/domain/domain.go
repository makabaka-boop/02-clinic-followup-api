// Package domain defines the core models, query filters, the Store
// persistence interface and value objects used across the service.
package domain

import (
	"context"
	"time"
)

// Entity status values.
const (
	StatusActive   = "active"
	StatusArchived = "archived"
)

// Task status values.
const (
	TaskPending   = "pending"
	TaskCompleted = "completed"
	TaskOverdue   = "overdue"
	TaskCancelled = "cancelled"
)

// Business rule bounds.
const (
	MaxNotesLength    = 500
	MinIntervalDays   = 1
	MaxIntervalDays   = 365
	MaxGeneratedTasks = 1000
	MaxResultLength   = 1000
	DefaultPerPage    = 20
	MaxPerPage        = 100
)

type Patient struct {
	ID        int64      `json:"id"`
	Name      string     `json:"name"`
	Phone     string     `json:"phone"`
	Gender    string     `json:"gender,omitempty"`
	BirthDate *time.Time `json:"birth_date,omitempty"`
	Notes     string     `json:"notes,omitempty"`
	Status    string     `json:"status"`
	Tags      []string   `json:"tags,omitempty"`
	Version   int        `json:"version"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	CreatedBy string     `json:"created_by"`
	UpdatedBy string     `json:"updated_by"`
}

type Plan struct {
	ID           int64     `json:"id"`
	PatientID    int64     `json:"patient_id"`
	Name         string    `json:"name"`
	IntervalDays int       `json:"interval_days"`
	StartDate    time.Time `json:"start_date"`
	EndDate      time.Time `json:"end_date"`
	OwnerID      string    `json:"owner_id"`
	Status       string    `json:"status"`
	Notes        string    `json:"notes,omitempty"`
	Tags         []string  `json:"tags,omitempty"`
	Version      int       `json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	CreatedBy    string    `json:"created_by"`
	UpdatedBy    string    `json:"updated_by"`
}

type Task struct {
	ID          int64      `json:"id"`
	PlanID      int64      `json:"plan_id"`
	PatientID   int64      `json:"patient_id"`
	OwnerID     string     `json:"owner_id"`
	PlannedDate time.Time  `json:"planned_date"`
	Status      string     `json:"status"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	RecordID    *int64     `json:"record_id,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	Version     int        `json:"version"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// PlanChangeHistory records every confirmed plan change and keeps both sides
// of the change for audit and rollback analysis.
type PlanChangeHistory struct {
	ID            int64          `json:"id"`
	PlanID        int64          `json:"plan_id"`
	Operator      string         `json:"operator"`
	ChangedBy     string         `json:"changed_by,omitempty"`
	Reason        string         `json:"reason"`
	ChangeReason  string         `json:"change_reason,omitempty"`
	ChangedAt     time.Time      `json:"changed_at"`
	CreatedAt     time.Time      `json:"created_at,omitempty"`
	Before        PlanChangeData `json:"before"`
	After         PlanChangeData `json:"after"`
	BeforeOwnerID string         `json:"before_owner_id"`
	AfterOwnerID  string         `json:"after_owner_id"`
	ChangeContent map[string]any `json:"change_content,omitempty"`
}

// PlanChangeData is the auditable subset of plan fields that can affect the
// future schedule.
type PlanChangeData struct {
	Name         string    `json:"name"`
	IntervalDays int       `json:"interval_days"`
	StartDate    time.Time `json:"start_date"`
	EndDate      time.Time `json:"end_date"`
	OwnerID      string    `json:"owner_id"`
	Notes        string    `json:"notes,omitempty"`
	Tags         []string  `json:"tags,omitempty"`
}

type TaskChange struct {
	TaskID      int64     `json:"task_id,omitempty"`
	OldDate     time.Time `json:"old_date,omitempty"`
	PlannedDate time.Time `json:"planned_date"`
	OldOwnerID  string    `json:"old_owner_id,omitempty"`
	OwnerID     string    `json:"owner_id"`
	Status      string    `json:"status,omitempty"`
	Tags        []string  `json:"tags,omitempty"`
}

type RescheduleStats struct {
	Added     int `json:"added"`
	Adjusted  int `json:"adjusted"`
	Cancelled int `json:"cancelled"`
	Unchanged int `json:"unchanged"`
}

type PlanChangePreview struct {
	PlanID         int64           `json:"plan_id"`
	Current        *Plan           `json:"current"`
	Proposed       *Plan           `json:"proposed"`
	ToAdd          []TaskChange    `json:"to_add"`
	ToAdjust       []TaskChange    `json:"to_adjust"`
	ToCancel       []TaskChange    `json:"to_cancel"`
	Stats          RescheduleStats `json:"stats"`
	AddedTasks     []TaskChange    `json:"added_tasks,omitempty"`
	AdjustedTasks  []TaskChange    `json:"adjusted_tasks,omitempty"`
	CancelledTasks []TaskChange    `json:"cancelled_tasks,omitempty"`
	Summary        RescheduleStats `json:"summary,omitempty"`
}

type PlanChangeResult struct {
	Plan            *Plan              `json:"plan"`
	Added           []Task             `json:"added"`
	Adjusted        []Task             `json:"adjusted"`
	Cancelled       []Task             `json:"cancelled"`
	History         *PlanChangeHistory `json:"history"`
	Stats           RescheduleStats    `json:"stats"`
	RescheduleStats RescheduleStats    `json:"reschedule_stats,omitempty"`
}

// Compatibility aliases for callers that use the shorter reschedule naming.
type PlanChange = PlanChangeHistory
type ReschedulePreview = PlanChangePreview
type RescheduleResult = PlanChangeResult

type PlanChangeRequest struct {
	Plan     Plan   `json:"plan"`
	Operator string `json:"operator,omitempty"`
	Reason   string `json:"reason"`
}

type Record struct {
	ID             int64     `json:"id"`
	TaskID         int64     `json:"task_id"`
	Result         string    `json:"result"`
	ContactMethod  string    `json:"contact_method"`
	NextSuggestion string    `json:"next_suggestion,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	CreatedBy      string    `json:"created_by"`
}

type Tag struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Color     string    `json:"color,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type PatientFilter struct {
	Q       string
	Status  string
	Tag     string
	Page    int
	PerPage int
}

type PlanFilter struct {
	PatientID int64
	OwnerID   string
	Status    string
	Page      int
	PerPage   int
}

type TaskFilter struct {
	PlanID      int64
	OwnerID     string
	Status      string
	PlannedFrom time.Time
	PlannedTo   time.Time
	Tags        []string
	Page        int
	PerPage     int
}

type OwnerWorkload struct {
	OwnerID   string  `json:"owner_id"`
	Total     int     `json:"total"`
	Completed int     `json:"completed"`
	Overdue   int     `json:"overdue"`
	Pending   int     `json:"pending"`
	Rate      float64 `json:"completion_rate"`
}

type Stats struct {
	From           time.Time       `json:"from"`
	To             time.Time       `json:"to"`
	Total          int             `json:"total"`
	Completed      int             `json:"completed"`
	Overdue        int             `json:"overdue"`
	Pending        int             `json:"pending"`
	Cancelled      int             `json:"cancelled,omitempty"`
	CompletionRate float64         `json:"completion_rate"`
	OwnerWorkload  []OwnerWorkload `json:"owner_workload"`
}

type Page struct {
	Data    any `json:"data"`
	Total   int `json:"total"`
	Page    int `json:"page"`
	PerPage int `json:"perPage"`
}

// Store is the persistence boundary. PostgreSQL and the in-memory mock both

type Store interface {
	CreatePatient(ctx context.Context, p *Patient) error
	GetPatient(ctx context.Context, id int64) (*Patient, error)
	UpdatePatient(ctx context.Context, p *Patient) error
	ArchivePatient(ctx context.Context, id int64, version int, op string) error
	ListPatients(ctx context.Context, f PatientFilter) ([]Patient, int, error)

	CreatePlanWithTasks(ctx context.Context, plan *Plan, tasks []Task) error // transactional
	GetPlan(ctx context.Context, id int64) (*Plan, error)
	UpdatePlan(ctx context.Context, p *Plan) error
	PreviewPlanChange(ctx context.Context, planID int64, proposed *Plan) (*PlanChangePreview, error)
	ApplyPlanChange(ctx context.Context, planID int64, proposed *Plan, operator, reason string) (*PlanChangeResult, error)
	ListPlanChangeHistory(ctx context.Context, planID int64) ([]PlanChangeHistory, error)
	ArchivePlan(ctx context.Context, id int64, version int, op string) error
	ListPlans(ctx context.Context, f PlanFilter) ([]Plan, int, error)

	GetTask(ctx context.Context, id int64) (*Task, error)
	ListTasks(ctx context.Context, f TaskFilter) ([]Task, int, error)
	// CompleteTask is transactional; returns a conflict if already completed.
	CompleteTask(ctx context.Context, taskID int64, version int, rec *Record) error
	BatchMarkOverdue(ctx context.Context, cutoff time.Time) (int, error)

	ListRecords(ctx context.Context, taskID int64) ([]Record, error)
	ListTags(ctx context.Context) ([]Tag, error)
	Stats(ctx context.Context, from, to time.Time) (*Stats, error)
	Ping(ctx context.Context) error
	Migrate(ctx context.Context, schema string) error
}

// CountGeneratedTasks returns the number of follow-up dates a plan would
// produce without allocating a slice. Used by validation to enforce
// MaxGeneratedTasks on both initial creation and plan changes.
func CountGeneratedTasks(p *Plan) int {
	var count int
	d, end := dateOnly(p.StartDate), dateOnly(p.EndDate)
	for !d.After(end) {
		count++
		if count > MaxGeneratedTasks {
			return count
		}
		next := d.AddDate(0, 0, p.IntervalDays)
		if !next.After(d) {
			break
		}
		d = next
	}
	return count
}

// BuildPlanChangePreview computes the deterministic future-task diff used by
// both persistence implementations. Completed tasks are deliberately ignored
// so their dates and execution records remain immutable. Cancelled tasks are
// also excluded entirely — they neither reserve a generated date slot nor
// participate in matching, so restoring the original date range after a
// shrink/re-expand cycle can regenerate pending tasks.
func BuildPlanChangePreview(current, proposed *Plan, tasks []Task, today time.Time) *PlanChangePreview {
	p := &PlanChangePreview{PlanID: current.ID, Current: current, Proposed: proposed}
	start, end := dateOnly(proposed.StartDate), dateOnly(proposed.EndDate)
	cutoff := dateOnly(today)
	var generated []time.Time
	for d := start; !d.After(end); d = d.AddDate(0, 0, proposed.IntervalDays) {
		generated = append(generated, d)
		if proposed.IntervalDays <= 0 {
			break
		}
	}
	byDate := map[string][]int{}
	for i := range generated {
		byDate[generated[i].Format("2006-01-02")] = append(byDate[generated[i].Format("2006-01-02")], i)
	}
	usedGen := make([]bool, len(generated))
	usedTask := make([]bool, len(tasks))
	// Same-date tasks are retained and only owner/tags changes are applied.
	for i := range tasks {
		if tasks[i].Status == TaskCompleted {
			key := dateOnly(tasks[i].PlannedDate).Format("2006-01-02")
			for _, gi := range byDate[key] {
				if !usedGen[gi] {
					usedGen[gi] = true
					break
				}
			}
			continue
		}
		if tasks[i].Status == TaskCancelled {
			// Cancelled tasks are ignored: they don't reserve a date slot,
			// don't participate in matching, and can't be re-cancelled.
			continue
		}
		key := dateOnly(tasks[i].PlannedDate).Format("2006-01-02")
		for _, gi := range byDate[key] {
			if !usedGen[gi] && !dateOnly(tasks[i].PlannedDate).Before(cutoff) {
				usedTask[i], usedGen[gi] = true, true
				break
			}
		}
		if usedTask[i] {
			if tasks[i].OwnerID != proposed.OwnerID || !sameStrings(tasks[i].Tags, proposed.Tags) {
				p.ToAdjust = append(p.ToAdjust, TaskChange{TaskID: tasks[i].ID, OldDate: tasks[i].PlannedDate, PlannedDate: generated[byDate[key][0]], OldOwnerID: tasks[i].OwnerID, OwnerID: proposed.OwnerID, Tags: append([]string(nil), proposed.Tags...)})
				p.Stats.Adjusted++
			} else {
				p.Stats.Unchanged++
			}
		} else if dateOnly(tasks[i].PlannedDate).Before(cutoff) && !dateOnly(tasks[i].PlannedDate).Before(start) && !dateOnly(tasks[i].PlannedDate).After(end) {
			// Historical unfinished work is outside the future reschedule scope.
			// Keep it in place and reserve an equal generated slot if present.
			usedTask[i] = true
			for _, gi := range byDate[key] {
				if !usedGen[gi] {
					usedGen[gi] = true
					break
				}
			}
		}
	}
	var remainingTasks []int
	for i := range tasks {
		if usedTask[i] || tasks[i].Status == TaskCompleted || tasks[i].Status == TaskCancelled {
			continue
		}
		if dateOnly(tasks[i].PlannedDate).Before(start) || dateOnly(tasks[i].PlannedDate).After(end) {
			p.ToCancel = append(p.ToCancel, TaskChange{TaskID: tasks[i].ID, OldDate: tasks[i].PlannedDate, PlannedDate: tasks[i].PlannedDate, OldOwnerID: tasks[i].OwnerID, OwnerID: tasks[i].OwnerID, Status: TaskCancelled})
			p.Stats.Cancelled++
		} else {
			remainingTasks = append(remainingTasks, i)
		}
	}
	var remainingGen []int
	for i := range generated {
		if !usedGen[i] && !generated[i].Before(cutoff) {
			remainingGen = append(remainingGen, i)
		}
	}
	// Pair remaining in-range tasks with new dates to represent adjustments;
	// excess old rows are cancelled and excess new dates are inserted.
	pair := len(remainingTasks)
	if len(remainingGen) < pair {
		pair = len(remainingGen)
	}
	for n := 0; n < pair; n++ {
		ti, gi := remainingTasks[n], remainingGen[n]
		usedTask[ti], usedGen[gi] = true, true
		p.ToAdjust = append(p.ToAdjust, TaskChange{TaskID: tasks[ti].ID, OldDate: tasks[ti].PlannedDate, PlannedDate: generated[gi], OldOwnerID: tasks[ti].OwnerID, OwnerID: proposed.OwnerID, Tags: append([]string(nil), proposed.Tags...)})
		p.Stats.Adjusted++
	}
	for _, ti := range remainingTasks[pair:] {
		p.ToCancel = append(p.ToCancel, TaskChange{TaskID: tasks[ti].ID, OldDate: tasks[ti].PlannedDate, PlannedDate: tasks[ti].PlannedDate, OldOwnerID: tasks[ti].OwnerID, OwnerID: tasks[ti].OwnerID, Status: TaskCancelled})
		p.Stats.Cancelled++
	}
	for _, gi := range remainingGen[pair:] {
		p.ToAdd = append(p.ToAdd, TaskChange{PlannedDate: generated[gi], OwnerID: proposed.OwnerID, Tags: append([]string(nil), proposed.Tags...)})
		p.Stats.Added++
	}
	p.AddedTasks, p.AdjustedTasks, p.CancelledTasks, p.Summary = p.ToAdd, p.ToAdjust, p.ToCancel, p.Stats
	return p
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa, bb := append([]string(nil), a...), append([]string(nil), b...)
	for i := range aa {
		found := false
		for j := range bb {
			if aa[i] == bb[j] {
				bb = append(bb[:j], bb[j+1:]...)
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
