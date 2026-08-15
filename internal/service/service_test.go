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
	if err := svc.CompleteTask(context.Background(), task.ID, task.Version, rec); err != nil {
		t.Fatalf("first complete: %v", err)
	}
	// Resubmit with the stale version -> conflict.
	err = svc.CompleteTask(context.Background(), task.ID, task.Version, &domain.Record{Result: "again", ContactMethod: "phone"})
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
	svc.CompleteTask(context.Background(), ts[0].ID, ts[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"})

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

func TestNoAnswerCreatesRetryAndChain(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Retry", Phone: "13800138000"}
	if err := st.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	plan := &domain.Plan{PatientID: p.ID, Name: "retry", IntervalDays: 1, StartDate: future(t), EndDate: future(t), OwnerID: "nurse"}
	if err := svc.CreatePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	items, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "nurse"})
	if len(items) != 1 {
		t.Fatal("missing task")
	}
	d := fixedNow().AddDate(0, 0, 3)
	if err := svc.CompleteTaskWithOutcome(context.Background(), items[0].ID, items[0].Version, &domain.Record{Result: domain.ResultNoAnswer, ContactMethod: "phone"}, &d); err != nil {
		t.Fatal(err)
	}
	chain, err := st.ListRetryChain(context.Background(), items[0].ID)
	if err != nil || len(chain) != 2 {
		t.Fatalf("chain=%+v err=%v", chain, err)
	}
	if chain[1].RetrySequence != 1 || chain[1].SourceTaskID != items[0].ID {
		t.Fatalf("retry metadata=%+v", chain[1])
	}
}

func TestReassignOnlyOpenTask(t *testing.T) {
	svc, st := newSvc(t)
	p := &domain.Patient{Name: "Transfer", Phone: "13800138000"}
	st.CreatePatient(context.Background(), p)
	plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 1, StartDate: future(t), EndDate: future(t), OwnerID: "old"}
	if err := svc.CreatePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	items, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "old"})
	log, err := svc.ReassignTask(context.Background(), items[0].ID, items[0].Version, "new", "coverage", "op")
	if err != nil {
		t.Fatal(err)
	}
	if log.ToOwnerID != "new" {
		t.Fatal(log)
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
