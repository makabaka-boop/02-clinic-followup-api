// Package service contains the business logic layer: input validation,
// follow-up task generation from a plan, and orchestration of store calls.
// The service depends only on the domain.Store interface, so it is fully
// testable with the in-memory mock store.
package service

import (
	"context"
	"regexp"
	"strings"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/errs"
)

var phoneRE = regexp.MustCompile(`^\+?\d{6,15}$`)

type Service struct {
	store domain.Store
	now   func() time.Time
}

func New(store domain.Store, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: store, now: now}
}

func (s *Service) Store() domain.Store { return s.store }

func (s *Service) CreatePatient(ctx context.Context, p *domain.Patient) error {
	if err := validatePatient(p); err != nil {
		return err
	}
	p.Status = domain.StatusActive
	return s.store.CreatePatient(ctx, p)
}

func (s *Service) UpdatePatient(ctx context.Context, p *domain.Patient) error {
	if err := validatePatient(p); err != nil {
		return err
	}
	return s.store.UpdatePatient(ctx, p)
}

func validatePatient(p *domain.Patient) error {
	p.Phone = strings.TrimSpace(p.Phone)
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return errs.Validation("name is required")
	}
	if !phoneRE.MatchString(p.Phone) {
		return errs.Validation("phone must be 6-15 digits, optional leading +")
	}
	if len(p.Notes) > domain.MaxNotesLength {
		return errs.Validation("notes must be at most %d characters", domain.MaxNotesLength)
	}
	return nil
}

func (s *Service) CreatePlan(ctx context.Context, plan *domain.Plan) error {
	if err := validatePlan(plan); err != nil {
		return err
	}
	patient, err := s.store.GetPatient(ctx, plan.PatientID)
	if err != nil {
		return err
	}
	if patient.Status == domain.StatusArchived {
		return errs.Validation("patient %d is archived; cannot create plan", plan.PatientID)
	}
	today := truncateDate(s.now())
	if truncateDate(plan.StartDate).Before(today) {
		return errs.Validation("start_date must not be in the past")
	}
	if plan.EndDate.Before(plan.StartDate) {
		return errs.Validation("end_date must not be earlier than start_date")
	}
	tasks := GenerateTasks(plan)
	if len(tasks) == 0 {
		return errs.Validation("plan produces no tasks; check date range and interval")
	}
	if len(tasks) > domain.MaxGeneratedTasks {
		return errs.Validation("plan generates %d tasks, exceeding the limit of %d", len(tasks), domain.MaxGeneratedTasks)
	}
	plan.Status = domain.StatusActive
	plan.Tags = normaliseTags(plan.Tags)
	return s.store.CreatePlanWithTasks(ctx, plan, tasks)
}

func (s *Service) UpdatePlan(ctx context.Context, p *domain.Plan) error {
	if err := validatePlan(p); err != nil {
		return err
	}
	if p.EndDate.Before(p.StartDate) {
		return errs.Validation("end_date must not be earlier than start_date")
	}
	// The plan's patient is immutable; carry the persisted value so generated
	// tasks reference the right patient even when the request omits patient_id.
	existing, err := s.store.GetPlan(ctx, p.ID)
	if err != nil {
		return err
	}
	if existing.Status == domain.StatusArchived {
		return errs.Validation("plan %d is archived; cannot update", p.ID)
	}
	p.PatientID = existing.PatientID
	p.CreatedBy = existing.CreatedBy
	p.CreatedAt = existing.CreatedAt
	p.Status = existing.Status
	p.Tags = normaliseTags(p.Tags)
	tasks := GenerateTasks(p)
	if len(tasks) == 0 {
		return errs.Validation("plan produces no tasks; check date range and interval")
	}
	if len(tasks) > domain.MaxGeneratedTasks {
		return errs.Validation("plan generates %d tasks, exceeding the limit of %d", len(tasks), domain.MaxGeneratedTasks)
	}
	return s.store.UpdatePlanWithTasks(ctx, p, tasks)
}

