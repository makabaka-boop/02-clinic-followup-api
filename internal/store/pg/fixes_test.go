//go:build integration

package pg

import (
	"context"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
)

func truncateDate(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// freshStore returns a Store backed by the test database on a clean schema.
func freshStore(t *testing.T) *Store {
	t.Helper()
	s, cleanup := testDB(t)
	t.Cleanup(cleanup)
	return s
}

func mustCreatePatient(t *testing.T, s *Store, name string) *domain.Patient {
	t.Helper()
	p := &domain.Patient{Name: name, Phone: "13800138000", Gender: "male"}
	if err := s.CreatePatient(context.Background(), p); err != nil {
		t.Fatalf("create patient: %v", err)
	}
	return p
}

func mustCreatePlan(t *testing.T, s *Store, plan *domain.Plan) {
	t.Helper()
	start, _ := time.Parse("2006-01-02", "2026-07-01")
	end, _ := time.Parse("2006-01-02", "2026-07-15")
	plan.Name = "test plan"
	plan.IntervalDays = 7
	plan.StartDate = start
	plan.EndDate = end
	plan.OwnerID = "dr1"
	plan.Status = domain.StatusActive
	tasks := genTasks(plan)
	if err := s.CreatePlanWithTasks(context.Background(), plan, tasks); err != nil {
		t.Fatalf("create plan: %v", err)
	}
}

func genTasks(plan *domain.Plan) []domain.Task {
	var tasks []domain.Task
	d := truncateDate(plan.StartDate)
	end := truncateDate(plan.EndDate)
	for !d.After(end) {
		tasks = append(tasks, domain.Task{PatientID: plan.PatientID, OwnerID: plan.OwnerID, PlannedDate: d, Status: domain.TaskPending})
		next := d.AddDate(0, 0, plan.IntervalDays)
		if !next.After(d) {
			break
		}
		d = next
	}
	return tasks
}

// TestPGPatientPatchPreservesStatus: omitting status must not blank it.
func TestPGPatientPatchPreservesStatus(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "Keeper")
	if p.Status != domain.StatusActive {
		t.Fatalf("create status=%q want active", p.Status)
	}
	// Update with empty status (as an HTTP PATCH that omits status would produce).
	p.Name = "Renamed"
	update := &domain.Patient{
		ID: p.ID, Name: "Renamed", Phone: p.Phone, Status: "", Version: p.Version,
	}
	if err := s.UpdatePatient(ctx, update); err != nil {
		t.Fatalf("update: %v", err)
	}
	if update.Status != domain.StatusActive {
		t.Fatalf("update response status=%q want active", update.Status)
	}
	got, err := s.GetPatient(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusActive {
		t.Fatalf("status=%q want active (should be preserved)", got.Status)
	}
}

// TestPGArchivedPatientImmutable: an archived patient cannot be updated.
func TestPGArchivedPatientImmutable(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "Arch")
	if err := s.ArchivePatient(ctx, p.ID, p.Version, "admin"); err != nil {
		t.Fatal(err)
	}
	err := s.UpdatePatient(ctx, &domain.Patient{
		ID: p.ID, Name: "Mutated", Phone: p.Phone, Version: p.Version + 1,
	})
	if err == nil {
		t.Fatal("expected error updating archived patient")
	}
}

// TestPGPlanUpdateSyncsOwner: updating the plan owner pushes to pending tasks.
func TestPGPlanUpdateSyncsOwner(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "OwnerSync")
	plan := &domain.Plan{PatientID: p.ID, Tags: []string{"cardio"}}
	mustCreatePlan(t, s, plan)
	// Same dates/interval, new owner.
	plan.OwnerID = "dr2"
	if err := s.UpdatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatalf("update plan: %v", err)
	}
	tasks, total, err := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr2"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(tasks) != 3 {
		t.Fatalf("expected 3 tasks under new owner, got %d/%d", total, len(tasks))
	}
	old, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1"})
	if len(old) != 0 {
		t.Fatalf("expected 0 tasks under old owner, got %d", len(old))
	}
}

// TestPGPlanUpdateSyncsTags: updating the plan tags pushes to pending tasks.
func TestPGPlanUpdateSyncsTags(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "TagSync")
	plan := &domain.Plan{PatientID: p.ID, Tags: []string{"cardio"}}
	mustCreatePlan(t, s, plan)
	plan.Tags = []string{"neuro"}
	if err := s.UpdatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatalf("update plan: %v", err)
	}
	_, total, err := s.ListTasks(ctx, domain.TaskFilter{Tags: []string{"neuro"}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("expected 3 tasks with new tag, got %d", total)
	}
	cardio, _, _ := s.ListTasks(ctx, domain.TaskFilter{Tags: []string{"cardio"}})
	if len(cardio) != 0 {
		t.Fatalf("expected 0 tasks with old tag, got %d", len(cardio))
	}
}

