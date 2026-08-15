//go:build integration

package pg

import (
	"context"
	"fmt"
	"os"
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
	schema, err := os.ReadFile("../../../migrations/001_init.sql")
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	if err := s.Migrate(context.Background(), string(schema)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Start each test from a clean slate so runs do not pollute each other.
	if _, err := db.ExecContext(context.Background(), `
TRUNCATE TABLE records, task_tags, patient_tags, tasks, plans, patients, tags RESTART IDENTITY CASCADE`); err != nil {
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

func TestPGPlanUpdateAndRetryRegression(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	patient := &domain.Patient{Name: "Regression", Phone: "13800138000", Status: domain.StatusActive, Tags: []string{"patient-tag"}}
	if err := s.CreatePatient(ctx, patient); err != nil {
		t.Fatal(err)
	}
	patients, _, err := s.ListPatients(ctx, domain.PatientFilter{Page: 1, PerPage: 20})
	if err != nil || len(patients) != 1 || len(patients[0].Tags) != 1 || patients[0].Tags[0] != "patient-tag" {
		t.Fatalf("patient list tags: err=%v patients=%+v", err, patients)
	}

	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{
		PatientID: patient.ID, Name: "Before", IntervalDays: 2,
		StartDate: start, EndDate: start.AddDate(0, 0, 4), OwnerID: "dr1",
		Status: domain.StatusActive, Tags: []string{"old-a", "old-b"},
	}
	generated := []domain.Task{
		{PlannedDate: start, Status: domain.TaskPending},
		{PlannedDate: start.AddDate(0, 0, 2), Status: domain.TaskPending},
		{PlannedDate: start.AddDate(0, 0, 4), Status: domain.TaskPending},
	}
	if err := s.CreatePlanWithTasks(ctx, plan, generated); err != nil {
		t.Fatal(err)
	}
	plans, _, err := s.ListPlans(ctx, domain.PlanFilter{Page: 1, PerPage: 20})
	if err != nil || len(plans) != 1 || len(plans[0].Tags) != 2 {
		t.Fatalf("plan list tags: err=%v plans=%+v", err, plans)
	}
	if _, total, err := s.ListTasks(ctx, domain.TaskFilter{Tags: []string{"old-a", "missing"}}); err != nil || total != 0 {
		t.Fatalf("multi-tag filter must match all tags: total=%d err=%v", total, err)
	}

	plan.Name = "After"
	plan.OwnerID = "dr2"
	plan.StartDate = start.AddDate(0, 0, 1)
	plan.EndDate = start.AddDate(0, 0, 5)
	plan.Tags = []string{"new-a", "new-b"}
	rescheduled := []domain.Task{
		{PlannedDate: plan.StartDate, Status: domain.TaskPending},
		{PlannedDate: plan.StartDate.AddDate(0, 0, 2), Status: domain.TaskPending},
		{PlannedDate: plan.StartDate.AddDate(0, 0, 4), Status: domain.TaskPending},
	}
	if err := s.UpdatePlan(ctx, plan, rescheduled); err != nil {
		t.Fatalf("update plan: %v", err)
	}
	tasks, total, err := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr2", Tags: []string{"new-a", "new-b"}, Page: 1, PerPage: 20})
	if err != nil || total != 3 || len(tasks) != 3 {
		t.Fatalf("rescheduled tasks: total=%d err=%v tasks=%+v", total, err, tasks)
	}
	for i, task := range tasks {
		if !task.PlannedDate.Equal(rescheduled[i].PlannedDate) {
			t.Fatalf("task %d date=%s want=%s", i, task.PlannedDate, rescheduled[i].PlannedDate)
		}
	}

	retryDate := start.AddDate(0, 0, 10)
	record := &domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone"}
	if err := s.CompleteTaskWithOutcome(ctx, tasks[0].ID, tasks[0].Version, record, &retryDate); err != nil {
		t.Fatalf("create first retry: %v", err)
	}
	retries, total, err := s.ListTasks(ctx, domain.TaskFilter{RetryOnly: true, PlannedTo: retryDate, Tags: []string{"new-a", "new-b"}, Page: 1, PerPage: 20})
	if err != nil || total != 1 || len(retries) != 1 {
		t.Fatalf("retry end date and inherited tags: total=%d err=%v retries=%+v", total, err, retries)
	}
	records, err := s.ListRecords(ctx, tasks[0].ID)
	if err != nil || len(records) != 1 || records[0].RetryDate == nil || !records[0].RetryDate.Equal(retryDate) {
		t.Fatalf("persist retry_date: err=%v records=%+v", err, records)
	}

	secondRetryDate := retryDate.AddDate(0, 0, 1)
	if err := s.CompleteTaskWithOutcome(ctx, retries[0].ID, retries[0].Version, &domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone"}, &secondRetryDate); err != nil {
		t.Fatalf("create second retry: %v", err)
	}
	retries, total, err = s.ListTasks(ctx, domain.TaskFilter{RetryOnly: true, PlannedTo: secondRetryDate, Tags: []string{"new-a", "new-b"}, Page: 1, PerPage: 20})
	if err != nil || total != 2 || len(retries) != 2 {
		t.Fatalf("load retry chain tasks: total=%d err=%v retries=%+v", total, err, retries)
	}
	chain, err := s.ListRetryChain(ctx, retries[1].ID)
	if err != nil || len(chain) != 3 || chain[0].ID != tasks[0].ID {
		t.Fatalf("full retry chain: err=%v chain=%+v", err, chain)
	}
	transfer, err := s.ReassignTask(ctx, retries[1].ID, retries[1].Version, "dr3", "coverage", "tester")
	if err != nil || transfer.FromOwnerID != "dr2" || transfer.ToOwnerID != "dr3" {
		t.Fatalf("transfer audit: err=%v transfer=%+v", err, transfer)
	}
}
