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
	mu         sync.Mutex
	patients   map[int64]*domain.Patient
	plans      map[int64]*domain.Plan
	tasks      map[int64]*domain.Task
	records    map[int64]*domain.Record
	tags       map[string]int64 // name -> id
	tagCreated map[string]time.Time
	pTags      map[int64]map[string]bool // patient id -> tag names
	tTags      map[int64]map[string]bool // task id -> tag names
	history    map[int64][]domain.PlanChangeHistory
	clock      func() time.Time
	nextID     int64
}

func New() *Store {
	return &Store{
		patients: map[int64]*domain.Patient{}, plans: map[int64]*domain.Plan{},
		tasks: map[int64]*domain.Task{}, records: map[int64]*domain.Record{},
		tags: map[string]int64{}, tagCreated: map[string]time.Time{},
		pTags: map[int64]map[string]bool{}, tTags: map[int64]map[string]bool{},
		history: map[int64][]domain.PlanChangeHistory{},
	}
}

func (s *Store) id() int64 { s.nextID++; return s.nextID }
func (s *Store) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}
func (s *Store) WithNow(now func() time.Time) *Store   { s.clock = now; return s }
func (s *Store) SetNow(now func() time.Time)           { s.clock = now }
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
			p.Status, p.UpdatedBy, p.UpdatedAt = domain.StatusArchived, op, cur.UpdatedAt
			p.Version++
		}
	}
	for _, t := range s.tasks {
		if t.PatientID == id && t.Status != domain.TaskCompleted && t.Status != domain.TaskCancelled {
			t.Status, t.UpdatedAt = domain.TaskCancelled, cur.UpdatedAt
			t.Version++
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
	if p.Tags != nil {
		cp.Tags = cloneStrs(p.Tags)
	} else {
		set := map[string]bool{}
		for _, t := range s.tasks {
			if t.PlanID == id {
				for n := range s.tTags[t.ID] {
					set[n] = true
				}
			}
		}
		cp.Tags = sortedKeys(set)
	}
	return &cp, nil
}

func (s *Store) UpdatePlan(ctx context.Context, p *domain.Plan) error {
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
	if p.Status == "" {
		p.Status = cur.Status
	}
	s.plans[p.ID] = p
	return nil
}

func (s *Store) planTasks(planID int64) []domain.Task {
	var out []domain.Task
	for _, t := range s.tasks {
		if t.PlanID == planID {
			cp := *t
			cp.Tags = sortedKeys(s.tTags[t.ID])
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PlannedDate.Before(out[j].PlannedDate) })
	return out
}

func (s *Store) PreviewPlanChange(ctx context.Context, planID int64, proposed *domain.Plan) (*domain.PlanChangePreview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.plans[planID]
	if !ok {
		return nil, errs.NotFound("plan %d not found", planID)
	}
	if cur.Version != proposed.Version || cur.Status == domain.StatusArchived {
		return nil, errs.Conflict("plan was modified, archived, or version mismatch")
	}
	cp := *cur
	cp.Tags = cloneStrs(cur.Tags)
	if cp.Tags == nil {
		cp.Tags = sortedKeys(s.planTaskTags(planID))
	}
	pp := *proposed
	pp.ID = planID
	pp.PatientID = cur.PatientID
	pp.Status = cur.Status
	return domain.BuildPlanChangePreview(&cp, &pp, s.planTasks(planID), s.now()), nil
}

func (s *Store) ApplyPlanChange(ctx context.Context, planID int64, proposed *domain.Plan, operator, reason string) (*domain.PlanChangeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.plans[planID]
	if !ok {
		return nil, errs.NotFound("plan %d not found", planID)
	}
	if cur.Version != proposed.Version || cur.Status == domain.StatusArchived {
		return nil, errs.Conflict("plan was modified, archived, or version mismatch")
	}
	old := *cur
	old.Tags = cloneStrs(cur.Tags)
	if old.Tags == nil {
		old.Tags = sortedKeys(s.planTaskTags(planID))
	}
	pp := *proposed
	pp.ID = planID
	pp.PatientID = cur.PatientID
	pp.Status = cur.Status
	pp.Tags = append([]string(nil), proposed.Tags...)
	preview := domain.BuildPlanChangePreview(&old, &pp, s.planTasks(planID), s.now())
	now := s.now()
	updated := pp
	updated.Version = cur.Version + 1
	updated.CreatedAt, updated.CreatedBy = cur.CreatedAt, cur.CreatedBy
	updated.UpdatedAt, updated.UpdatedBy = now, operator
	s.plans[planID] = &updated
	*proposed = updated
	s.ensureTags(pp.Tags)
	result := &domain.PlanChangeResult{Plan: &updated, Stats: preview.Stats, RescheduleStats: preview.Stats}
	for _, c := range preview.ToCancel {
		if t := s.tasks[c.TaskID]; t != nil {
			t.Status = domain.TaskCancelled
			s.ensureTags(pp.Tags)
			s.tTags[t.ID] = tagSet(pp.Tags)
			t.Tags = append([]string(nil), pp.Tags...)
			t.Version++
			t.UpdatedAt = now
			result.Cancelled = append(result.Cancelled, *t)
		}
	}
	for _, c := range preview.ToAdjust {
		if t := s.tasks[c.TaskID]; t != nil {
			t.PlannedDate, t.OwnerID = c.PlannedDate, pp.OwnerID
			t.Status = domain.TaskPending
			t.Version++
			t.UpdatedAt = now
			s.ensureTags(pp.Tags)
			s.tTags[t.ID] = tagSet(pp.Tags)
			t.Tags = append([]string(nil), pp.Tags...)
			result.Adjusted = append(result.Adjusted, *t)
		}
	}
	for _, c := range preview.ToAdd {
		t := domain.Task{ID: s.id(), PlanID: planID, PatientID: pp.PatientID, OwnerID: pp.OwnerID, PlannedDate: c.PlannedDate, Status: domain.TaskPending, Version: 0, CreatedAt: now, UpdatedAt: now, Tags: append([]string(nil), pp.Tags...)}
		s.tasks[t.ID] = &t
		s.tTags[t.ID] = tagSet(pp.Tags)
		result.Added = append(result.Added, t)
	}
	h := domain.PlanChangeHistory{ID: s.id(), PlanID: planID, Operator: operator, ChangedBy: operator, Reason: reason, ChangeReason: reason, ChangedAt: now, CreatedAt: now, Before: planData(&old), After: planData(&updated), BeforeOwnerID: old.OwnerID, AfterOwnerID: updated.OwnerID, ChangeContent: map[string]any{"stats": preview.Stats, "before": planData(&old), "after": planData(&updated)}}
	s.history[planID] = append(s.history[planID], h)
	result.History = &h
	return result, nil
}

func (s *Store) planTaskTags(planID int64) map[string]bool {
	out := map[string]bool{}
	for _, t := range s.tasks {
		if t.PlanID == planID {
			for n := range s.tTags[t.ID] {
				out[n] = true
			}
		}
	}
	return out
}
func planData(p *domain.Plan) domain.PlanChangeData {
	return domain.PlanChangeData{Name: p.Name, IntervalDays: p.IntervalDays, StartDate: p.StartDate, EndDate: p.EndDate, OwnerID: p.OwnerID, Notes: p.Notes, Tags: append([]string(nil), p.Tags...)}
}
func (s *Store) ListPlanChangeHistory(ctx context.Context, planID int64) ([]domain.PlanChangeHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.plans[planID]; !ok {
		return nil, errs.NotFound("plan %d not found", planID)
	}
	out := append([]domain.PlanChangeHistory(nil), s.history[planID]...)
	for i := range out {
		out[i].Before.Tags = cloneStrs(out[i].Before.Tags)
		out[i].After.Tags = cloneStrs(out[i].After.Tags)
	}
	return out, nil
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
			t.Status, t.UpdatedAt = domain.TaskCancelled, cur.UpdatedAt
			t.Version++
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
		cp := *p
		cp.Tags = cloneStrs(p.Tags)
		out = append(out, cp)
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
		if f.PlanID != 0 && t.PlanID != f.PlanID {
			continue
		}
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

func (s *Store) CompleteTask(ctx context.Context, taskID int64, version int, rec *domain.Record) error {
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
	now := s.now()
	t.Status = domain.TaskCompleted
	t.CompletedAt = &now
	t.RecordID = &rec.ID
	t.Version++
	t.UpdatedAt = now
	return nil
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
		if t.PlannedDate.Before(from) || t.PlannedDate.After(to) {
			continue
		}
		if t.Status == domain.TaskCancelled {
			st.Cancelled++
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
