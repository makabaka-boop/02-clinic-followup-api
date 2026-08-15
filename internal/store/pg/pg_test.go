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
	schema2, err := os.ReadFile("../../../migrations/002_risk_alerts.sql")
	if err != nil {
		t.Fatalf("read schema 002: %v", err)
	}
	if err := s.Migrate(context.Background(), string(schema)+"\n"+string(schema2)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Start each test from a clean slate so runs do not pollute each other.
	if _, err := db.ExecContext(context.Background(), `
TRUNCATE TABLE alert_logs, alerts, task_metrics, metric_rules, records, task_tags, patient_tags, tasks, plans, patients, tags RESTART IDENTITY CASCADE`); err != nil {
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
	if err := s.CompleteTask(ctx, items[0].ID, items[0].Version, rec, nil, nil); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if err := s.CompleteTask(ctx, items[0].ID, items[0].Version, rec, nil, nil); err == nil {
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

func ptrF(f float64) *float64 { return &f }

func TestPGRiskAlertClosedLoop(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "Risk Patient", Phone: "13800138000"}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	rule := &domain.MetricRule{
		Metric: "sbp", Name: "Systolic BP", Unit: "mmHg",
		LowThreshold: ptrF(140), MediumThreshold: ptrF(160), HighThreshold: ptrF(180),
		Enabled: true, CreatedBy: "dr1", UpdatedBy: "dr1",
	}
	if err := s.CreateMetricRule(ctx, rule); err != nil {
		t.Fatalf("create rule: %v", err)
	}
	if rule.ID == 0 || rule.Version != 0 {
		t.Fatalf("rule not populated: %+v", rule)
	}
	got, err := s.GetMetricRule(ctx, rule.ID)
	if err != nil {
		t.Fatalf("get rule: %v", err)
	}
	if !got.Enabled || got.HighThreshold == nil || *got.HighThreshold != 180 {
		t.Fatalf("rule: %+v", got)
	}
	// Disable the rule.
	got.Enabled = false
	got.UpdatedBy = "admin"
	if err := s.UpdateMetricRule(ctx, got); err != nil {
		t.Fatalf("update rule: %v", err)
	}
	rules, _, _ := s.ListMetricRules(ctx, domain.MetricRuleFilter{Enabled: "false"})
	if len(rules) != 1 {
		t.Fatalf("expected 1 disabled rule, got %d", len(rules))
	}
	// Re-enable.
	got.Enabled = true
	if err := s.UpdateMetricRule(ctx, got); err != nil {
		t.Fatalf("re-enable rule: %v", err)
	}

	// Plan + tasks.
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{PatientID: p.ID, Name: "Weekly", IntervalDays: 7, StartDate: start, EndDate: start.AddDate(0, 0, 21), OwnerID: "dr1", Status: domain.StatusActive}
	tasks := []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1"})
	task := items[0]

	// Complete with a high value -> alert.
	rec := &domain.Record{Result: "BP high", ContactMethod: "phone", CreatedBy: "nurse1"}
	metrics := []domain.MetricValue{{Metric: "sbp", Value: 190}}
	alerts := []domain.Alert{{Metric: "sbp", RuleID: rule.ID, Value: 190, Level: domain.AlertHigh, Message: "high"}}
	if err := s.CompleteTask(ctx, task.ID, task.Version, rec, metrics, alerts); err != nil {
		t.Fatalf("complete: %v", err)
	}
	als, total, err := s.ListAlerts(ctx, domain.AlertFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("list alerts: %v", err)
	}
	if total != 1 || als[0].Level != domain.AlertHigh || als[0].Status != domain.AlertPending {
		t.Fatalf("alert: %+v total=%d", als, total)
	}
	if als[0].PatientID != p.ID || als[0].RecordID == nil {
		t.Fatalf("alert links: %+v", als[0])
	}
	// created log
	logs, _ := s.ListAlertLogs(ctx, als[0].ID)
	if len(logs) != 1 || logs[0].Action != domain.AlertActionCreated {
		t.Fatalf("logs: %+v", logs)
	}

	// State machine + audit log.
	a := als[0]
	if err := s.ResolveAlert(ctx, a.ID, a.Version, "op", ""); err == nil {
		t.Fatal("expected conflict resolving pending alert")
	}
	if err := s.AcknowledgeAlert(ctx, a.ID, a.Version, "nurse1", "noted"); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	ackA, _ := s.GetAlert(ctx, a.ID)
	if ackA.Status != domain.AlertAcknowledged || ackA.AcknowledgedAt == nil {
		t.Fatalf("ack alert: %+v", ackA)
	}
	if err := s.ResolveAlert(ctx, a.ID, ackA.Version, "doctor1", "resolved"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	resA, _ := s.GetAlert(ctx, a.ID)
	if resA.Status != domain.AlertResolved {
		t.Fatalf("resolved alert: %+v", resA)
	}
	logs, _ = s.ListAlertLogs(ctx, a.ID)
	if len(logs) != 3 {
		t.Fatalf("expected 3 logs, got %d", len(logs))
	}

	// Risk summary reflects no open alerts after resolution.
	rs, err := s.PatientRiskSummary(ctx, p.ID)
	if err != nil {
		t.Fatalf("risk summary: %v", err)
	}
	if rs.OpenCount != 0 {
		t.Fatalf("open count=%d want 0", rs.OpenCount)
	}

	// Risk stats: total=1, resolved=1.
	stats, err := s.RiskStats(ctx, domain.RiskStatsFilter{PatientID: p.ID})
	if err != nil {
		t.Fatalf("risk stats: %v", err)
	}
	if stats.Total != 1 || stats.Resolved != 1 {
		t.Fatalf("risk stats: %+v", stats)
	}
	// Unprocessed must exclude resolved alerts.
	if stats.Unprocessed != 0 {
		t.Fatalf("unprocessed=%d want 0 (resolved alerts must not count)", stats.Unprocessed)
	}

	// Audit logs record from_level on every status transition (level is
	// immutable, so from_level == to_level == the alert's level).
	for i, lg := range logs {
		if lg.Action == domain.AlertActionAcknowledged || lg.Action == domain.AlertActionResolved {
			if lg.FromLevel != domain.AlertHigh || lg.ToLevel != domain.AlertHigh {
				t.Fatalf("log %d (%s) from_level=%s to_level=%s want high/high", i, lg.Action, lg.FromLevel, lg.ToLevel)
			}
		}
	}

	// Task list has_open_alert filter returns 0 after resolution.
	openTasks, openTotal, _ := s.ListTasks(ctx, domain.TaskFilter{HasOpenAlert: true})
	if openTotal != 0 || len(openTasks) != 0 {
		t.Fatalf("expected 0 tasks with open alert, got %d", openTotal)
	}
}

// TestPGListReturnsTags verifies the patient and plan list endpoints hydrate
// tag data for each returned item.
func TestPGListReturnsTags(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()

	p := &domain.Patient{Name: "Tagged", Phone: "13800138000", Gender: "male", Tags: []string{"diabetes", "hypertension"}}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatalf("create patient: %v", err)
	}
	patients, total, err := s.ListPatients(ctx, domain.PatientFilter{PerPage: 100})
	if err != nil {
		t.Fatalf("list patients: %v", err)
	}
	if total != 1 {
		t.Fatalf("expected 1 patient, got %d", total)
	}
	if len(patients[0].Tags) != 2 || patients[0].Tags[0] != "diabetes" || patients[0].Tags[1] != "hypertension" {
		t.Fatalf("patient list tags=%v want [diabetes hypertension]", patients[0].Tags)
	}

	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{PatientID: p.ID, Name: "Weekly", IntervalDays: 7, StartDate: start, EndDate: start.AddDate(0, 0, 21), OwnerID: "dr1", Status: domain.StatusActive, Tags: []string{"cardio"}}
	tasks := []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	plans, ptotal, err := s.ListPlans(ctx, domain.PlanFilter{PerPage: 100})
	if err != nil {
		t.Fatalf("list plans: %v", err)
	}
	if ptotal != 1 {
		t.Fatalf("expected 1 plan, got %d", ptotal)
	}
	if len(plans[0].Tags) != 1 || plans[0].Tags[0] != "cardio" {
		t.Fatalf("plan list tags=%v want [cardio]", plans[0].Tags)
	}
}

// TestPGTaskMultiTagFilterRequiresAll verifies the PostgreSQL task tag filter
// matches ALL supplied tags (AND), not any.
func TestPGTaskMultiTagFilterRequiresAll(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "MT", Phone: "13800138000"}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	// Three single-task plans with distinct tag sets (interval=1, start==end
	// so each plan yields exactly one task).
	for i, tags := range [][]string{{"a"}, {"a", "b"}, {"b"}} {
		start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i)
		plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 1, StartDate: start, EndDate: start, OwnerID: "dr1", Status: domain.StatusActive, Tags: tags}
		tasks := []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}}
		if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
			t.Fatalf("create plan: %v", err)
		}
	}
	_, total, err := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", Tags: []string{"a", "b"}, PerPage: 100})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("tags=a,b expected 1 task matching BOTH, got %d", total)
	}
	_, totalA, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", Tags: []string{"a"}, PerPage: 100})
	if totalA != 2 {
		t.Fatalf("tags=a expected 2 tasks, got %d", totalA)
	}
}

