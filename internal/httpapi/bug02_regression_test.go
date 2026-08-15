package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
)

func TestPatientPatchPreservesFieldsAndArchivedPatientCannotReactivate(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	w := do(t, r, http.MethodPost, "/api/patients", `{"name":"A","phone":"13800138000","gender":"female","birth_date":"1990-01-02","notes":"keep","tags":["vip"]}`)
	var p domain.Patient
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	w = do(t, r, http.MethodPatch, "/api/patients/"+itoa(p.ID), `{"name":"B","version":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if p.Gender != "female" || p.BirthDate == nil || p.Notes != "keep" || p.Status != domain.StatusActive || len(p.Tags) != 1 {
		t.Fatalf("fields cleared: %+v", p)
	}
	w = do(t, r, http.MethodPatch, "/api/patients/"+itoa(p.ID), `{"status":"invalid","version":1}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid status: %d", w.Code)
	}
	if err := st.ArchivePatient(context.Background(), p.ID, p.Version, "admin"); err != nil {
		t.Fatal(err)
	}
	w = do(t, r, http.MethodPatch, "/api/patients/"+itoa(p.ID), `{"status":"active","version":2}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("reactivate archived patient: %d", w.Code)
	}
}

func TestPlanPatchReschedulesAndAudits(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	w := do(t, r, http.MethodPost, "/api/plans", `{"patient_id":`+itoa(pid)+`,"name":"P","interval_days":7,"start_date":"2026-06-16","end_date":"2026-06-30","owner_id":"old","tags":["old"]}`)
	var plan domain.Plan
	_ = json.Unmarshal(w.Body.Bytes(), &plan)
	w = do(t, r, http.MethodPatch, "/api/plans/"+itoa(plan.ID), `{"owner_id":"new","interval_days":5,"start_date":"2026-06-20","end_date":"2026-06-30","tags":["a","b"],"version":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("plan patch: %d %s", w.Code, w.Body.String())
	}
	tasks, total, _ := st.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, OwnerID: "new", Tags: []string{"a", "b"}})
	if total != 3 {
		t.Fatalf("tasks not rescheduled: %+v", tasks)
	}
	history, err := st.ListPlanChangeHistory(context.Background(), plan.ID)
	if err != nil || len(history) != 1 || history[0].BeforeOwnerID != "old" || history[0].AfterOwnerID != "new" {
		t.Fatalf("history: %+v err=%v", history, err)
	}
	current, _ := st.GetPlan(context.Background(), plan.ID)
	if len(current.Tags) != 2 || current.Tags[0] != "a" || current.Tags[1] != "b" {
		t.Fatalf("current tags: %+v", current.Tags)
	}
}

func TestTaskQueryValidationMissingResourcesAndPlanLimit(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	for _, target := range []string{
		"/api/tasks?plan_id=nope",
		"/api/tasks?plan_id=0",
		"/api/tasks?planned_from=nope",
		"/api/tasks?planned_to=nope",
		"/api/tasks?planned_from=2026-06-20&planned_to=2026-06-19",
		"/api/plans?patient_id=nope",
		"/api/stats?from=2026-06-20&to=2026-06-19",
	} {
		w := do(t, r, http.MethodGet, target, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d", target, w.Code)
		}
	}
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/tasks/999/records", ""},
		{http.MethodPatch, "/api/patients/999", `{"name":"x","version":0}`},
		{http.MethodPatch, "/api/plans/999", `{"name":"x","version":0}`},
		{http.MethodPost, "/api/patients/999/archive?version=0", ""},
		{http.MethodPost, "/api/plans/999/archive?version=0", ""},
	} {
		w := do(t, r, tc.method, tc.target, tc.body)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d %s", tc.target, w.Code, w.Body.String())
		}
	}
	pid := createPatient(t, r)
	w := do(t, r, http.MethodPost, "/api/plans", `{"patient_id":`+itoa(pid)+`,"name":"huge","interval_days":1,"start_date":"2026-06-16","end_date":"2036-06-16","owner_id":"o"}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("huge plan: %d %s", w.Code, w.Body.String())
	}
}

func TestCancelledTasksAreNotReusedOrCompleted(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	w := do(t, r, http.MethodPost, "/api/plans", `{"patient_id":`+itoa(pid)+`,"name":"P","interval_days":7,"start_date":"2026-06-16","end_date":"2026-06-30","owner_id":"o","tags":["x"]}`)
	var plan domain.Plan
	_ = json.Unmarshal(w.Body.Bytes(), &plan)
	w = do(t, r, http.MethodPatch, "/api/plans/"+itoa(plan.ID), `{"end_date":"2026-06-23","version":0}`)
	_ = json.Unmarshal(w.Body.Bytes(), &plan)
	cancelled, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, Status: domain.TaskCancelled})
	if len(cancelled) != 1 {
		t.Fatalf("cancelled: %+v", cancelled)
	}
	w = do(t, r, http.MethodPost, "/api/tasks/"+itoa(cancelled[0].ID)+"/complete", `{"result":"x","contact_method":"phone","version":`+itoaI(cancelled[0].Version)+`}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("cancelled task completed: %d", w.Code)
	}
	w = do(t, r, http.MethodPatch, "/api/plans/"+itoa(plan.ID), `{"end_date":"2026-06-30","version":1}`)
	if w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	pending, total, _ := st.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, Status: domain.TaskPending})
	if total != 3 || pending[2].PlannedDate.Day() != 30 || pending[2].ID == cancelled[0].ID {
		t.Fatalf("cancelled task reused: %+v", pending)
	}
	stats, _ := st.Stats(context.Background(), time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC))
	if stats.Total != 3 {
		t.Fatalf("cancelled task counted operationally: %+v", stats)
	}
}
