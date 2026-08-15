// Package mock is an in-memory domain.Store for testing the service and HTTP
// layers without a database. It honours optimistic concurrency via Version.
package mock

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/errs"
)

type Store struct {
	mu          sync.Mutex
	patients    map[int64]*domain.Patient
	plans       map[int64]*domain.Plan
	tasks       map[int64]*domain.Task
	records     map[int64]*domain.Record
	tags        map[string]int64 // name -> id
	tagCreated  map[string]time.Time
	pTags       map[int64]map[string]bool // patient id -> tag names
	tTags       map[int64]map[string]bool // task id -> tag names
	rules       map[int64]*domain.MetricRule
	metrics     map[int64]*domain.TaskMetric  // task_metric id -> value
	taskMetrics map[int64][]domain.TaskMetric // task id -> submitted metrics
	alerts      map[int64]*domain.Alert
	alertLogs   map[int64][]*domain.AlertLog // alert id -> logs (chronological)
	nextID      int64
}

func New() *Store {
	return &Store{
		patients: map[int64]*domain.Patient{}, plans: map[int64]*domain.Plan{},
		tasks: map[int64]*domain.Task{}, records: map[int64]*domain.Record{},
		tags: map[string]int64{}, tagCreated: map[string]time.Time{},
		pTags: map[int64]map[string]bool{}, tTags: map[int64]map[string]bool{},
		rules: map[int64]*domain.MetricRule{}, metrics: map[int64]*domain.TaskMetric{},
		taskMetrics: map[int64][]domain.TaskMetric{}, alerts: map[int64]*domain.Alert{},
		alertLogs: map[int64][]*domain.AlertLog{},
	}
}

func (s *Store) id() int64                             { s.nextID++; return s.nextID }
func (s *Store) now() time.Time                        { return time.Now() }
func (s *Store) Ping(context.Context) error            { return nil }
func (s *Store) Migrate(context.Context, string) error { return nil }

func (s *Store) ensureTags(names []string) {
	for _, n := range names {
		if n != "" {
			if _, ok := s.tags[n]; !ok {
				s.tags[n] = s.id()
				s.tagCreated[n] = s.now()
			}
		}
	}
}

func tagSet(names []string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		if n != "" {
			m[n] = true
		}
	}
	return m
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func cloneStrs(src []string) []string {
	if src == nil {
		return nil
	}
	return append([]string(nil), src...)
}

func clonePatient(p *domain.Patient) *domain.Patient {
	cp := *p
	cp.Tags = cloneStrs(p.Tags)
	return &cp
}

func (s *Store) CreatePatient(ctx context.Context, p *domain.Patient) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.ID = s.id()
	p.Version = 0
	p.Status = domain.StatusActive
	p.CreatedAt = s.now()
	p.UpdatedAt = p.CreatedAt
	s.patients[p.ID] = clonePatient(p)
	s.ensureTags(p.Tags)
	s.pTags[p.ID] = tagSet(p.Tags)
	p.Tags = sortedKeys(s.pTags[p.ID])
	return nil
}

func (s *Store) GetPatient(ctx context.Context, id int64) (*domain.Patient, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.patients[id]
	if !ok {
		return nil, errs.NotFound("patient %d not found", id)
	}
	cp := clonePatient(p)
	cp.Tags = sortedKeys(s.pTags[id])
	return cp, nil
}

func (s *Store) UpdatePatient(ctx context.Context, p *domain.Patient) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.patients[p.ID]
	if !ok {
		return errs.NotFound("patient %d not found", p.ID)
	}
	if cur.Version != p.Version {
		return errs.Conflict("patient was modified by another user (version mismatch)")
	}
	if cur.Status == domain.StatusArchived {
		return errs.Conflict("archived patient cannot be updated")
	}
	p.Version = cur.Version + 1
	p.UpdatedAt = s.now()
	p.CreatedAt, p.CreatedBy = cur.CreatedAt, cur.CreatedBy
	if p.Status == "" {
		p.Status = cur.Status
	}
	s.patients[p.ID] = clonePatient(p)
	s.ensureTags(p.Tags)
	s.pTags[p.ID] = tagSet(p.Tags)
	p.Tags = sortedKeys(s.pTags[p.ID])
	if p.Status == domain.StatusArchived {
		for _, plan := range s.plans {
			if plan.PatientID == p.ID && plan.Status != domain.StatusArchived {
				plan.Status = domain.StatusArchived
				plan.Version++
				plan.UpdatedBy, plan.UpdatedAt = p.UpdatedBy, p.UpdatedAt
			}
		}
		for _, t := range s.tasks {
			if t.PatientID == p.ID && t.Status != domain.TaskCompleted && t.Status != domain.TaskCancelled {
				t.Status = domain.TaskCancelled
				t.Version++
				t.UpdatedAt = p.UpdatedAt
			}
		}
	}
	return nil
}

