package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/errs"
	"clinic-followup-api/internal/store/mock"
)

func fixedNow() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) }

func newSvc(t *testing.T) (*Service, *mock.Store) {
	t.Helper()
	st := mock.New()
	return New(st, fixedNow), st
}

func TestValidatePatientPhone(t *testing.T) {
	svc, _ := newSvc(t)
	cases := []struct {
		phone string
		ok    bool
	}{
		{"13800138000", true},
		{"+8613800138000", true},
		{"123", false},
		{"abc12345", false},
		{"", false},
	}
	for _, c := range cases {
		err := svc.CreatePatient(context.Background(), &domain.Patient{Name: "x", Phone: c.phone})
		got := err == nil
		if got != c.ok {
			t.Errorf("phone=%q ok=%v want=%v err=%v", c.phone, got, c.ok, err)
		}
	}
}

func TestCreatePlanValidations(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Zhang San", Phone: "13800138000"}
	if err := st.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		plan domain.Plan
		want string
	}{
		{"missing name", domain.Plan{PatientID: p.ID, IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 30), OwnerID: "dr1"}, "name is required"},
		{"missing owner", domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 30)}, "owner_id is required"},
		{"interval too small", domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 0, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 30), OwnerID: "dr1"}, "interval_days"},
		{"interval too large", domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 400, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 30), OwnerID: "dr1"}, "interval_days"},
		{"start in past", domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: fixedNow().AddDate(0, 0, -10), EndDate: fixedNow().AddDate(0, 0, 30), OwnerID: "dr1"}, "start_date"},
		{"end before start", domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, -1), OwnerID: "dr1"}, "end_date"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := svc.CreatePlan(context.Background(), &c.plan)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", c.want)
			}
			ae, ok := errs.As(err)
			if !ok || !strings.Contains(ae.Message, c.want) {
				t.Fatalf("expected error containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestCreatePlanUnknownPatient(t *testing.T) {
	svc, _ := newSvc(t)
	plan := domain.Plan{PatientID: 9999, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 30), OwnerID: "dr1"}
	err := svc.CreatePlan(context.Background(), &plan)
	if err == nil {
		t.Fatal("expected not-found error")
	}
	if _, ok := errs.As(err); !ok {
		t.Fatalf("expected app error, got %v", err)
	}
}

func TestGenerateTasks(t *testing.T) {
	plan := &domain.Plan{IntervalDays: 7, StartDate: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 6, 22, 0, 0, 0, 0, time.UTC)}
	tasks := GenerateTasks(plan)
	// 1, 8, 15, 22 => 4 tasks
	if len(tasks) != 4 {
		t.Fatalf("expected 4 tasks, got %d", len(tasks))
	}
	want := []string{"2026-06-01", "2026-06-08", "2026-06-15", "2026-06-22"}
	for i, w := range want {
		if got := tasks[i].PlannedDate.Format("2006-01-02"); got != w {
			t.Errorf("task %d date=%s want=%s", i, got, w)
		}
		if tasks[i].Status != domain.TaskPending {
			t.Errorf("task %d status=%s want=pending", i, tasks[i].Status)
		}
	}
}

func TestCreatePlanGeneratesTasks(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Li Si", Phone: "13800138000"}
	if err := st.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	plan := &domain.Plan{
		PatientID: p.ID, Name: "Weekly BP", IntervalDays: 7,
		StartDate: future(t), EndDate: future(t).AddDate(0, 0, 21),
		OwnerID: "dr1", Tags: []string{"hypertension"},
	}
	if err := svc.CreatePlan(context.Background(), plan); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	tasks, total, err := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "dr1"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("expected 4 tasks generated, got %d", total)
	}
	// Tags should propagate to every task.
	for _, tk := range tasks {
		if !containsStr(tk.Tags, "hypertension") {
			t.Errorf("task %d missing propagated tag", tk.ID)
		}
	}
}