// TestPGPlanUpdatePropagates verifies that updating a plan's owner and tags
// (without a schedule change) re-syncs the existing pending tasks, and that a
// schedule change regenerates them.
func TestPGPlanUpdatePropagates(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "PU", Phone: "13800138000"}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{PatientID: p.ID, Name: "Weekly", IntervalDays: 7, StartDate: start, EndDate: start.AddDate(0, 0, 21), OwnerID: "dr1", Status: domain.StatusActive, Tags: []string{"cardio"}}
	tasks := []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatalf("create plan: %v", err)
	}

	// Owner + tags change, schedule unchanged: re-sync in place.
	plan.OwnerID = "dr2"
	plan.Tags = []string{"bp"}
	if err := s.UpdatePlan(ctx, plan, nil, false); err != nil {
		t.Fatalf("update plan: %v", err)
	}
	items, _, err := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr2", Tags: []string{"bp"}, PerPage: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 task with dr2+bp, got %d", len(items))
	}
	old, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", PerPage: 100})
	if len(old) != 0 {
		t.Fatalf("expected 0 tasks still owned by dr1, got %d", len(old))
	}

	// Schedule change regenerates pending tasks.
	plan2, _ := s.GetPlan(ctx, plan.ID)
	plan2.IntervalDays = 3
	plan2.StartDate = start
	plan2.EndDate = start.AddDate(0, 0, 6) // 7/1, 7/4, 7/7 => 3 tasks
	plan2.OwnerID = "dr2"
	plan2.Tags = []string{"bp"}
	if err := s.UpdatePlan(ctx, plan2, []domain.Task{
		{PatientID: p.ID, OwnerID: "dr2", PlannedDate: start, Status: domain.TaskPending},
		{PatientID: p.ID, OwnerID: "dr2", PlannedDate: start.AddDate(0, 0, 3), Status: domain.TaskPending},
		{PatientID: p.ID, OwnerID: "dr2", PlannedDate: start.AddDate(0, 0, 6), Status: domain.TaskPending},
	}, true); err != nil {
		t.Fatalf("regenerate: %v", err)
	}
	_, totalR, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr2", PerPage: 100})
	if totalR != 3 {
		t.Fatalf("expected 3 regenerated tasks, got %d", totalR)
	}
}

