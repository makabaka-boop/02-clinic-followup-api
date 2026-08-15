package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
)

func TestPatientPatchPreservesOmittedFields(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, http.MethodPost, "/api/patients", `{"name":"A","phone":"13800138000","gender":"female","birth_date":"1990-01-02","notes":"keep","tags":["vip"]}`)
	var created domain.Patient
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	w = do(t, r, http.MethodPatch, "/api/patients/"+itoa(created.ID), `{"name":"B","version":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body.String())
	}
	var got domain.Patient
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Gender != "female" || got.BirthDate == nil || got.Notes != "keep" || got.Status != domain.StatusActive || len(got.Tags) != 1 || got.Tags[0] != "vip" {
		t.Fatalf("omitted fields changed: %+v", got)
	}
}

func TestRejectsTrailingJSONAndReversedRanges(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, http.MethodPost, "/api/patients", `{"name":"A","phone":"13800138000"}{"name":"B"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON: got %d", w.Code)
	}
	for _, target := range []string{
		"/api/stats?from=2026-06-17&to=2026-06-16",
		"/api/alerts?from=2026-06-17&to=2026-06-16",
		"/api/risk-stats?from=2026-06-17&to=2026-06-16",
		"/api/tasks?planned_from=2026-06-17&planned_to=2026-06-16",
	} {
		w = do(t, r, http.MethodGet, target, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d", target, w.Code)
		}
	}
}

func TestPlanPatchReschedulesTasksAndArchiveCancelsThem(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	w := do(t, r, http.MethodPost, "/api/plans", `{"patient_id":`+itoa(pid)+`,"name":"P","interval_days":7,"start_date":"2026-06-16","end_date":"2026-06-30","owner_id":"old","tags":["old"]}`)
	var plan domain.Plan
	_ = json.Unmarshal(w.Body.Bytes(), &plan)
	w = do(t, r, http.MethodPatch, "/api/plans/"+itoa(plan.ID), `{"interval_days":5,"start_date":"2026-06-20","end_date":"2026-06-30","owner_id":"new","tags":["a","b"],"version":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch plan: %d %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &plan)
	if plan.PatientID != pid || plan.Status != domain.StatusActive || plan.CreatedAt.IsZero() || plan.CreatedBy == "" {
		t.Fatalf("incomplete plan response: %+v", plan)
	}
	tasks, total, err := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "new", Tags: []string{"a", "b"}})
	if err != nil || total != 3 {
		t.Fatalf("rescheduled tasks: total=%d err=%v tasks=%+v", total, err, tasks)
	}
	if !tasks[0].PlannedDate.Equal(time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("first date=%s", tasks[0].PlannedDate)
	}
	w = do(t, r, http.MethodPost, "/api/plans/"+itoa(plan.ID)+"/archive?version="+itoaI(plan.Version), "")
	if w.Code != http.StatusOK {
		t.Fatalf("archive plan: %d %s", w.Code, w.Body.String())
	}
	tasks, _, _ = st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "new"})
	for _, task := range tasks {
		if task.Status != domain.TaskCancelled {
			t.Fatalf("task not cancelled: %+v", task)
		}
		w = do(t, r, http.MethodPost, "/api/tasks/"+itoa(task.ID)+"/complete", `{"result":"x","contact_method":"phone","version":`+itoaI(task.Version)+`}`)
		if w.Code != http.StatusConflict {
			t.Fatalf("cancelled task completed: %d", w.Code)
		}
	}
}

func TestMissingRecordAndAlertLogParentsReturnNotFound(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	for _, target := range []string{"/api/tasks/999/records", "/api/alerts/999/logs"} {
		w := do(t, r, http.MethodGet, target, "")
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d", target, w.Code)
		}
	}
}

func TestResolvedAlertIsProcessedAndLogsKeepLevel(t *testing.T) {
	h, st, pid, _ := setupAlertScenario(t)
	r := h.Router()
	alerts, _, _ := st.ListAlerts(context.Background(), domain.AlertFilter{PatientID: pid})
	a := alerts[0]
	_ = h.svc.AcknowledgeAlert(context.Background(), a.ID, a.Version, "n", "")
	acked, _ := st.GetAlert(context.Background(), a.ID)
	_ = h.svc.ResolveAlert(context.Background(), acked.ID, acked.Version, "n", "")
	stats, _ := h.svc.RiskStats(context.Background(), domain.RiskStatsFilter{PatientID: pid})
	if stats.Unprocessed != 0 || stats.Resolved != 1 {
		t.Fatalf("stats: %+v", stats)
	}
	logs, _ := st.ListAlertLogs(context.Background(), a.ID)
	for _, log := range logs[1:] {
		if log.FromLevel != domain.AlertHigh || log.ToLevel != domain.AlertHigh {
			t.Fatalf("log levels: %+v", log)
		}
	}
	today := time.Now().Format("2006-01-02")
	w := do(t, r, http.MethodGet, "/api/alerts?to="+today, "")
	var page domain.Page
	_ = json.Unmarshal(w.Body.Bytes(), &page)
	if w.Code != http.StatusOK || page.Total != 1 {
		t.Fatalf("end-date alert missing: %d %s", w.Code, w.Body.String())
	}
}