func TestCompleteTaskRejectsDuplicate(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Wang Wu", Phone: "13800138000"}
	if err := st.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 14), OwnerID: "nurse1"}
	if err := svc.CreatePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	tasks, _, err := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "nurse1"})
	if err != nil || len(tasks) == 0 {
		t.Fatalf("no tasks: %v", err)
	}
	task := tasks[0]
	rec := &domain.Record{Result: "BP normal", ContactMethod: "phone"}
	if err := svc.CompleteTask(context.Background(), task.ID, task.Version, rec, nil); err != nil {
		t.Fatalf("first complete: %v", err)
	}
	// Resubmit with the stale version -> conflict.
	err = svc.CompleteTask(context.Background(), task.ID, task.Version, &domain.Record{Result: "again", ContactMethod: "phone"}, nil)
	if err == nil {
		t.Fatal("expected conflict on duplicate completion")
	}
}

func TestBatchMarkOverdue(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Old", Phone: "13800138000"}
	if err := st.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	// Plan starting in the past is blocked by validation, so insert tasks
	// directly via the store with past planned dates.
	tasks := GenerateTasks(&domain.Plan{
		PatientID: p.ID, OwnerID: "dr1", IntervalDays: 1,
		StartDate: fixedNow().AddDate(0, 0, -5), EndDate: fixedNow().AddDate(0, 0, -1),
	})
	if err := st.CreatePlanWithTasks(context.Background(), &domain.Plan{
		PatientID: p.ID, Name: "old", IntervalDays: 1, OwnerID: "dr1",
		StartDate: fixedNow().AddDate(0, 0, -5), EndDate: fixedNow().AddDate(0, 0, -1),
		Status: domain.StatusActive,
	}, tasks); err != nil {
		t.Fatal(err)
	}
	n, err := svc.BatchMarkOverdue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("expected 5 overdue, got %d", n)
	}
	// Second run marks nothing new.
	n2, _ := svc.BatchMarkOverdue(context.Background())
	if n2 != 0 {
		t.Fatalf("expected 0 on second run, got %d", n2)
	}
}