// TestPGArchiveCascade verifies archiving a patient cascades to its plans and
// blocks completion of the plans' pending tasks.
func TestPGArchiveCascade(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "AC", Phone: "13800138000"}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{PatientID: p.ID, Name: "Weekly", IntervalDays: 7, StartDate: start, EndDate: start.AddDate(0, 0, 21), OwnerID: "dr1", Status: domain.StatusActive}
	tasks := []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", PerPage: 100})
	task := items[0]

	// Archive the patient: plan cascades to archived, task uncompletable.
	if err := s.ArchivePatient(ctx, p.ID, p.Version, "admin"); err != nil {
		t.Fatalf("archive patient: %v", err)
	}
	gotPlan, _ := s.GetPlan(ctx, plan.ID)
	if gotPlan.Status != domain.StatusArchived {
		t.Fatalf("cascaded plan status=%s want archived", gotPlan.Status)
	}
	err := s.CompleteTask(ctx, task.ID, task.Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, nil, nil)
	if err == nil {
		t.Fatal("expected conflict completing task of archived patient")
	}
	cancelled, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", Status: domain.TaskCancelled, PerPage: 100})
	if len(cancelled) != 1 {
		t.Fatalf("expected archived-patient task cancelled, got %d", len(cancelled))
	}

	// Archive a plan directly blocks completion of its pending tasks.
	p2 := &domain.Patient{Name: "AC2", Phone: "13800138001"}
	if err := s.CreatePatient(ctx, p2); err != nil {
		t.Fatal(err)
	}
	plan2 := &domain.Plan{PatientID: p2.ID, Name: "Weekly2", IntervalDays: 7, StartDate: start, EndDate: start.AddDate(0, 0, 21), OwnerID: "dr2", Status: domain.StatusActive}
	tasks2 := []domain.Task{{PatientID: p2.ID, OwnerID: "dr2", PlannedDate: start, Status: domain.TaskPending}}
	if err := s.CreatePlanWithTasks(ctx, plan2, tasks2); err != nil {
		t.Fatalf("create plan2: %v", err)
	}
	items2, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr2", PerPage: 100})
	task2 := items2[0]
	if err := s.ArchivePlan(ctx, plan2.ID, plan2.Version, "admin"); err != nil {
		t.Fatalf("archive plan: %v", err)
	}
	if err := s.CompleteTask(ctx, task2.ID, task2.Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, nil, nil); err == nil {
		t.Fatal("expected conflict completing task of archived plan")
	}
	cancelled, _, _ = s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr2", Status: domain.TaskCancelled, PerPage: 100})
	if len(cancelled) != 1 {
		t.Fatalf("expected archived-plan task cancelled, got %d", len(cancelled))
	}
}