func validatePlan(p *domain.Plan) error {
	p.Name = strings.TrimSpace(p.Name)
	p.OwnerID = strings.TrimSpace(p.OwnerID)
	if p.Name == "" {
		return errs.Validation("plan name is required")
	}
	if p.OwnerID == "" {
		return errs.Validation("owner_id is required")
	}
	if p.IntervalDays < domain.MinIntervalDays || p.IntervalDays > domain.MaxIntervalDays {
		return errs.Validation("interval_days must be between %d and %d", domain.MinIntervalDays, domain.MaxIntervalDays)
	}
	if len(p.Notes) > domain.MaxNotesLength {
		return errs.Validation("notes must be at most %d characters", domain.MaxNotesLength)
	}
	return nil
}

// GenerateTasks derives the list of pending follow-up tasks for a plan by

func GenerateTasks(plan *domain.Plan) []domain.Task {
	var tasks []domain.Task
	d := truncateDate(plan.StartDate)
	end := truncateDate(plan.EndDate)
	for !d.After(end) {
		tasks = append(tasks, domain.Task{
			PatientID:   plan.PatientID,
			OwnerID:     plan.OwnerID,
			PlannedDate: d,
			Status:      domain.TaskPending,
		})
		next := d.AddDate(0, 0, plan.IntervalDays)
		if !next.After(d) { // guard against zero-interval infinite loop
			break
		}
		d = next
	}
	return tasks
}

func (s *Service) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record) error {
	return s.completeTask(ctx, taskID, version, rec, nil)
}

func (s *Service) CompleteTaskWithOutcome(ctx context.Context, taskID int64, version int, rec *domain.Record, retryDate *time.Time) error {
	return s.completeTask(ctx, taskID, version, rec, retryDate)
}

func (s *Service) completeTask(ctx context.Context, taskID int64, version int, rec *domain.Record, retryDate *time.Time) error {
	rec.Result = strings.TrimSpace(rec.Result)
	rec.Result = strings.ToLower(strings.ReplaceAll(rec.Result, "-", "_"))
	rec.ContactMethod = strings.TrimSpace(rec.ContactMethod)
	rec.NextSuggestion = strings.TrimSpace(rec.NextSuggestion)
	if rec.Result == "" {
		return errs.Validation("result is required")
	}
	if len(rec.Result) > domain.MaxResultLength {
		return errs.Validation("result must be at most %d characters", domain.MaxResultLength)
	}
	if rec.ContactMethod == "" {
		return errs.Validation("contact_method is required")
	}
	switch rec.Result {
	case domain.ResultNoAnswer:
		if retryDate == nil {
			return errs.Validation("retry_date is required for no_answer result")
		}
		if truncateDate(*retryDate).Before(truncateDate(s.now())) {
			return errs.Validation("retry_date must not be in the past")
		}
	case domain.ResultSuccess, domain.ResultRejected, domain.ResultInvalidNumber:
	default:
		// Keep accepting legacy free-form result values.
	}
	rec.TaskID = taskID
	rec.RetryDate = retryDate
	return s.store.CompleteTaskWithOutcome(ctx, taskID, version, rec, retryDate)
}

func (s *Service) ReassignTask(ctx context.Context, taskID int64, version int, toOwner, reason, operator string) (*domain.TransferLog, error) {
	toOwner = strings.TrimSpace(toOwner)
	reason = strings.TrimSpace(reason)
	if toOwner == "" {
		return nil, errs.Validation("to_owner_id is required")
	}
	if reason == "" {
		return nil, errs.Validation("reason is required")
	}
	return s.store.ReassignTask(ctx, taskID, version, toOwner, reason, operator)
}

func (s *Service) BatchMarkOverdue(ctx context.Context) (int, error) {
	return s.store.BatchMarkOverdue(ctx, truncateDate(s.now()))
}

func normaliseTags(tags []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(strings.ToLower(t))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func truncateDate(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}