func TestStats(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Stat", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	tasks := GenerateTasks(&domain.Plan{
		PatientID: p.ID, OwnerID: "dr1", IntervalDays: 1,
		StartDate: fixedNow(), EndDate: fixedNow().AddDate(0, 0, 4),
	})
	st.CreatePlanWithTasks(context.Background(), &domain.Plan{
		PatientID: p.ID, Name: "s", IntervalDays: 1, OwnerID: "dr1",
		StartDate: fixedNow(), EndDate: fixedNow().AddDate(0, 0, 4), Status: domain.StatusActive,
	}, tasks)
	// Complete the first task.
	ts, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "dr1"})
	svc.CompleteTask(context.Background(), ts[0].ID, ts[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, nil)

	from := truncateDate(fixedNow())
	to := from.AddDate(0, 0, 4)
	st2, err := svc.Store().Stats(context.Background(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Total != 5 || st2.Completed != 1 {
		t.Fatalf("stats: total=%d completed=%d", st2.Total, st2.Completed)
	}
	if st2.CompletionRate != 0.2 {
		t.Fatalf("completion rate=%v want 0.2", st2.CompletionRate)
	}
	if len(st2.OwnerWorkload) != 1 || st2.OwnerWorkload[0].OwnerID != "dr1" {
		t.Fatalf("workload: %+v", st2.OwnerWorkload)
	}
}

func TestArchivePatientKeepsHistory(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Archive", Phone: "13800138000"}
	if err := svc.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchivePatient(context.Background(), p.ID, p.Version, "admin"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetPatient(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusArchived {
		t.Fatalf("status=%s want archived", got.Status)
	}
}

func future(t *testing.T) time.Time {
	t.Helper()
	return fixedNow().AddDate(0, 0, 1)
}

func containsStr(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func ptrFloat(f float64) *float64 { return &f }

// --- metric rule & alert tests -----------------------------------------

func TestCreateMetricRuleValidation(t *testing.T) {
	svc, _ := newSvc(t)
	cases := []struct {
		name string
		rule domain.MetricRule
		want string
	}{
		{"missing metric", domain.MetricRule{Name: "BP", HighThreshold: ptrFloat(180)}, "metric is required"},
		{"bad metric name", domain.MetricRule{Metric: "BP Cap", Name: "BP", HighThreshold: ptrFloat(180)}, "metric must be"},
		{"missing name", domain.MetricRule{Metric: "sbp", HighThreshold: ptrFloat(180)}, "rule name is required"},
		{"no thresholds", domain.MetricRule{Metric: "sbp", Name: "BP"}, "at least one threshold"},
		{"low>medium", domain.MetricRule{Metric: "sbp", Name: "BP", LowThreshold: ptrFloat(160), MediumThreshold: ptrFloat(140)}, "low_threshold"},
		{"medium>high", domain.MetricRule{Metric: "sbp", Name: "BP", MediumThreshold: ptrFloat(200), HighThreshold: ptrFloat(180)}, "medium_threshold"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := svc.CreateMetricRule(context.Background(), &c.rule)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", c.want)
			}
			ae, ok := errs.As(err)
			if !ok || !strings.Contains(ae.Message, c.want) {
				t.Fatalf("expected error containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestEvaluateRuleLevels(t *testing.T) {
	rule := &domain.MetricRule{
		Metric: "sbp", Name: "Systolic BP", Unit: "mmHg",
		LowThreshold: ptrFloat(140), MediumThreshold: ptrFloat(160), HighThreshold: ptrFloat(180),
	}
	cases := []struct {
		value float64
		level string
	}{
		{120, ""},
		{139, ""},
		{140, ""}, // strictly greater than threshold triggers
		{141, domain.AlertLow},
		{150, domain.AlertLow},
		{161, domain.AlertMedium},
		{179, domain.AlertMedium},
		{180, domain.AlertMedium},
		{181, domain.AlertHigh},
		{200, domain.AlertHigh},
	}
	for _, c := range cases {
		lvl, msg := evaluateRule(rule, c.value)
		if lvl != c.level {
			t.Errorf("value=%v level=%q want=%q", c.value, lvl, c.level)
		}
		if lvl != "" && !strings.Contains(msg, c.level) {
			t.Errorf("value=%v message=%q missing level", c.value, msg)
		}
	}
}

func TestCompleteTaskGeneratesAlerts(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Risk", Phone: "13800138000"}
	if err := st.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	rule := &domain.MetricRule{
		Metric: "sbp", Name: "Systolic BP", Unit: "mmHg",
		LowThreshold: ptrFloat(140), MediumThreshold: ptrFloat(160), HighThreshold: ptrFloat(180),
		Enabled: true,
	}
	if err := svc.CreateMetricRule(context.Background(), rule); err != nil {
		t.Fatal(err)
	}
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 14), OwnerID: "nurse1"}
	if err := svc.CreatePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "nurse1"})
	task := tasks[0]
	metrics := []domain.MetricValue{
		{Metric: "sbp", Value: 190},  // high alert
		{Metric: "sbp2", Value: 100}, // no rule -> no alert but value persisted
	}
	rec := &domain.Record{Result: "BP high", ContactMethod: "phone"}
	if err := svc.CompleteTask(context.Background(), task.ID, task.Version, rec, metrics); err != nil {
		t.Fatalf("complete: %v", err)
	}
	alerts, total, err := st.ListAlerts(context.Background(), domain.AlertFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 alert, got %d", total)
	}
	if alerts[0].Level != domain.AlertHigh {
		t.Fatalf("expected high alert, got %s", alerts[0].Level)
	}
	if alerts[0].Status != domain.AlertPending {
		t.Fatalf("expected pending status, got %s", alerts[0].Status)
	}
	if alerts[0].PatientID != p.ID {
		t.Fatalf("expected patient_id=%d, got %d", p.ID, alerts[0].PatientID)
	}
	// The created audit log should be present.
	logs, err := st.ListAlertLogs(context.Background(), alerts[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 || logs[0].Action != domain.AlertActionCreated {
		t.Fatalf("expected one created log, got %+v", logs)
	}
	if logs[0].ToStatus != domain.AlertPending || logs[0].ToLevel != domain.AlertHigh {
		t.Fatalf("unexpected created log: %+v", logs[0])
	}
}

func TestCompleteTaskDisabledRuleNoAlert(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Risk", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	rule := &domain.MetricRule{Metric: "sbp", Name: "BP", HighThreshold: ptrFloat(180), Enabled: false}
	svc.CreateMetricRule(context.Background(), rule)
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 7), OwnerID: "n1"}
	svc.CreatePlan(context.Background(), plan)
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "n1"})
	rec := &domain.Record{Result: "ok", ContactMethod: "phone"}
	if err := svc.CompleteTask(context.Background(), tasks[0].ID, tasks[0].Version, rec, []domain.MetricValue{{Metric: "sbp", Value: 200}}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	_, total, _ := st.ListAlerts(context.Background(), domain.AlertFilter{TaskID: tasks[0].ID})
	if total != 0 {
		t.Fatalf("expected 0 alerts for disabled rule, got %d", total)
	}
}

func TestAlertStateMachine(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "SM", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	svc.CreateMetricRule(context.Background(), &domain.MetricRule{Metric: "sbp", Name: "BP", HighThreshold: ptrFloat(180), Enabled: true})
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 7), OwnerID: "n1"}
	svc.CreatePlan(context.Background(), plan)
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "n1"})
	svc.CompleteTask(context.Background(), tasks[0].ID, tasks[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, []domain.MetricValue{{Metric: "sbp", Value: 200}})
	alerts, _, _ := st.ListAlerts(context.Background(), domain.AlertFilter{TaskID: tasks[0].ID})
	a := alerts[0]

	// Cannot resolve before acknowledging.
	err := svc.ResolveAlert(context.Background(), a.ID, a.Version, "op", "")
	if err == nil {
		t.Fatal("expected conflict resolving pending alert")
	}
	// Acknowledge.
	if err := svc.AcknowledgeAlert(context.Background(), a.ID, a.Version, "nurse1", "noted"); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	got, _ := st.GetAlert(context.Background(), a.ID)
	if got.Status != domain.AlertAcknowledged || got.AcknowledgedAt == nil {
		t.Fatalf("expected acknowledged, got %+v", got)
	}
	// Stale version -> conflict.
	if err := svc.AcknowledgeAlert(context.Background(), a.ID, a.Version, "nurse1", ""); err == nil {
		t.Fatal("expected conflict on stale acknowledge")
	}
	// Resolve.
	if err := svc.ResolveAlert(context.Background(), a.ID, got.Version, "doctor1", "resolved"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	got, _ = st.GetAlert(context.Background(), a.ID)
	if got.Status != domain.AlertResolved || got.ResolvedAt == nil {
		t.Fatalf("expected resolved, got %+v", got)
	}
	// Cannot acknowledge a resolved alert.
	if err := svc.AcknowledgeAlert(context.Background(), a.ID, got.Version, "op", ""); err == nil {
		t.Fatal("expected conflict acknowledging resolved alert")
	}

	// Audit logs: created + acknowledged + resolved.
	logs, _ := st.ListAlertLogs(context.Background(), a.ID)
	if len(logs) != 3 {
		t.Fatalf("expected 3 logs, got %d", len(logs))
	}
	wantActions := []string{domain.AlertActionCreated, domain.AlertActionAcknowledged, domain.AlertActionResolved}
	for i, wa := range wantActions {
		if logs[i].Action != wa {
			t.Errorf("log %d action=%s want=%s", i, logs[i].Action, wa)
		}
	}
	// Acknowledge log: from_status=pending, to_status=acknowledged, to_level set.
	ackLog := logs[1]
	if ackLog.FromStatus != domain.AlertPending || ackLog.ToStatus != domain.AlertAcknowledged {
		t.Errorf("ack log statuses: %+v", ackLog)
	}
	if ackLog.ToLevel != domain.AlertHigh {
		t.Errorf("ack log to_level=%s want high", ackLog.ToLevel)
	}
	if ackLog.FromLevel != domain.AlertHigh {
		t.Errorf("ack log from_level=%s want high (level is immutable across transitions)", ackLog.FromLevel)
	}
	if ackLog.Operator != "nurse1" {
		t.Errorf("ack log operator=%s want nurse1", ackLog.Operator)
	}
	// Resolve log: from_level and to_level both reflect the alert's level.
	resLog := logs[2]
	if resLog.FromLevel != domain.AlertHigh || resLog.ToLevel != domain.AlertHigh {
		t.Errorf("resolve log levels: from=%s to=%s want high/high", resLog.FromLevel, resLog.ToLevel)
	}
}

func TestTaskListHasOpenAlertFilter(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "F", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	svc.CreateMetricRule(context.Background(), &domain.MetricRule{Metric: "sbp", Name: "BP", HighThreshold: ptrFloat(180), Enabled: true})
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 14), OwnerID: "n1"}
	svc.CreatePlan(context.Background(), plan)
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "n1"})
	// Complete first task with a high value -> generates an open alert.
	svc.CompleteTask(context.Background(), tasks[0].ID, tasks[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, []domain.MetricValue{{Metric: "sbp", Value: 200}})

	open, total, err := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "n1", HasOpenAlert: true})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 task with open alert, got %d", total)
	}
	if open[0].ID != tasks[0].ID {
		t.Fatalf("expected task %d, got %d", tasks[0].ID, open[0].ID)
	}
}

