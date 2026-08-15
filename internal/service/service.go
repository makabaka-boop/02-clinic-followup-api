// Package service contains the business logic layer: input validation,
// follow-up task generation from a plan, and orchestration of store calls.
// The service depends only on the domain.Store interface, so it is fully
// testable with the in-memory mock store.
package service

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/errs"
)

var phoneRE = regexp.MustCompile(`^\+?\d{6,15}$`)

var metricRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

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
	cur, err := s.store.GetPlan(ctx, p.ID)
	if err != nil {
		return err
	}
	if cur.Status == domain.StatusArchived {
		return errs.Conflict("plan is archived; cannot update")
	}
	// Treat omitted dates as "keep current" so a partial body does not corrupt
	// the schedule (a zero date would otherwise look like a schedule change).
	if p.StartDate.IsZero() {
		p.StartDate = cur.StartDate
	}
	if p.EndDate.IsZero() {
		p.EndDate = cur.EndDate
	}
	if p.EndDate.Before(p.StartDate) {
		return errs.Validation("end_date must not be earlier than start_date")
	}
	// patient_id is immutable and lifecycle status is managed by the archive
	// endpoint; carry both over from the current plan so the store always
	// receives a fully-populated plan.
	p.PatientID = cur.PatientID
	p.Status = cur.Status
	p.CreatedAt = cur.CreatedAt
	p.CreatedBy = cur.CreatedBy
	// Regenerate the pending task set when schedule-relevant fields change so
	// existing tasks pick up the new owner, planned dates and tags. When only
	// the name, notes or tags change, the store reconciles owner/tags in place
	// and preserves task identities.
	regenerate := cur.OwnerID != p.OwnerID ||
		!truncateDate(cur.StartDate).Equal(truncateDate(p.StartDate)) ||
		!truncateDate(cur.EndDate).Equal(truncateDate(p.EndDate)) ||
		cur.IntervalDays != p.IntervalDays
	var tasks []domain.Task
	if regenerate {
		tasks = GenerateTasks(p)
		if len(tasks) == 0 {
			return errs.Validation("plan produces no tasks; check date range and interval")
		}
		if len(tasks) > domain.MaxGeneratedTasks {
			return errs.Validation("plan generates %d tasks, exceeding the limit of %d", len(tasks), domain.MaxGeneratedTasks)
		}
	}
	p.Tags = normaliseTags(p.Tags)
	return s.store.UpdatePlan(ctx, p, tasks, regenerate)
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

func (s *Service) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record, metrics []domain.MetricValue) error {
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
	if err := validateMetrics(metrics); err != nil {
		return err
	}
	alerts, err := s.evaluateMetrics(ctx, metrics)
	if err != nil {
		return err
	}
	rec.TaskID = taskID
	return s.store.CompleteTask(ctx, taskID, version, rec, metrics, alerts)
}

func validateMetrics(metrics []domain.MetricValue) error {
	if len(metrics) > domain.MaxMetricsPerTask {
		return errs.Validation("at most %d metrics may be submitted per task", domain.MaxMetricsPerTask)
	}
	seen := map[string]bool{}
	for i := range metrics {
		metrics[i].Metric = strings.TrimSpace(metrics[i].Metric)
		m := metrics[i].Metric
		if m == "" {
			return errs.Validation("metric name is required")
		}
		if !metricRE.MatchString(m) {
			return errs.Validation("metric %q must be lowercase letters, digits or underscores (max %d chars)", m, domain.MaxMetricNameLen)
		}
		if seen[m] {
			return errs.Validation("duplicate metric %q", m)
		}
		seen[m] = true
		if math.IsNaN(metrics[i].Value) || math.IsInf(metrics[i].Value, 0) {
			return errs.Validation("metric %q value must be a finite number", m)
		}
	}
	return nil
}