func (s *Store) ArchivePatient(ctx context.Context, id int64, version int, op string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.patients[id]
	if !ok {
		return errs.NotFound("patient %d not found", id)
	}
	if cur.Version != version || cur.Status == domain.StatusArchived {
		return errs.Conflict("patient was modified by another user (version mismatch)")
	}
	cur.Status = domain.StatusArchived
	cur.Version++
	cur.UpdatedBy = op
	cur.UpdatedAt = s.now()
	for _, p := range s.plans {
		if p.PatientID == id && p.Status != domain.StatusArchived {
			p.Status = domain.StatusArchived
			p.Version++
			p.UpdatedBy, p.UpdatedAt = op, cur.UpdatedAt
		}
	}
	for _, t := range s.tasks {
		if t.PatientID == id && t.Status != domain.TaskCompleted && t.Status != domain.TaskCancelled {
			t.Status = domain.TaskCancelled
			t.Version++
			t.UpdatedAt = cur.UpdatedAt
		}
	}
	return nil
}

func (s *Store) ListPatients(ctx context.Context, f domain.PatientFilter) ([]domain.Patient, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sel []*domain.Patient
	for _, p := range s.patients {
		if f.Status != "" && p.Status != f.Status {
			continue
		}
		if f.Tag != "" && !s.pTags[p.ID][f.Tag] {
			continue
		}
		if f.Q != "" {
			q := strings.ToLower(f.Q)
			if !strings.Contains(strings.ToLower(p.Name), q) && !strings.Contains(strings.ToLower(p.Phone), q) {
				continue
			}
		}
		sel = append(sel, p)
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].ID > sel[j].ID })
	total := len(sel)
	st, en := pageBounds(total, f.Page, f.PerPage)
	out := make([]domain.Patient, 0, en-st)
	for _, p := range sel[st:en] {
		cp := clonePatient(p)
		cp.Tags = sortedKeys(s.pTags[p.ID])
		out = append(out, *cp)
	}
	return out, total, nil
}

func (s *Store) CreatePlanWithTasks(ctx context.Context, plan *domain.Plan, tasks []domain.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.patients[plan.PatientID]; !ok {
		return errs.Validation("patient %d does not exist", plan.PatientID)
	}
	plan.ID = s.id()
	plan.Version = 0
	plan.Status = domain.StatusActive
	plan.CreatedAt = s.now()
	plan.UpdatedAt = plan.CreatedAt
	s.plans[plan.ID] = plan
	for k := range tasks {
		t := tasks[k]
		t.ID = s.id()
		t.PlanID, t.PatientID, t.OwnerID = plan.ID, plan.PatientID, plan.OwnerID
		t.Status = domain.TaskPending
		t.Version = 0
		t.CreatedAt = s.now()
		t.UpdatedAt = t.CreatedAt
		cp := t
		s.tasks[t.ID] = &cp
		if len(plan.Tags) > 0 {
			s.ensureTags(plan.Tags)
			s.tTags[t.ID] = tagSet(plan.Tags)
		}
	}
	return nil
}

func (s *Store) GetPlan(ctx context.Context, id int64) (*domain.Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, errs.NotFound("plan %d not found", id)
	}
	cp := *p
	set := map[string]bool{}
	for _, t := range s.tasks {
		if t.PlanID == id {
			for n := range s.tTags[t.ID] {
				set[n] = true
			}
		}
	}
	cp.Tags = sortedKeys(set)
	return &cp, nil
}

