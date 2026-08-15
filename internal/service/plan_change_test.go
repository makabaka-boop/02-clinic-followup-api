package service

import (
	"context"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/store/mock"
)

func TestPlanChangePreservesCompletedAndAuditsPreviousOwner(t *testing.T) {
	s := mock.New()
	svc := New(s, func() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) })
	p := &domain.Patient{Name: "p", Phone: "13800138000"}
	if err := s.CreatePatient(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	plan := &domain.Plan{PatientID: p.ID, Name: "p1", IntervalDays: 7, StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC), OwnerID: "old", Tags: []string{"a"}}
	if err := svc.CreatePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := s.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	if len(tasks) != 3 || tasks[2].PlannedDate.Day() != 30 {
		t.Fatalf("end date task missing: %+v", tasks)
	}
	if err := svc.CompleteTask(context.Background(), tasks[0].ID, tasks[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}); err != nil {
		t.Fatal(err)
	}
	proposed := &domain.Plan{ID: plan.ID, Version: plan.Version, Name: plan.Name, IntervalDays: 7, StartDate: plan.StartDate, EndDate: time.Date(2026, 6, 23, 0, 0, 0, 0, time.UTC), OwnerID: "new", Tags: []string{"b"}}
	preview, err := svc.PreviewPlanChange(context.Background(), proposed)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Stats.Cancelled != 1 || preview.Stats.Adjusted != 1 {
		t.Fatalf("preview stats: %+v", preview.Stats)
	}
	res, err := svc.ConfirmPlanChange(context.Background(), proposed, "operator", "owner changed")
	if err != nil {
		t.Fatal(err)
	}
	if res.History.BeforeOwnerID != "old" || res.History.AfterOwnerID != "new" {
		t.Fatalf("history owner: %+v", res.History)
	}
	if len(res.Cancelled) != 1 {
		t.Fatalf("cancelled: %+v", res.Cancelled)
	}
	completed, err := s.GetTask(context.Background(), tasks[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != domain.TaskCompleted || completed.RecordID == nil {
		t.Fatalf("completed task changed: %+v", completed)
	}
	st, err := s.Stats(context.Background(), time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if st.Total != 2 || st.Cancelled != 1 {
		t.Fatalf("stats include cancelled: %+v", st)
	}
}

func TestTaskCancelledFilter(t *testing.T) {
	s := mock.New()
	p := &domain.Patient{Name: "p", Phone: "13800138000"}
	_ = s.CreatePatient(context.Background(), p)
	plan := &domain.Plan{PatientID: p.ID, Name: "p", IntervalDays: 1, StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC), EndDate: time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC), OwnerID: "o", Status: domain.StatusActive}
	_ = s.CreatePlanWithTasks(context.Background(), plan, GenerateTasks(plan))
	_, _ = New(s, func() time.Time { return time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC) }).ConfirmPlanChange(context.Background(), &domain.Plan{ID: plan.ID, Version: 0, Name: plan.Name, IntervalDays: 1, StartDate: plan.StartDate, EndDate: plan.StartDate, OwnerID: plan.OwnerID}, "o", "shrink")
	items, total, err := s.ListTasks(context.Background(), domain.TaskFilter{Status: domain.TaskCancelled, Page: 1, PerPage: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(items) != 1 || items[0].Status != domain.TaskCancelled {
		t.Fatalf("cancelled filter: total=%d items=%+v", total, items)
	}
}