// evaluateMetrics loads the enabled metric rules and produces an alert for
// every submitted value that breaches a rule's thresholds.
func (s *Service) evaluateMetrics(ctx context.Context, metrics []domain.MetricValue) ([]domain.Alert, error) {
	if len(metrics) == 0 {
		return nil, nil
	}
	rules, err := s.store.ListEnabledMetricRules(ctx)
	if err != nil {
		return nil, err
	}
	byMetric := make(map[string]*domain.MetricRule, len(rules))
	for i := range rules {
		byMetric[rules[i].Metric] = &rules[i]
	}
	var alerts []domain.Alert
	for i := range metrics {
		mv := metrics[i]
		rule := byMetric[mv.Metric]
		if rule == nil {
			continue
		}
		level, msg := evaluateRule(rule, mv.Value)
		if level == "" {
			continue
		}
		alerts = append(alerts, domain.Alert{
			Metric: rule.Metric, RuleID: rule.ID, Value: mv.Value,
			Level: level, Message: msg,
		})
	}
	return alerts, nil
}

// evaluateRule maps a value to an alert level (low/medium/high) against the
// rule's thresholds. A value strictly greater than a threshold triggers the
// corresponding severity; an empty level means no alert.
func evaluateRule(rule *domain.MetricRule, value float64) (string, string) {
	level := ""
	threshold := 0.0
	if rule.HighThreshold != nil && value > *rule.HighThreshold {
		level, threshold = domain.AlertHigh, *rule.HighThreshold
	} else if rule.MediumThreshold != nil && value > *rule.MediumThreshold {
		level, threshold = domain.AlertMedium, *rule.MediumThreshold
	} else if rule.LowThreshold != nil && value > *rule.LowThreshold {
		level, threshold = domain.AlertLow, *rule.LowThreshold
	}
	if level == "" {
		return "", ""
	}
	msg := fmt.Sprintf("%s=%.2f", rule.Metric, value)
	if rule.Unit != "" {
		msg += " " + rule.Unit
	}
	msg += fmt.Sprintf(" exceeds %s threshold %.2f", level, threshold)
	if len(msg) > domain.MaxAlertMessageLen {
		msg = msg[:domain.MaxAlertMessageLen]
	}
	return level, msg
}

func (s *Service) CreateMetricRule(ctx context.Context, r *domain.MetricRule) error {
	if err := validateMetricRule(r); err != nil {
		return err
	}
	return s.store.CreateMetricRule(ctx, r)
}

func (s *Service) UpdateMetricRule(ctx context.Context, r *domain.MetricRule) error {
	if err := validateMetricRule(r); err != nil {
		return err
	}
	return s.store.UpdateMetricRule(ctx, r)
}

func validateMetricRule(r *domain.MetricRule) error {
	r.Metric = strings.TrimSpace(r.Metric)
	r.Name = strings.TrimSpace(r.Name)
	r.Unit = strings.TrimSpace(r.Unit)
	if r.Metric == "" {
		return errs.Validation("metric is required")
	}
	if !metricRE.MatchString(r.Metric) {
		return errs.Validation("metric must be lowercase letters, digits or underscores (max %d chars)", domain.MaxMetricNameLen)
	}
	if r.Name == "" {
		return errs.Validation("rule name is required")
	}
	if r.LowThreshold == nil && r.MediumThreshold == nil && r.HighThreshold == nil {
		return errs.Validation("at least one threshold must be set")
	}
	if r.LowThreshold != nil && r.MediumThreshold != nil && *r.LowThreshold > *r.MediumThreshold {
		return errs.Validation("low_threshold must not exceed medium_threshold")
	}
	if r.MediumThreshold != nil && r.HighThreshold != nil && *r.MediumThreshold > *r.HighThreshold {
		return errs.Validation("medium_threshold must not exceed high_threshold")
	}
	if r.LowThreshold != nil && r.HighThreshold != nil && *r.LowThreshold > *r.HighThreshold {
		return errs.Validation("low_threshold must not exceed high_threshold")
	}
	return nil
}

func (s *Service) AcknowledgeAlert(ctx context.Context, id int64, version int, op, note string) error {
	note = strings.TrimSpace(note)
	return s.store.AcknowledgeAlert(ctx, id, version, op, note)
}

func (s *Service) ResolveAlert(ctx context.Context, id int64, version int, op, note string) error {
	note = strings.TrimSpace(note)
	return s.store.ResolveAlert(ctx, id, version, op, note)
}

func (s *Service) RiskStats(ctx context.Context, f domain.RiskStatsFilter) (*domain.RiskStats, error) {
	return s.store.RiskStats(ctx, f)
}

func (s *Service) PatientRiskSummary(ctx context.Context, patientID int64) (*domain.RiskSummary, error) {
	return s.store.PatientRiskSummary(ctx, patientID)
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