func TestRiskStatsAndSummary(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "RS", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	svc.CreateMetricRule(context.Background(), &domain.MetricRule{
		Metric: "sbp", Name: "BP", Unit: "mmHg",
		LowThreshold: ptrFloat(140), MediumThreshold: ptrFloat(160), HighThreshold: ptrFloat(180), Enabled: true,
	})
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 14), OwnerID: "n1"}
	svc.CreatePlan(context.Background(), plan)
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "n1"})

	// Task 0: high (pending). Task 1: medium (pending).
	svc.CompleteTask(context.Background(), tasks[0].ID, tasks[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, []domain.MetricValue{{Metric: "sbp", Value: 190}})
	svc.CompleteTask(context.Background(), tasks[1].ID, tasks[1].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, []domain.MetricValue{{Metric: "sbp", Value: 170}})

	alerts, _, _ := st.ListAlerts(context.Background(), domain.AlertFilter{PatientID: p.ID})
	// Acknowledge the high one.
	svc.AcknowledgeAlert(context.Background(), alerts[0].ID, alerts[0].Version, "n1", "")

	// Patient risk summary: two open alerts (high + medium).
	rs, err := svc.PatientRiskSummary(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rs.OpenCount != 2 || rs.HighOpenCount != 1 || rs.MediumOpenCount != 1 {
		t.Fatalf("risk summary: %+v", rs)
	}
	if rs.HighestOpenLevel != domain.AlertHigh {
		t.Fatalf("highest open level=%s want high", rs.HighestOpenLevel)
	}

	// Risk stats: total=2, pending=1, acknowledged=1, resolved=0.
	stats, err := svc.RiskStats(context.Background(), domain.RiskStatsFilter{PatientID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 2 || stats.Pending != 1 || stats.Acknowledged != 1 || stats.Resolved != 0 {
		t.Fatalf("risk stats: %+v", stats)
	}
	// Unprocessed = pending + acknowledged (resolved is 0 here).
	if stats.Unprocessed != 2 {
		t.Fatalf("unprocessed=%d want 2", stats.Unprocessed)
	}
	if len(stats.ByLevel) != 2 {
		t.Fatalf("by_level: %+v", stats.ByLevel)
	}
}

// TestRiskStatsUnprocessedExcludesResolved verifies the "unprocessed" tally
// counts only pending + acknowledged alerts and never resolved ones, so it no
// longer equals the total when alerts have been resolved.
func TestRiskStatsUnprocessedExcludesResolved(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "RS2", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	svc.CreateMetricRule(context.Background(), &domain.MetricRule{
		Metric: "sbp", Name: "BP", HighThreshold: ptrFloat(180), Enabled: true,
	})
	plan := &domain.Plan{PatientID: p.ID, Name: "P", IntervalDays: 7, StartDate: future(t), EndDate: future(t).AddDate(0, 0, 21), OwnerID: "n1"}
	svc.CreatePlan(context.Background(), plan)
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "n1"})
	// Three alerts, all high.
	for _, tk := range tasks[:3] {
		svc.CompleteTask(context.Background(), tk.ID, tk.Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, []domain.MetricValue{{Metric: "sbp", Value: 190}})
	}
	alerts, _, _ := st.ListAlerts(context.Background(), domain.AlertFilter{PatientID: p.ID})
	// Resolve all three.
	for _, a := range alerts {
		svc.AcknowledgeAlert(context.Background(), a.ID, a.Version, "n1", "")
		acked, _ := st.GetAlert(context.Background(), a.ID)
		svc.ResolveAlert(context.Background(), acked.ID, acked.Version, "d1", "")
	}
	stats, err := svc.RiskStats(context.Background(), domain.RiskStatsFilter{PatientID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 3 || stats.Resolved != 3 {
		t.Fatalf("risk stats: %+v", stats)
	}
	if stats.Unprocessed != 0 {
		t.Fatalf("unprocessed=%d want 0 (resolved alerts must not count as unprocessed)", stats.Unprocessed)
	}
	if stats.Unprocessed == stats.Total {
		t.Fatalf("unprocessed equals total; resolved alerts were folded in")
	}
}