// TestPGPlanUpdateRegenerates: changing interval regenerates pending tasks, keeps completed.
func TestPGPlanUpdateRegenerates(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "Regen")
	plan := &domain.Plan{PatientID: p.ID}
	mustCreatePlan(t, s, plan)
	before, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1"})
	if len(before) != 3 {
		t.Fatalf("expected 3 initial tasks, got %d", len(before))
	}
	// Complete one task (history must be preserved).
	s.CompleteTask(ctx, before[0].ID, before[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"})
	// Widen interval to 14 days -> 2 pending remain (1 completed kept).
	plan.IntervalDays = 14
	if err := s.UpdatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatalf("update plan: %v", err)
	}
	after, total, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1"})
	if total != 3 { // 1 completed + 2 regenerated pending
		t.Fatalf("expected 3 total tasks after regen, got %d", total)
	}
	pending := 0
	for _, tk := range after {
		if tk.Status == domain.TaskPending {
			pending++
		}
	}
	if pending != 2 {
		t.Fatalf("expected 2 pending, got %d", pending)
	}
}

// TestPGMultiTagFilterIsAND: multi-tag filter is an intersection.
func TestPGMultiTagFilterIsAND(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "Multi")
	// Single-task plans so the counts are easy to reason about.
	day, _ := time.Parse("2006-01-02", "2026-07-01")
	planA := &domain.Plan{PatientID: p.ID, Name: "A", IntervalDays: 7, StartDate: day, EndDate: day, OwnerID: "dr1", Status: domain.StatusActive, Tags: []string{"cardio", "urgent"}}
	if err := s.CreatePlanWithTasks(ctx, planA, genTasks(planA)); err != nil {
		t.Fatal(err)
	}
	planB := &domain.Plan{PatientID: p.ID, Name: "B", IntervalDays: 7, StartDate: day, EndDate: day, OwnerID: "dr1", Status: domain.StatusActive, Tags: []string{"cardio"}}
	if err := s.CreatePlanWithTasks(ctx, planB, genTasks(planB)); err != nil {
		t.Fatal(err)
	}
	// Only planA's task carries both tags.
	_, total, err := s.ListTasks(ctx, domain.TaskFilter{Tags: []string{"cardio", "urgent"}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 task with both tags, got %d", total)
	}
	// cardio alone matches both tasks (2).
	_, cardioTotal, _ := s.ListTasks(ctx, domain.TaskFilter{Tags: []string{"cardio"}})
	if cardioTotal != 2 {
		t.Fatalf("expected 2 tasks with cardio, got %d", cardioTotal)
	}
}

// TestPGRetryOnlyPlannedToInclusive: planned_to is inclusive for retry-only queries.
func TestPGRetryOnlyPlannedToInclusive(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "RetryIncl")
	plan := &domain.Plan{PatientID: p.ID, IntervalDays: 1}
	plan.StartDate, _ = time.Parse("2006-01-02", "2026-07-01")
	plan.EndDate = plan.StartDate
	plan.Name = "retry incl"
	plan.OwnerID = "nurse"
	plan.Status = domain.StatusActive
	if err := s.CreatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatal(err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "nurse"})
	retryDay := items[0].PlannedDate
	if err := s.CompleteTaskWithOutcome(ctx, items[0].ID, items[0].Version,
		&domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone", CreatedBy: "nurse"}, &retryDay); err != nil {
		t.Fatal(err)
	}
	_, total, err := s.ListTasks(ctx, domain.TaskFilter{RetryOnly: true, PlannedTo: retryDay})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 retry task on planned_to day, got %d", total)
	}
}

// TestPGRetryTaskInheritsTags: the retry task inherits source tags.
func TestPGRetryTaskInheritsTags(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "RetryTags")
	plan := &domain.Plan{PatientID: p.ID, Tags: []string{"cardio"}, IntervalDays: 1}
	plan.StartDate, _ = time.Parse("2006-01-02", "2026-07-01")
	plan.EndDate = plan.StartDate
	plan.Name = "retry tags"
	plan.OwnerID = "nurse"
	plan.Status = domain.StatusActive
	if err := s.CreatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatal(err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "nurse"})
	d := plan.StartDate.AddDate(0, 0, 2)
	if err := s.CompleteTaskWithOutcome(ctx, items[0].ID, items[0].Version,
		&domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone", CreatedBy: "nurse"}, &d); err != nil {
		t.Fatal(err)
	}
	_, total, err := s.ListTasks(ctx, domain.TaskFilter{RetryOnly: true, Tags: []string{"cardio"}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 retry task with inherited tag, got %d", total)
	}
}