func (s *Store) UpdatePlan(ctx context.Context, p *domain.Plan, generated []domain.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.plans[p.ID]
	if !ok {
		return errs.NotFound("plan %d not found", p.ID)
	}
	if cur.Version != p.Version || cur.Status == domain.StatusArchived {
		return errs.Conflict("plan was modified, archived, or version mismatch")
	}
	p.Version = cur.Version + 1
	p.UpdatedAt = s.now()
	p.CreatedAt, p.CreatedBy = cur.CreatedAt, cur.CreatedBy
	p.PatientID, p.Status = cur.PatientID, cur.Status
	s.plans[p.ID] = p

	var mutable []*domain.Task
	completedDates := map[string]bool{}
	for _, t := range s.tasks {
		if t.PlanID != p.ID {
			continue
		}
		if t.Status == domain.TaskCompleted {
			completedDates[t.PlannedDate.Format("2006-01-02")] = true
		} else if t.Status != domain.TaskCancelled {
			mutable = append(mutable, t)
		}
		s.ensureTags(p.Tags)
		s.tTags[t.ID] = tagSet(p.Tags)
	}
	sort.Slice(mutable, func(i, j int) bool { return mutable[i].PlannedDate.Before(mutable[j].PlannedDate) })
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
		mutable[i].PlannedDate = desired[i].PlannedDate
		mutable[i].OwnerID = p.OwnerID
		mutable[i].Status = domain.TaskPending
		mutable[i].Version++
		mutable[i].UpdatedAt = p.UpdatedAt
	}
	for _, t := range mutable[n:] {
		t.Status = domain.TaskCancelled
		t.Version++
		t.UpdatedAt = p.UpdatedAt
	}
	for _, src := range desired[n:] {
		t := src
		t.ID = s.id()
		t.PlanID, t.PatientID, t.OwnerID = p.ID, p.PatientID, p.OwnerID
		t.Status, t.Version = domain.TaskPending, 0
		t.CreatedAt, t.UpdatedAt = p.UpdatedAt, p.UpdatedAt
		s.tasks[t.ID] = &t
		s.ensureTags(p.Tags)
		s.tTags[t.ID] = tagSet(p.Tags)
	}
	return nil
}

func (s *Store) ArchivePlan(ctx context.Context, id int64, version int, op string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.plans[id]
	if !ok {
		return errs.NotFound("plan %d not found", id)
	}
	if cur.Version != version || cur.Status == domain.StatusArchived {
		return errs.Conflict("plan was modified by another user (version mismatch)")
	}
	cur.Status = domain.StatusArchived
	cur.Version++
	cur.UpdatedBy = op
	cur.UpdatedAt = s.now()
	for _, t := range s.tasks {
		if t.PlanID == id && t.Status != domain.TaskCompleted && t.Status != domain.TaskCancelled {
			t.Status = domain.TaskCancelled
			t.Version++
			t.UpdatedAt = cur.UpdatedAt
		}
	}
	return nil
}

func (s *Store) ListPlans(ctx context.Context, f domain.PlanFilter) ([]domain.Plan, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sel []*domain.Plan
	for _, p := range s.plans {
		if f.PatientID != 0 && p.PatientID != f.PatientID {
			continue
		}
		if f.OwnerID != "" && p.OwnerID != f.OwnerID {
			continue
		}
		if f.Status != "" && p.Status != f.Status {
			continue
		}
		sel = append(sel, p)
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].ID > sel[j].ID })
	total := len(sel)
	st, en := pageBounds(total, f.Page, f.PerPage)
	out := make([]domain.Plan, 0, en-st)
	for _, p := range sel[st:en] {
		out = append(out, *p)
	}
	return out, total, nil
}

func (s *Store) GetTask(ctx context.Context, id int64) (*domain.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return nil, errs.NotFound("task %d not found", id)
	}
	cp := *t
	cp.Tags = sortedKeys(s.tTags[id])
	return &cp, nil
}

func (s *Store) ListTasks(ctx context.Context, f domain.TaskFilter) ([]domain.Task, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sel []*domain.Task
	for _, t := range s.tasks {
		if f.OwnerID != "" && t.OwnerID != f.OwnerID {
			continue
		}
		if f.Status != "" && t.Status != f.Status {
			continue
		}
		if !f.PlannedFrom.IsZero() && t.PlannedDate.Before(f.PlannedFrom) {
			continue
		}
		if !f.PlannedTo.IsZero() && t.PlannedDate.After(f.PlannedTo) {
			continue
		}
		if !allTags(s.tTags[t.ID], f.Tags) {
			continue
		}
		if f.HasOpenAlert && !s.taskHasOpenAlert(t.ID) {
			continue
		}
		sel = append(sel, t)
	}
	sort.Slice(sel, func(i, j int) bool {
		if sel[i].PlannedDate.Equal(sel[j].PlannedDate) {
			return sel[i].ID < sel[j].ID
		}
		return sel[i].PlannedDate.Before(sel[j].PlannedDate)
	})
	total := len(sel)
	st, en := pageBounds(total, f.Page, f.PerPage)
	out := make([]domain.Task, 0, en-st)
	for _, t := range sel[st:en] {
		cp := *t
		cp.Tags = sortedKeys(s.tTags[t.ID])
		out = append(out, cp)
	}
	return out, total, nil
}

