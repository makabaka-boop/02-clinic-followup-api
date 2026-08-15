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

// Alert severity levels.
const (
	AlertLow    = "low"
	AlertMedium = "medium"
	AlertHigh   = "high"
)

// Alert status values. The lifecycle is strictly
// pending -> acknowledged -> resolved.
const (
	AlertPending      = "pending"
	AlertAcknowledged = "acknowledged"
	AlertResolved     = "resolved"
)

// Alert log action values.
const (
	AlertActionCreated      = "created"
	AlertActionAcknowledged = "acknowledged"
	AlertActionResolved     = "resolved"
)

// Business rule bounds.
const (
	MaxNotesLength     = 500
	MinIntervalDays    = 1
	MaxIntervalDays    = 365
	MaxGeneratedTasks  = 1000
	MaxResultLength    = 1000
	DefaultPerPage     = 20
	MaxPerPage         = 100
	MaxMetricNameLen   = 64
	MaxMetricsPerTask  = 50
	MaxAlertMessageLen = 500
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

// MetricRule is a structured-indicator threshold rule (blood pressure, blood
// sugar, etc.). A submitted value strictly greater than a threshold produces a
// low/medium/high alert; thresholds, when set, must satisfy
// low <= medium <= high.
type MetricRule struct {
	ID              int64     `json:"id"`
	Metric          string    `json:"metric"`
	Name            string    `json:"name"`
	Unit            string    `json:"unit,omitempty"`
	LowThreshold    *float64  `json:"low_threshold,omitempty"`
	MediumThreshold *float64  `json:"medium_threshold,omitempty"`
	HighThreshold   *float64  `json:"high_threshold,omitempty"`
	Enabled         bool      `json:"enabled"`
	Version         int       `json:"version"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	CreatedBy       string    `json:"created_by"`
	UpdatedBy       string    `json:"updated_by"`
}

// MetricValue is a structured indicator submitted when completing a task.
type MetricValue struct {
	Metric string  `json:"metric"`
	Value  float64 `json:"value"`
}

// TaskMetric is a persisted structured indicator value tied to a completed
// task / execution record.
type TaskMetric struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	RecordID  int64     `json:"record_id"`
	PatientID int64     `json:"patient_id"`
	Metric    string    `json:"metric"`
	Value     float64   `json:"value"`
	CreatedAt time.Time `json:"created_at"`
}

// Alert is a risk alert generated from a metric value against a rule.
type Alert struct {
	ID             int64      `json:"id"`
	PatientID      int64      `json:"patient_id"`
	TaskID         int64      `json:"task_id"`
	RecordID       *int64     `json:"record_id,omitempty"`
	Metric         string     `json:"metric"`
	RuleID         int64      `json:"rule_id"`
	Value          float64    `json:"value"`
	Level          string     `json:"level"`
	Status         string     `json:"status"`
	Message        string     `json:"message,omitempty"`
	Version        int        `json:"version"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
	ResolvedAt     *time.Time `json:"resolved_at,omitempty"`
	CreatedBy      string     `json:"created_by"`
}

// AlertLog is an immutable audit entry recording every alert status action.
type AlertLog struct {
	ID         int64     `json:"id"`
	AlertID    int64     `json:"alert_id"`
	Action     string    `json:"action"`
	FromStatus string    `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	FromLevel  string    `json:"from_level"`
	ToLevel    string    `json:"to_level"`
	Operator   string    `json:"operator"`
	Note       string    `json:"note,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// RiskSummary is a patient's current open-alert snapshot, attached to the
// patient detail response.
type RiskSummary struct {
	PatientID        int64  `json:"patient_id"`
	OpenCount        int    `json:"open_count"`
	HighOpenCount    int    `json:"high_open_count"`
	MediumOpenCount  int    `json:"medium_open_count"`
	LowOpenCount     int    `json:"low_open_count"`
	HighestOpenLevel string `json:"highest_open_level,omitempty"`
}

// LevelCount is a per-level alert tally used by risk statistics.
type LevelCount struct {
	Level string `json:"level"`
	Count int    `json:"count"`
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
	OwnerID      string
	Status       string
	PlannedFrom  time.Time
	PlannedTo    time.Time
	Tags         []string
	HasOpenAlert bool
	Page         int
	PerPage      int
}

type MetricRuleFilter struct {
	Metric  string
	Enabled string // "true" / "false" / "" (any)
	Page    int
	PerPage int
}

type AlertFilter struct {
	PatientID int64
	TaskID    int64
	Level     string
	Status    string
	From      time.Time
	To        time.Time
	Page      int
	PerPage   int
}

type RiskStatsFilter struct {
	PatientID int64
	From      time.Time
	To        time.Time
}

type RiskStats struct {
	PatientID    int64        `json:"patient_id,omitempty"`
	From         time.Time    `json:"from,omitempty"`
	To           time.Time    `json:"to,omitempty"`
	Total        int          `json:"total"`
	Pending      int          `json:"pending"`
	Acknowledged int          `json:"acknowledged"`
	Resolved     int          `json:"resolved"`
	Unprocessed  int          `json:"unprocessed"`
	ByLevel      []LevelCount `json:"by_level"`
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
// implement it; the service layer depends only on this interface.
type Store interface {
	CreatePatient(ctx context.Context, p *Patient) error
	GetPatient(ctx context.Context, id int64) (*Patient, error)
	UpdatePatient(ctx context.Context, p *Patient) error
	ArchivePatient(ctx context.Context, id int64, version int, op string) error
	ListPatients(ctx context.Context, f PatientFilter) ([]Patient, int, error)

	CreatePlanWithTasks(ctx context.Context, plan *Plan, tasks []Task) error // transactional
	GetPlan(ctx context.Context, id int64) (*Plan, error)
	// UpdatePlan transactionally updates the plan row (optimistic version +
	// active-status check) and reconciles its pending tasks. When regenerate is
	// true, all non-completed tasks are replaced by the freshly generated
	// pending tasks in `tasks` (new owner, schedule and tags); completed tasks
	// are preserved. When false, the plan row is updated and the owner_id and
	// tags of the non-completed tasks are re-synced to the plan's new values,
	// preserving their identities.
	UpdatePlan(ctx context.Context, p *Plan, tasks []Task, regenerate bool) error
	ArchivePlan(ctx context.Context, id int64, version int, op string) error
	ListPlans(ctx context.Context, f PlanFilter) ([]Plan, int, error)

	GetTask(ctx context.Context, id int64) (*Task, error)
	ListTasks(ctx context.Context, f TaskFilter) ([]Task, int, error)
	// CompleteTask is transactional; returns a conflict if already completed.
	// It persists the record, the submitted metric values and the pre-evaluated
	// alerts (with their "created" audit logs) in a single transaction.
	CompleteTask(ctx context.Context, taskID int64, version int, rec *Record, metrics []MetricValue, alerts []Alert) error
	BatchMarkOverdue(ctx context.Context, cutoff time.Time) (int, error)

	ListRecords(ctx context.Context, taskID int64) ([]Record, error)
	ListTags(ctx context.Context) ([]Tag, error)
	Stats(ctx context.Context, from, to time.Time) (*Stats, error)

	// Metric rules maintenance.
	CreateMetricRule(ctx context.Context, r *MetricRule) error
	GetMetricRule(ctx context.Context, id int64) (*MetricRule, error)
	UpdateMetricRule(ctx context.Context, r *MetricRule) error
	ListMetricRules(ctx context.Context, f MetricRuleFilter) ([]MetricRule, int, error)
	ListEnabledMetricRules(ctx context.Context) ([]MetricRule, error)

	// Alerts & risk grading.
	ListAlerts(ctx context.Context, f AlertFilter) ([]Alert, int, error)
	GetAlert(ctx context.Context, id int64) (*Alert, error)
	// AcknowledgeAlert transitions pending -> acknowledged; ResolveAlert
	// transitions acknowledged -> resolved. Both enforce the state machine,
	// perform an optimistic version check and append an audit log.
	AcknowledgeAlert(ctx context.Context, id int64, version int, op, note string) error
	ResolveAlert(ctx context.Context, id int64, version int, op, note string) error
	ListAlertLogs(ctx context.Context, alertID int64) ([]AlertLog, error)
	RiskStats(ctx context.Context, f RiskStatsFilter) (*RiskStats, error)
	PatientRiskSummary(ctx context.Context, patientID int64) (*RiskSummary, error)

	Ping(ctx context.Context) error
	Migrate(ctx context.Context, schema string) error
}