// TestPGRetryChainFullHistory: querying the chain from a child returns the full chain.
func TestPGRetryChainFullHistory(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "ChainHist")
	plan := &domain.Plan{PatientID: p.ID, IntervalDays: 1}
	plan.StartDate, _ = time.Parse("2006-01-02", "2026-07-01")
	plan.EndDate = plan.StartDate
	plan.Name = "chain hist"
	plan.OwnerID = "nurse"
	plan.Status = domain.StatusActive
	if err := s.CreatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatal(err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "nurse"})
	root := items[0]
	d1 := plan.StartDate.AddDate(0, 0, 2)
	if err := s.CompleteTaskWithOutcome(ctx, root.ID, root.Version,
		&domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone", CreatedBy: "nurse"}, &d1); err != nil {
		t.Fatal(err)
	}
	retries, _, _ := s.ListTasks(ctx, domain.TaskFilter{RetryOnly: true})
	if len(retries) != 1 {
		t.Fatalf("expected 1 retry, got %d", len(retries))
	}
	child := retries[0]
	chain, err := s.ListRetryChain(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 2 {
		t.Fatalf("expected 2 in chain (root+child), got %d", len(chain))
	}
	if chain[0].ID != root.ID || chain[0].RetrySequence != 0 {
		t.Fatalf("expected root first, got %+v", chain[0])
	}
	if chain[1].ID != child.ID || chain[1].RetrySequence != 1 {
		t.Fatalf("expected child second, got %+v", chain[1])
	}
}

// TestPGReassignRecordsOldOwner: from_owner_id is the original owner.
func TestPGReassignRecordsOldOwner(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "XferAudit")
	plan := &domain.Plan{PatientID: p.ID, IntervalDays: 1}
	plan.StartDate, _ = time.Parse("2006-01-02", "2026-07-01")
	plan.EndDate = plan.StartDate
	plan.Name = "xfer audit"
	plan.OwnerID = "old_owner"
	plan.Status = domain.StatusActive
	if err := s.CreatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatal(err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "old_owner"})
	log, err := s.ReassignTask(ctx, items[0].ID, items[0].Version, "new_owner", "coverage", "op")
	if err != nil {
		t.Fatal(err)
	}
	if log.FromOwnerID != "old_owner" {
		t.Fatalf("from_owner_id=%q want old_owner", log.FromOwnerID)
	}
	if log.ToOwnerID != "new_owner" {
		t.Fatalf("to_owner_id=%q want new_owner", log.ToOwnerID)
	}
	// Verify persistence.
	hist, _, _ := s.ListTransferHistory(ctx, domain.TransferFilter{TaskID: items[0].ID})
	if len(hist) != 1 || hist[0].FromOwnerID != "old_owner" {
		t.Fatalf("persisted transfer wrong: %+v", hist)
	}
}

// TestPGRecordPersistsRetryDate: retry_date is stored and returned.
func TestPGRecordPersistsRetryDate(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "RetryDate")
	plan := &domain.Plan{PatientID: p.ID, IntervalDays: 1}
	plan.StartDate, _ = time.Parse("2006-01-02", "2026-07-01")
	plan.EndDate = plan.StartDate
	plan.Name = "retry date"
	plan.OwnerID = "nurse"
	plan.Status = domain.StatusActive
	if err := s.CreatePlanWithTasks(ctx, plan, genTasks(plan)); err != nil {
		t.Fatal(err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "nurse"})
	d := plan.StartDate.AddDate(0, 0, 3)
	if err := s.CompleteTaskWithOutcome(ctx, items[0].ID, items[0].Version,
		&domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone", CreatedBy: "nurse"}, &d); err != nil {
		t.Fatal(err)
	}
	records, err := s.ListRecords(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].RetryDate == nil {
		t.Fatalf("expected retry_date persisted, got %+v", records)
	}
	if !truncateDate(*records[0].RetryDate).Equal(truncateDate(d)) {
		t.Fatalf("retry_date=%v want %v", records[0].RetryDate, d)
	}
}

// TestPGPatientListReturnsTags: patient pagination list includes tags.
func TestPGPatientListReturnsTags(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := &domain.Patient{Name: "TaggedList", Phone: "13800138000", Tags: []string{"diabetes"}}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	items, _, err := s.ListPatients(ctx, domain.PatientFilter{PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, it := range items {
		if it.ID == p.ID {
			for _, tg := range it.Tags {
				if tg == "diabetes" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("patient list missing tags: %+v", items)
	}
}

// TestPGPlanListReturnsTags: plan pagination list includes tags.
func TestPGPlanListReturnsTags(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	p := mustCreatePatient(t, s, "PlanListTags")
	plan := &domain.Plan{PatientID: p.ID, Tags: []string{"cardio"}}
	mustCreatePlan(t, s, plan)
	items, _, err := s.ListPlans(ctx, domain.PlanFilter{PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, it := range items {
		if it.ID == plan.ID {
			for _, tg := range it.Tags {
				if tg == "cardio" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("plan list missing tags: %+v", items)
	}
}