func (s *Store) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record, metrics []domain.MetricValue, alerts []domain.Alert) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[taskID]
	if !ok {
		return errs.NotFound("task %d not found", taskID)
	}
	if t.Status != domain.TaskPending && t.Status != domain.TaskOverdue {
		return errs.Conflict("task in status %s cannot be completed", t.Status)
	}
	if p := s.plans[t.PlanID]; p == nil || p.Status != domain.StatusActive {
		return errs.Conflict("task belongs to an archived plan")
	}
	if p := s.patients[t.PatientID]; p == nil || p.Status != domain.StatusActive {
		return errs.Conflict("task belongs to an archived patient")
	}
	if t.Version != version {
		return errs.Conflict("task was modified by another user (version mismatch)")
	}
	rec.ID = s.id()
	rec.TaskID = taskID
	rec.CreatedAt = s.now()
	s.records[rec.ID] = rec
	for k := range metrics {
		mv := metrics[k]
		tm := domain.TaskMetric{
			ID: s.id(), TaskID: taskID, RecordID: rec.ID, PatientID: t.PatientID,
			Metric: mv.Metric, Value: mv.Value, CreatedAt: s.now(),
		}
		s.metrics[tm.ID] = &tm
		s.taskMetrics[taskID] = append(s.taskMetrics[taskID], tm)
	}
	now := s.now()
	t.Status = domain.TaskCompleted
	t.CompletedAt = &now
	t.RecordID = &rec.ID
	t.Version++
	t.UpdatedAt = now
	for k := range alerts {
		a := alerts[k]
		a.ID = s.id()
		a.PatientID = t.PatientID
		a.TaskID = taskID
		rid := rec.ID
		a.RecordID = &rid
		a.Status = domain.AlertPending
		a.Version = 0
		a.CreatedAt = now
		a.UpdatedAt = now
		a.CreatedBy = rec.CreatedBy
		s.alerts[a.ID] = &a
		s.alertLogs[a.ID] = append(s.alertLogs[a.ID], &domain.AlertLog{
			ID: s.id(), AlertID: a.ID, Action: domain.AlertActionCreated,
			FromStatus: "", ToStatus: domain.AlertPending,
			FromLevel: "", ToLevel: a.Level, Operator: rec.CreatedBy,
			CreatedAt: now,
		})
	}
	return nil
}

func (s *Store) taskHasOpenAlert(taskID int64) bool {
	for _, a := range s.alerts {
		if a.TaskID == taskID && (a.Status == domain.AlertPending || a.Status == domain.AlertAcknowledged) {
			return true
		}
	}
	return false
}

func (s *Store) BatchMarkOverdue(ctx context.Context, cutoff time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.tasks {
		plan := s.plans[t.PlanID]
		patient := s.patients[t.PatientID]
		if t.Status == domain.TaskPending && plan != nil && plan.Status == domain.StatusActive && patient != nil && patient.Status == domain.StatusActive && t.PlannedDate.Before(cutoff) {
			t.Status = domain.TaskOverdue
			t.Version++
			t.UpdatedAt = s.now()
			n++
		}
	}
	return n, nil
}

func (s *Store) ListRecords(ctx context.Context, taskID int64) ([]domain.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[taskID]; !ok {
		return nil, errs.NotFound("task %d not found", taskID)
	}
	var items []domain.Record
	for _, r := range s.records {
		if r.TaskID == taskID {
			items = append(items, *r)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID > items[j].ID })
	return items, nil
}

func (s *Store) ListTags(ctx context.Context) ([]domain.Tag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]domain.Tag, 0, len(s.tags))
	for n, id := range s.tags {
		items = append(items, domain.Tag{ID: id, Name: n, CreatedAt: s.tagCreated[n]})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items, nil
}