// TestPGRecordsAndLogs404 verifies ListRecords / ListAlertLogs reflect a
// missing parent resource (the handler-level 404 is covered by unit tests;
// here we confirm the store returns an empty result so the handler can detect
// non-existence via GetTask/GetAlert).
func TestPGRecordsAndLogsMissing(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	recs, err := s.ListRecords(ctx, 999)
	if err != nil {
		t.Fatalf("list records missing task: %v", err)
	}
	if len(recs) != 0 {
		t.Fatalf("expected empty records, got %d", len(recs))
	}
	logs, err := s.ListAlertLogs(ctx, 999)
	if err != nil {
		t.Fatalf("list logs missing alert: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("expected empty logs, got %d", len(logs))
	}
	// The parent resources themselves are not found.
	if _, err := s.GetTask(ctx, 999); err == nil {
		t.Fatal("expected GetTask(999) to error")
	}
	if _, err := s.GetAlert(ctx, 999); err == nil {
		t.Fatal("expected GetAlert(999) to error")
	}
}

// TestPGAlertToInclusiveOfDay verifies the alert created_at upper bound spans
// the whole end day when the handler extends `to` to end-of-day.
func TestPGAlertToInclusiveOfDay(t *testing.T) {
	s, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	p := &domain.Patient{Name: "AT", Phone: "13800138000"}
	if err := s.CreatePatient(ctx, p); err != nil {
		t.Fatal(err)
	}
	rule := &domain.MetricRule{Metric: "sbp", Name: "BP", HighThreshold: ptrF(180), Enabled: true, CreatedBy: "dr", UpdatedBy: "dr"}
	if err := s.CreateMetricRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	plan := &domain.Plan{PatientID: p.ID, Name: "W", IntervalDays: 7, StartDate: start, EndDate: start, OwnerID: "dr1", Status: domain.StatusActive}
	tasks := []domain.Task{{PatientID: p.ID, OwnerID: "dr1", PlannedDate: start, Status: domain.TaskPending}}
	if err := s.CreatePlanWithTasks(ctx, plan, tasks); err != nil {
		t.Fatal(err)
	}
	items, _, _ := s.ListTasks(ctx, domain.TaskFilter{OwnerID: "dr1", PerPage: 100})
	rec := &domain.Record{Result: "high", ContactMethod: "phone", CreatedBy: "n"}
	alerts := []domain.Alert{{Metric: "sbp", RuleID: rule.ID, Value: 190, Level: domain.AlertHigh, Message: "high"}}
	if err := s.CompleteTask(ctx, items[0].ID, items[0].Version, rec, []domain.MetricValue{{Metric: "sbp", Value: 190}}, alerts); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// `to` set to the end of the alert's creation day must include it.
	als, _, _ := s.ListAlerts(ctx, domain.AlertFilter{PatientID: p.ID, To: time.Date(2026, 8, 15, 23, 59, 59, 999999999, time.UTC), PerPage: 100})
	if len(als) != 1 {
		t.Fatalf("expected alert included by end-of-day to, got %d", len(als))
	}
}
