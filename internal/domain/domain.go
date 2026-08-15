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
)

const (
	ResultSuccess       = "success"
	ResultNoAnswer      = "no_answer"
	ResultRejected      = "rejected"
	ResultInvalidNumber = "invalid_number"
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
	ID             int64        `json:"id"`
	PlanID         int64        `json:"plan_id"`
	PatientID      int64        `json:"patient_id"`
	OwnerID        string       `json:"owner_id"`
	PlannedDate    time.Time    `json:"planned_date"`
	Status         string       `json:"status"`
	CompletedAt    *time.Time   `json:"completed_at,omitempty"`
	RecordID       *int64       `json:"record_id,omitempty"`
	Tags           []string     `json:"tags,omitempty"`
	Version        int          `json:"version"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
	SourceTaskID   int64        `json:"source_task_id,omitempty"`
	RetrySequence  int          `json:"retry_sequence"`
	FollowupTaskID int64        `json:"followup_task_id,omitempty"`
	SourceTask     *Task        `json:"source_task,omitempty"`
	FollowupTask   *Task        `json:"followup_task,omitempty"`
	LastTransfer   *TransferLog `json:"last_transfer,omitempty"`
}

type Record struct {
	ID             int64      `json:"id"`
	TaskID         int64      `json:"task_id"`
	Result         string     `json:"result"`
	ContactMethod  string     `json:"contact_method"`
	NextSuggestion string     `json:"next_suggestion,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	CreatedBy      string     `json:"created_by"`
	RetryDate      *time.Time `json:"retry_date,omitempty"`
}

type TransferLog struct {
	ID          int64     `json:"id"`
	TaskID      int64     `json:"task_id"`
	FromOwnerID string    `json:"from_owner_id"`
	ToOwnerID   string    `json:"to_owner_id"`
	Reason      string    `json:"reason"`
	Operator    string    `json:"operator"`
	CreatedAt   time.Time `json:"created_at"`
}

type TransferFilter struct {
	TaskID        int64
	Page, PerPage int
}
type RetryWorkload struct {
	OwnerID   string `json:"owner_id"`
	Total     int    `json:"total"`
	Completed int    `json:"completed"`
	Pending   int    `json:"pending"`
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
	OwnerID     string
	Status      string
	PlannedFrom time.Time
	PlannedTo   time.Time
	Tags        []string
	RetryOnly   bool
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
	// UpdatePlanWithTasks transactionally updates the plan row and synchronises
	// already-generated tasks: owner_id and tags are pushed to every
	// non-completed task; when the date range or interval changes, pending
	// tasks are regenerated (completed tasks are preserved as history).
	UpdatePlanWithTasks(ctx context.Context, p *Plan, tasks []Task) error
	ArchivePlan(ctx context.Context, id int64, version int, op string) error
	ListPlans(ctx context.Context, f PlanFilter) ([]Plan, int, error)

	GetTask(ctx context.Context, id int64) (*Task, error)
	ListTasks(ctx context.Context, f TaskFilter) ([]Task, int, error)
	// CompleteTask is transactional; returns a conflict if already completed.
	CompleteTask(ctx context.Context, taskID int64, version int, rec *Record) error
	CompleteTaskWithOutcome(ctx context.Context, taskID int64, version int, rec *Record, retryDate *time.Time) error
	ListRetryChain(ctx context.Context, taskID int64) ([]Task, error)
	ReassignTask(ctx context.Context, taskID int64, version int, toOwner, reason, operator string) (*TransferLog, error)
	ListTransferHistory(ctx context.Context, f TransferFilter) ([]TransferLog, int, error)
	RetryWorkloadStats(ctx context.Context, from, to time.Time) ([]RetryWorkload, error)
	BatchMarkOverdue(ctx context.Context, cutoff time.Time) (int, error)

	ListRecords(ctx context.Context, taskID int64) ([]Record, error)
	ListTags(ctx context.Context) ([]Tag, error)
	Stats(ctx context.Context, from, to time.Time) (*Stats, error)
	Ping(ctx context.Context) error
	Migrate(ctx context.Context, schema string) error
}