func (s *Store) Stats(ctx context.Context, from, to time.Time) (*domain.Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &domain.Stats{From: from, To: to}
	work := map[string]*domain.OwnerWorkload{}
	for _, t := range s.tasks {
		if t.Status == domain.TaskCancelled {
			continue
		}
		if t.PlannedDate.Before(from) || t.PlannedDate.After(to) {
			continue
		}
		st.Total++
		incStatus(&st.Completed, &st.Overdue, &st.Pending, t.Status)
		ow, ok := work[t.OwnerID]
		if !ok {
			ow = &domain.OwnerWorkload{OwnerID: t.OwnerID}
			work[t.OwnerID] = ow
		}
		ow.Total++
		incStatus(&ow.Completed, &ow.Overdue, &ow.Pending, t.Status)
	}
	if st.Total > 0 {
		st.CompletionRate = round2(float64(st.Completed) / float64(st.Total))
	}
	for _, ow := range work {
		if ow.Total > 0 {
			ow.Rate = round2(float64(ow.Completed) / float64(ow.Total))
		}
		st.OwnerWorkload = append(st.OwnerWorkload, *ow)
	}
	sort.Slice(st.OwnerWorkload, func(i, j int) bool { return st.OwnerWorkload[i].Total > st.OwnerWorkload[j].Total })
	return st, nil
}

func incStatus(completed, overdue, pending *int, status string) {
	switch status {
	case domain.TaskCompleted:
		*completed++
	case domain.TaskOverdue:
		*overdue++
	case domain.TaskPending:
		*pending++
	}
}

func pageBounds(total, page, perPage int) (int, int) {
	if perPage <= 0 {
		perPage = domain.DefaultPerPage
	}
	if page <= 0 {
		page = 1
	}
	start := (page - 1) * perPage
	if start > total {
		start = total
	}
	end := start + perPage
	if end > total {
		end = total
	}
	return start, end
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

func allTags(set map[string]bool, want []string) bool {
	for _, n := range want {
		if !set[n] {
			return false
		}
	}
	return true
}

// --- metric rules -------------------------------------------------------

func (s *Store) CreateMetricRule(ctx context.Context, r *domain.MetricRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.ID = s.id()
	r.Version = 0
	r.CreatedAt = s.now()
	r.UpdatedAt = r.CreatedAt
	cp := *r
	s.rules[r.ID] = &cp
	return nil
}

func (s *Store) GetMetricRule(ctx context.Context, id int64) (*domain.MetricRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rules[id]
	if !ok {
		return nil, errs.NotFound("metric rule %d not found", id)
	}
	cp := *r
	return &cp, nil
}

func (s *Store) UpdateMetricRule(ctx context.Context, r *domain.MetricRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.rules[r.ID]
	if !ok {
		return errs.NotFound("metric rule %d not found", r.ID)
	}
	if cur.Version != r.Version {
		return errs.Conflict("metric rule was modified by another user (version mismatch)")
	}
	r.Version = cur.Version + 1
	r.CreatedAt = cur.CreatedAt
	r.CreatedBy = cur.CreatedBy
	r.UpdatedAt = s.now()
	cp := *r
	s.rules[r.ID] = &cp
	return nil
}

func (s *Store) ListMetricRules(ctx context.Context, f domain.MetricRuleFilter) ([]domain.MetricRule, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sel []*domain.MetricRule
	for _, r := range s.rules {
		if f.Metric != "" && r.Metric != f.Metric {
			continue
		}
		if f.Enabled == "true" && !r.Enabled {
			continue
		}
		if f.Enabled == "false" && r.Enabled {
			continue
		}
		sel = append(sel, r)
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].ID < sel[j].ID })
	total := len(sel)
	st, en := pageBounds(total, f.Page, f.PerPage)
	out := make([]domain.MetricRule, 0, en-st)
	for _, r := range sel[st:en] {
		out = append(out, *r)
	}
	return out, total, nil
}

