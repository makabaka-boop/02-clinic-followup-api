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
	if clocked, ok := store.(interface{ SetNow(func() time.Time) }); ok {
		clocked.SetNow(now)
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
	if p.Status != domain.StatusActive && p.Status != domain.StatusArchived {
		return errs.Validation("status must be %q or %q", domain.StatusActive, domain.StatusArchived)
	}
	current, err := s.store.GetPatient(ctx, p.ID)
	if err != nil {
		return err
	}
	if current.Status == domain.StatusArchived {
		return errs.Conflict("archived patient cannot be updated")
	}
	if p.Status != current.Status {
		return errs.Validation("status cannot be changed by PATCH; use the archive endpoint")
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
	if n := generatedTaskCount(plan); n > domain.MaxGeneratedTasks {
		return errs.Validation("plan generates %d tasks, exceeding the limit of %d", n, domain.MaxGeneratedTasks)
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
	if err := validatePlanChange(p); err != nil {
		return err
	}
	result, err := s.store.ApplyPlanChange(ctx, p.ID, p, p.UpdatedBy, "plan updated via PATCH")
	if err != nil {
		return err
	}
	*p = *result.Plan
	return nil
}

func (s *Service) PreviewPlanChange(ctx context.Context, p *domain.Plan) (*domain.PlanChangePreview, error) {
	if err := validatePlanChange(p); err != nil {
		return nil, err
	}
	return s.store.PreviewPlanChange(ctx, p.ID, p)
}

func (s *Service) ConfirmPlanChange(ctx context.Context, p *domain.Plan, operator, reason string) (*domain.PlanChangeResult, error) {
	if err := validatePlanChange(p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(reason) == "" {
		return nil, errs.Validation("reason is required for plan change")
	}
	if len(reason) > domain.MaxNotesLength {
		return nil, errs.Validation("reason must be at most %d characters", domain.MaxNotesLength)
	}
	return s.store.ApplyPlanChange(ctx, p.ID, p, strings.TrimSpace(operator), strings.TrimSpace(reason))
}

func (s *Service) ListPlanChangeHistory(ctx context.Context, id int64) ([]domain.PlanChangeHistory, error) {
	return s.store.ListPlanChangeHistory(ctx, id)
}

func (s *Service) PreviewPlanUpdate(ctx context.Context, p *domain.Plan) (*domain.PlanChangePreview, error) {
	return s.PreviewPlanChange(ctx, p)
}

func (s *Service) ConfirmPlanUpdate(ctx context.Context, p *domain.Plan, operator, reason string) (*domain.PlanChangeResult, error) {
	return s.ConfirmPlanChange(ctx, p, operator, reason)
}

func validatePlanChange(p *domain.Plan) error {
	if p.ID <= 0 {
		return errs.Invalid("plan id is required")
	}
	if err := validatePlan(p); err != nil {
		return err
	}
	if p.EndDate.Before(p.StartDate) {
		return errs.Validation("end_date must not be earlier than start_date")
	}
	p.Tags = normaliseTags(p.Tags)
	if n := generatedTaskCount(p); n > domain.MaxGeneratedTasks {
		return errs.Validation("plan generates %d tasks, exceeding the limit of %d", n, domain.MaxGeneratedTasks)
	}
	return nil
}

func generatedTaskCount(p *domain.Plan) int {
	if p.IntervalDays <= 0 || p.EndDate.Before(p.StartDate) {
		return 0
	}
	days := int((truncateDate(p.EndDate).Unix() - truncateDate(p.StartDate).Unix()) / 86400)
	return days/p.IntervalDays + 1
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

// GenerateRescheduledTasks intentionally shares the inclusive date rule with
// initial plan creation; the end date itself is a valid follow-up day.
func GenerateRescheduledTasks(plan *domain.Plan) []domain.Task { return GenerateTasks(plan) }

func (s *Service) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record) error {
	rec.Result = strings.TrimSpace(rec.Result)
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
	rec.TaskID = taskID
	return s.store.CompleteTask(ctx, taskID, version, rec)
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
