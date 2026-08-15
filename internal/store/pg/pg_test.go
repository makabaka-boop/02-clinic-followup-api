//go:build integration

package pg

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
)

// This integration test validates the PostgreSQL SQL against a real database.
// Run with:   TEST_DATABASE_URL=postgres://user:pass@host:5432/db?sslmode=disable go test -tags=integration ./internal/store/pg/...
// It is skipped when TEST_DATABASE_URL is unset.
func testDB(t *testing.T) (*Store, func()) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	db, err := Open(url)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s := New(db).WithNow(func() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) })
	// Apply all migration files in order.
	for _, name := range []string{"001_init.sql", "002_plan_changes.sql", "003_plan_tags.sql"} {
		schema, err := os.ReadFile("../../../migrations/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := s.Migrate(context.Background(), string(schema)); err != nil {
			t.Fatalf("migrate %s: %v", name, err)
		}
	}
	// Start each test from a clean slate so runs do not pollute each other.
	if _, err := db.ExecContext(context.Background(), `
TRUNCATE TABLE records, task_tags, plan_tags, patient_tags, tasks, plans, patients, tags RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s, func() { db.Close() }
}

func TestPGPatientCRUD(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	p := &domain.Patient{Name: "Integration", Phone: "13800138000", Gender: "male", Tags: []string{"t1"}}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatalf("create: %v", err)
	}
	if p.ID == 0 {
		t.Fatal("id not set")
	}
	if p.Status != domain.StatusActive {
		t.Fatalf("empty create status was not defaulted: %q", p.Status)
	}
	got, err := s.GetPatient(ctx, p.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Name != "Integration" || len(got.Tags) != 1 || got.Tags[0] != "t1" {
		t.Fatalf("unexpected patient: %+v", got)
	}
	p.Name = "Integration Updated"
	p.Tags = []string{"t2"}
	if err := s.UpdatePatient(ctx, p); err != nil {
		t.Fatalf("update: %v", err)
	}
	if p.Status != domain.StatusActive {
		t.Fatalf("empty update status was not preserved: %q", p.Status)
	}
	// Stale version conflict.
	if err := s.UpdatePatient(ctx, &domain.Patient{ID: p.ID, Name: "Stale", Phone: "13800138000", Version: 0}); err == nil {
		t.Fatal("expected conflict on stale version")
	}
	if err := s.ArchivePatient(ctx, p.ID, p.Version, "admin"); err != nil {
		t.Fatalf("archive: %v", err)
	}
}

func TestPGPlanWithTasks(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Plan Patient", Phone: "13800138000"}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{
		PatientID: p.ID, Name: "Weekly", IntervalDays: 7,
		StartDate: start, EndDate: start.AddDate(0, 0, 21),
		OwnerID: "dr1", Tags: []string{"cardio"},
	}
	tasks := []domain.Task{}
	for d := start; !d.After(plan.EndDate); d = d.AddDate(0, 0, 7) {
		tasks = append(tasks, domain.Task{PatientID: p.ID, OwnerID: "dr1", PlannedDate: d, Status: domain.TaskPending})
	}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	items, total, err := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", Tags: []string{"cardio"}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("expected 4 tasks, got %d", total)
	}
	// Complete the first task.
	rec := &domain.Record{Result: "ok", ContactMethod: "phone"}
	if err := s.CompleteTask(ctx, items[0].ID, items[0].Version, rec); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if err := s.CompleteTask(ctx, items[0].ID, items[0].Version, rec); err == nil {
		t.Fatal("expected conflict on duplicate completion")
	}
}

func TestPGBatchOverdueAndStats(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Overdue Patient", Phone: "13800138000"}
	s.CreatePatient(ctx, p)
	// Insert tasks with past planned dates.
	tasks := []domain.Task{}
	for i := 1; i <= 3; i++ {
		tasks = append(tasks, domain.Task{PatientID: p.ID, OwnerID: "dr1", PlannedDate: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i), Status: domain.TaskPending})
	}
	plan := &domain.Plan{
		PatientID: p.ID, Name: "past", IntervalDays: 1, OwnerID: "dr1",
		StartDate: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC), Status: domain.StatusActive,
	}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatalf("create: %v", err)
	}
	n, err := s.BatchMarkOverdue(ctx, time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("expected 3 overdue, got %d", n)
	}
	st, err := s.Stats(ctx, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("stats: %+v\n", st)
	if st.Overdue != 3 || st.Total != 3 {
		t.Fatalf("stats wrong: %+v", st)
	}
}

// TestPGPatientPartialUpdate verifies that UpdatePatient does not clear
// unsubmitted fields when the service layer merges with current values.
func TestPGPatientPartialUpdate(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Partial", Phone: "13800138000", Gender: "male", Status: domain.StatusActive, Tags: []string{"t1"}}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	// Simulate a partial update: only change name, preserve other fields.
	cur, err := s.GetPatient(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	cur.Name = "Partial Updated"
	if err := s.UpdatePatient(ctx, cur); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err := s.GetPatient(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Gender != "male" || len(got.Tags) != 1 || got.Tags[0] != "t1" {
		t.Fatalf("fields cleared: gender=%q tags=%v", got.Gender, got.Tags)
	}
}

// TestPGListPatientsReturnsTags verifies that ListPatients hydrates tags.
func TestPGListPatientsReturnsTags(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Tagged", Phone: "13800138000", Status: domain.StatusActive, Tags: []string{"vip", "chronic"}}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	items, total, err := s.ListPatients(ctx, domain.PatientFilter{Page: 1, PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("total=%d", total)
	}
	if len(items[0].Tags) != 2 {
		t.Fatalf("expected 2 tags, got %v", items[0].Tags)
	}
}

// TestPGListPlansReturnsTags verifies that ListPlans hydrates plan tags.
func TestPGListPlansReturnsTags(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "PlanTags", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	plan := &domain.Plan{
		PatientID: p.ID, Name: "tagged", IntervalDays: 7,
		StartDate: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 8, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Tags: []string{"cardio"}, Status: domain.StatusActive,
	}
	if err := s.CreatePlanWithTasks(ctx, plan, nil); err != nil {
		t.Fatal(err)
	}
	items, _, err := s.ListPlans(ctx, domain.PlanFilter{Page: 1, PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || len(items[0].Tags) != 1 || items[0].Tags[0] != "cardio" {
		t.Fatalf("plan tags not hydrated: %+v", items)
	}
}

// TestPGPlanTagsNotPollutedByCompletedTasks verifies that plan tags are stored
// directly and not derived from all historical task tags.
func TestPGPlanTagsNotPollutedByCompletedTasks(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "NoPollute", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{
		PatientID: p.ID, Name: "p", IntervalDays: 7,
		StartDate: start, EndDate: start.AddDate(0, 0, 7),
		OwnerID: "dr1", Tags: []string{"a"}, Status: domain.StatusActive,
	}
	tasks := []domain.Task{
		{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending},
		{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start.AddDate(0, 0, 7), Status: domain.TaskPending},
	}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatal(err)
	}
	// Complete the first task (it has tag "a").
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{PlanID: plan.ID, PerPage: 10})
	s.CompleteTask(ctx, items[0].ID, items[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"})
	// Change plan tags to "b" only.
	updated := &domain.Plan{ID: plan.ID, Version: plan.Version, Name: plan.Name, IntervalDays: 7,
		StartDate: start, EndDate: start.AddDate(0, 0, 7), OwnerID: plan.OwnerID, Tags: []string{"b"}}
	res, err := s.ApplyPlanChange(ctx, plan.ID, updated, "op", "change tags")
	if err != nil {
		t.Fatalf("apply change: %v", err)
	}
	_ = res
	// Plan tags should be "b" only, not "a,b" (which would happen if derived from all tasks).
	got, err := s.GetPlan(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tags) != 1 || got.Tags[0] != "b" {
		t.Fatalf("plan tags polluted by completed task: %v", got.Tags)
	}
}

// TestPGMultiTagFilterAND verifies that multi-tag filtering uses AND semantics.
func TestPGMultiTagFilterAND(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "MultiTag", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	// Plan with tag "a" only.
	plan1 := &domain.Plan{PatientID: p.ID, Name: "p1", IntervalDays: 7, StartDate: start, EndDate: start,
		OwnerID: "dr1", Tags: []string{"a"}, Status: domain.StatusActive}
	s.CreatePlanWithTasks(ctx, plan1, []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}})
	// Plan with tags "a" and "b".
	plan2 := &domain.Plan{PatientID: p.ID, Name: "p2", IntervalDays: 7, StartDate: start, EndDate: start,
		OwnerID: "dr1", Tags: []string{"a", "b"}, Status: domain.StatusActive}
	s.CreatePlanWithTasks(ctx, plan2, []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}})
	// Filter by tags "a,b" — should match only plan2's task.
	_, total, err := s.ListTasks(ctx, domain.TaskFilter{Tags: []string{"a", "b"}, Page: 1, PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 task with both tags, got %d", total)
	}
}

// TestPGArchivePatientCancelsTasks verifies that archiving a patient cancels
// their pending/overdue tasks.
func TestPGArchivePatientCancelsTasks(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "ArchivePt", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive}
	s.CreatePlanWithTasks(ctx, plan, []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: plan.StartDate, Status: domain.TaskPending}})
	if err := s.ArchivePatient(ctx, p.ID, 0, "op"); err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := s.ListTasks(ctx, domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	for _, tk := range tasks {
		if tk.Status == domain.TaskPending || tk.Status == domain.TaskOverdue {
			t.Errorf("task %d still open after patient archive: %s", tk.ID, tk.Status)
		}
	}
}

// TestPGArchivePlanCancelsTasks verifies that archiving a plan cancels its
// pending/overdue tasks.
func TestPGArchivePlanCancelsTasks(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "ArchivePl", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive}
	s.CreatePlanWithTasks(ctx, plan, []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: plan.StartDate, Status: domain.TaskPending}})
	if err := s.ArchivePlan(ctx, plan.ID, plan.Version, "op"); err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := s.ListTasks(ctx, domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	for _, tk := range tasks {
		if tk.Status == domain.TaskPending || tk.Status == domain.TaskOverdue {
			t.Errorf("task %d still open after plan archive: %s", tk.ID, tk.Status)
		}
	}
}

// TestPGArchiveNonExistentReturns404 verifies that archiving a non-existent
// patient/plan returns NotFound, not Conflict.
func TestPGArchiveNonExistentReturns404(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := s.ArchivePatient(ctx, 99999, 0, "op"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found for patient, got %v", err)
	}
	if err := s.ArchivePlan(ctx, 99999, 0, "op"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found for plan, got %v", err)
	}
}

// TestPGListRecordsNotFound verifies that listing records for a non-existent
// task returns NotFound.
func TestPGListRecordsNotFound(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	_, err := s.ListRecords(ctx, 99999)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found, got %v", err)
	}
}

// TestPGCompleteTaskRejectsCancelled verifies that a cancelled task cannot be
// completed.
func TestPGCompleteTaskRejectsCancelled(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Cancel", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive}
	taskDate := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	s.CreatePlanWithTasks(ctx, plan, []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: taskDate, Status: domain.TaskPending}})
	tasks, _, _ := s.ListTasks(ctx, domain.TaskFilter{PlanID: plan.ID, PerPage: 10})
	// Archive the plan to cancel the task.
	s.ArchivePlan(ctx, plan.ID, plan.Version, "op")
	// Try to complete the cancelled task.
	err := s.CompleteTask(ctx, tasks[0].ID, tasks[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"})
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("expected cancelled error, got %v", err)
	}
}

// TestPGPlanChangeRejectsExcessiveTasks verifies the task count limit on plan
// changes.
func TestPGPlanChangeRejectsExcessiveTasks(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Excess", Phone: "13800138000", Status: domain.StatusActive}
	s.CreatePatient(ctx, p)
	plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 1,
		StartDate: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive}
	s.CreatePlanWithTasks(ctx, plan, nil)
	huge := &domain.Plan{ID: plan.ID, Version: plan.Version, Name: plan.Name, IntervalDays: 1,
		StartDate: plan.StartDate, EndDate: plan.StartDate.AddDate(4, 0, 0), OwnerID: plan.OwnerID}
	_, err := s.ApplyPlanChange(ctx, plan.ID, huge, "op", "expand")
	if err == nil {
		t.Fatal("expected error for excessive task count")
	}
}