func (s *Store) ListEnabledMetricRules(ctx context.Context) ([]domain.MetricRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.MetricRule
	for _, r := range s.rules {
		if r.Enabled {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// --- alerts & risk ------------------------------------------------------

func (s *Store) ListAlerts(ctx context.Context, f domain.AlertFilter) ([]domain.Alert, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sel []*domain.Alert
	for _, a := range s.alerts {
		if f.PatientID != 0 && a.PatientID != f.PatientID {
			continue
		}
		if f.TaskID != 0 && a.TaskID != f.TaskID {
			continue
		}
		if f.Level != "" && a.Level != f.Level {
			continue
		}
		if f.Status != "" && a.Status != f.Status {
			continue
		}
		if !f.From.IsZero() && a.CreatedAt.Before(f.From) {
			continue
		}
		if !f.To.IsZero() && a.CreatedAt.After(f.To) {
			continue
		}
		sel = append(sel, a)
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].ID > sel[j].ID })
	total := len(sel)
	st, en := pageBounds(total, f.Page, f.PerPage)
	out := make([]domain.Alert, 0, en-st)
	for _, a := range sel[st:en] {
		out = append(out, *a)
	}
	return out, total, nil
}

func (s *Store) GetAlert(ctx context.Context, id int64) (*domain.Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.alerts[id]
	if !ok {
		return nil, errs.NotFound("alert %d not found", id)
	}
	cp := *a
	return &cp, nil
}

func (s *Store) transitionAlert(id int64, version int, op, note, wantStatus, toStatus, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.alerts[id]
	if !ok {
		return errs.NotFound("alert %d not found", id)
	}
	if a.Status != wantStatus {
		return errs.Conflict("alert %d is %s; cannot %s (expected %s)", id, a.Status, action, wantStatus)
	}
	if a.Version != version {
		return errs.Conflict("alert was modified by another user (version mismatch)")
	}
	// Snapshot the prior status for the audit log.
	prevStatus := a.Status
	prevLevel := a.Level
	now := s.now()
	a.Status = toStatus
	switch toStatus {
	case domain.AlertAcknowledged:
		a.AcknowledgedAt = &now
	case domain.AlertResolved:
		a.ResolvedAt = &now
	}
	a.Version++
	a.UpdatedAt = now
	log := &domain.AlertLog{
		ID: s.id(), AlertID: id, Action: action,
		FromStatus: prevStatus, ToStatus: toStatus,
		FromLevel: prevLevel, ToLevel: prevLevel,
		Operator: op, Note: note, CreatedAt: now,
	}
	s.alertLogs[id] = append(s.alertLogs[id], log)
	return nil
}

func (s *Store) AcknowledgeAlert(ctx context.Context, id int64, version int, op, note string) error {
	return s.transitionAlert(id, version, op, note, domain.AlertPending, domain.AlertAcknowledged, domain.AlertActionAcknowledged)
}

func (s *Store) ResolveAlert(ctx context.Context, id int64, version int, op, note string) error {
	return s.transitionAlert(id, version, op, note, domain.AlertAcknowledged, domain.AlertResolved, domain.AlertActionResolved)
}

func (s *Store) ListAlertLogs(ctx context.Context, alertID int64) ([]domain.AlertLog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.alerts[alertID]; !ok {
		return nil, errs.NotFound("alert %d not found", alertID)
	}
	logs := s.alertLogs[alertID]
	out := make([]domain.AlertLog, 0, len(logs))
	for _, l := range logs {
		out = append(out, *l)
	}
	return out, nil
}

func (s *Store) RiskStats(ctx context.Context, f domain.RiskStatsFilter) (*domain.RiskStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := &domain.RiskStats{PatientID: f.PatientID, From: f.From, To: f.To}
	byLevel := map[string]int{}
	for _, a := range s.alerts {
		if f.PatientID != 0 && a.PatientID != f.PatientID {
			continue
		}
		if !f.From.IsZero() && a.CreatedAt.Before(f.From) {
			continue
		}
		if !f.To.IsZero() && a.CreatedAt.After(f.To) {
			continue
		}
		st.Total++
		byLevel[a.Level]++
		switch a.Status {
		case domain.AlertPending:
			st.Pending++
		case domain.AlertAcknowledged:
			st.Acknowledged++
		case domain.AlertResolved:
			st.Resolved++
		}
	}
	st.Unprocessed = st.Pending + st.Acknowledged
	for _, lvl := range []string{domain.AlertHigh, domain.AlertMedium, domain.AlertLow} {
		if n := byLevel[lvl]; n > 0 {
			st.ByLevel = append(st.ByLevel, domain.LevelCount{Level: lvl, Count: n})
		}
	}
	return st, nil
}

func (s *Store) PatientRiskSummary(ctx context.Context, patientID int64) (*domain.RiskSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := &domain.RiskSummary{PatientID: patientID}
	for _, a := range s.alerts {
		if a.PatientID != patientID {
			continue
		}
		if a.Status != domain.AlertPending && a.Status != domain.AlertAcknowledged {
			continue
		}
		rs.OpenCount++
		switch a.Level {
		case domain.AlertHigh:
			rs.HighOpenCount++
		case domain.AlertMedium:
			rs.MediumOpenCount++
		case domain.AlertLow:
			rs.LowOpenCount++
		}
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
