package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/service"
	"clinic-followup-api/internal/store/mock"
)

func newAPI(t *testing.T) (*Handler, *mock.Store) {
	t.Helper()
	st := mock.New()
	svc := service.New(st, func() time.Time { return time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC) })
	return New(svc), st
}

func do(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Header.Set("X-Operator", "tester")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func createPatient(t *testing.T, h http.Handler) int64 {
	t.Helper()
	body := `{"name":"Zhang San","phone":"13800138000","gender":"male","tags":["diabetes"]}`
	w := do(t, h, "POST", "/api/patients", body)
	if w.Code != 201 {
		t.Fatalf("create patient: %d %s", w.Code, w.Body.String())
	}
	var p domain.Patient
	json.Unmarshal(w.Body.Bytes(), &p)
	return p.ID
}

func TestCreatePatientInvalidPhone(t *testing.T) {
	h, _ := newAPI(t)
	w := do(t, h.Router(), "POST", "/api/patients", `{"name":"x","phone":"123"}`)
	if w.Code != 422 {
		t.Fatalf("expected 422, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["error"]["code"] != "validation" {
		t.Fatalf("unexpected error: %s", w.Body.String())
	}
}

func TestPatientCRUD(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createPatient(t, r)

	// Get.
	w := do(t, r, "GET", "/api/patients/"+itoa(id), "")
	if w.Code != 200 {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	var p domain.Patient
	json.Unmarshal(w.Body.Bytes(), &p)
	if p.Name != "Zhang San" {
		t.Fatalf("name=%s", p.Name)
	}

	// Update.
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"Zhang San Updated","phone":"13900139000","version":0}`)
	if w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body.String())
	}

	// Stale version -> conflict.
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"Stale","phone":"13900139000","version":0}`)
	if w.Code != 409 {
		t.Fatalf("expected 409 conflict, got %d", w.Code)
	}
}

func TestPatientArchive(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createPatient(t, r)
	w := do(t, r, "POST", "/api/patients/"+itoa(id)+"/archive?version=0", "")
	if w.Code != 200 {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	// Re-archive with stale version -> conflict.
	w = do(t, r, "POST", "/api/patients/"+itoa(id)+"/archive?version=0", "")
	if w.Code != 409 {
		t.Fatalf("expected 409 on re-archive, got %d", w.Code)
	}
}

func TestPagination(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	for i := 0; i < 5; i++ {
		createPatient(t, r)
	}
	w := do(t, r, "GET", "/api/patients?page=1&per_page=2", "")
	if w.Code != 200 {
		t.Fatalf("list: %d", w.Code)
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 5 || pg.Page != 1 || pg.PerPage != 2 {
		t.Fatalf("pagination: %+v", pg)
	}
}

func TestPlanFlowAndTaskFilter(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)

	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly follow-up","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, h.Router(), "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)

	// List tasks filtered by owner+tag.
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1&tags=cardio", "")
	if w.Code != 200 {
		t.Fatalf("list tasks: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 4 {
		t.Fatalf("expected 4 tasks, got %d", pg.Total)
	}

	// Complete a task.
	var first domain.Task
	b, _ := json.Marshal(pg.Data.([]any)[0])
	json.Unmarshal(b, &first)
	w = do(t, r, "POST", "/api/tasks/"+itoa(first.ID)+"/complete",
		`{"result":"stable","contact_method":"phone","next_suggestion":"continue","version":`+itoaI(first.Version)+`}`)
	if w.Code != 201 {
		t.Fatalf("complete: %d %s", w.Code, w.Body.String())
	}
	// Duplicate completion rejected.
	w = do(t, r, "POST", "/api/tasks/"+itoa(first.ID)+"/complete",
		`{"result":"again","contact_method":"phone","version":`+itoaI(first.Version)+`}`)
	if w.Code != 409 {
		t.Fatalf("expected 409 on duplicate, got %d", w.Code)
	}
}

func TestBatchOverdueEndpoint(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	// Insert past-due tasks directly to bypass start-date validation.
	tasks := service.GenerateTasks(&domain.Plan{
		PatientID: pid, OwnerID: "dr1", IntervalDays: 1,
		StartDate: time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC),
	})
	st.CreatePlanWithTasks(context.Background(), &domain.Plan{
		PatientID: pid, Name: "old", IntervalDays: 1, OwnerID: "dr1",
		StartDate: time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC), Status: domain.StatusActive,
	}, tasks)

	w := do(t, r, "POST", "/api/tasks/batch-overdue", "")
	if w.Code != 200 {
		t.Fatalf("batch overdue: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]int
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["marked_overdue"] != 5 {
		t.Fatalf("expected 5 overdue, got %d", resp["marked_overdue"])
	}
}

func TestStatsEndpoint(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	tasks := service.GenerateTasks(&domain.Plan{
		PatientID: pid, OwnerID: "dr1", IntervalDays: 1,
		StartDate: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC),
	})
	st.CreatePlanWithTasks(context.Background(), &domain.Plan{
		PatientID: pid, Name: "s", IntervalDays: 1, OwnerID: "dr1",
		StartDate: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC), Status: domain.StatusActive,
	}, tasks)
	ts, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{OwnerID: "dr1"})
	st.CompleteTask(context.Background(), ts[0].ID, ts[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"})

	w := do(t, r, "GET", "/api/stats?from=2026-06-15&to=2026-06-17", "")
	if w.Code != 200 {
		t.Fatalf("stats: %d %s", w.Code, w.Body.String())
	}
	var s domain.Stats
	json.Unmarshal(w.Body.Bytes(), &s)
	if s.Total != 3 || s.Completed != 1 {
		t.Fatalf("stats: %+v", s)
	}
}

func TestHealthEndpoints(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "GET", "/healthz", "")
	if w.Code != 200 {
		t.Fatalf("healthz: %d", w.Code)
	}
	w = do(t, r, "GET", "/readyz", "")
	if w.Code != 200 {
		t.Fatalf("readyz: %d", w.Code)
	}
}

func TestInvalidJSON(t *testing.T) {
	h, _ := newAPI(t)
	w := do(t, h.Router(), "POST", "/api/patients", `{"name":`)
	if w.Code != 400 {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

// --- Issue 1: patient PATCH is a true partial update ---
func TestPatientPATCHPreservesUnsubmittedFields(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createPatient(t, r)

	// PATCH only the name; gender, birth_date, notes, tags should be preserved.
	w := do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"New Name","version":0}`)
	if w.Code != 200 {
		t.Fatalf("patch: %d %s", w.Code, w.Body.String())
	}
	var p domain.Patient
	json.Unmarshal(w.Body.Bytes(), &p)
	if p.Gender != "male" {
		t.Errorf("gender cleared: %q", p.Gender)
	}
	if len(p.Tags) != 1 || p.Tags[0] != "diabetes" {
		t.Errorf("tags cleared: %v", p.Tags)
	}
	if p.Status != "active" {
		t.Errorf("status cleared: %q", p.Status)
	}
}

// --- Issue 2: archived patient cannot be updated or reactivated ---
func TestArchivedPatientCannotBeUpdated(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createPatient(t, r)
	w := do(t, r, "POST", "/api/patients/"+itoa(id)+"/archive?version=0", "")
	if w.Code != 200 {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/patients/"+itoa(id), "")
	var p domain.Patient
	json.Unmarshal(w.Body.Bytes(), &p)
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"Reactivated","version":`+itoaI(p.Version)+`}`)
	if w.Code == 200 {
		t.Fatalf("expected error updating archived patient, got 200")
	}
}

func TestPatientStatusValidation(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createPatient(t, r)
	w := do(t, r, "GET", "/api/patients/"+itoa(id), "")
	var p domain.Patient
	json.Unmarshal(w.Body.Bytes(), &p)
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"status":"frozen","version":`+itoaI(p.Version)+`}`)
	if w.Code != 422 {
		t.Fatalf("expected 422 for invalid status, got %d: %s", w.Code, w.Body.String())
	}
}

// --- Issue 3: plan PATCH syncs tasks and creates history ---
func TestPlanPatchSyncsTasks(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-06-23","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)
	patchBody := `{"interval_days":7,"start_date":"2026-06-16","end_date":"2026-06-23",` +
		`"owner_id":"dr2","version":` + itoaI(plan.Version) + `}`
	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), patchBody)
	if w.Code != 200 {
		t.Fatalf("patch plan: %d %s", w.Code, w.Body.String())
	}
	tasks, _, _ := h.svc.Store().ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	for _, tk := range tasks {
		if tk.Status == domain.TaskPending && tk.OwnerID != "dr2" {
			t.Errorf("task %d owner not synced: %s", tk.ID, tk.OwnerID)
		}
	}
	history, _ := h.svc.Store().ListPlanChangeHistory(context.Background(), plan.ID)
	if len(history) == 0 {
		t.Errorf("expected change history after plan PATCH")
	}
}

// --- Issue 4: cancelled tasks don't block regeneration on re-expand ---
func TestCancelledTaskDoesNotBlockRegeneration(t *testing.T) {
	h, st := newAPI(t)
	pid := createPatient(t, h.Router())
	plan := &domain.Plan{
		PatientID: pid, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan, service.GenerateTasks(plan))
	// Shrink the plan to cancel future tasks.
	shrink := &domain.Plan{ID: plan.ID, Version: plan.Version, Name: plan.Name, IntervalDays: 7,
		StartDate: plan.StartDate, EndDate: plan.StartDate, OwnerID: plan.OwnerID}
	_, err := st.ApplyPlanChange(context.Background(), plan.ID, shrink, "op", "shrink")
	if err != nil {
		t.Fatalf("shrink: %v", err)
	}
	// Re-expand to original range; cancelled tasks should not block regeneration.
	expand := &domain.Plan{ID: plan.ID, Version: plan.Version + 1, Name: plan.Name, IntervalDays: 7,
		StartDate: plan.StartDate, EndDate: time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC), OwnerID: plan.OwnerID}
	res, err := st.ApplyPlanChange(context.Background(), plan.ID, expand, "op", "expand")
	if err != nil {
		t.Fatalf("re-expand: %v", err)
	}
	if len(res.Added) == 0 {
		t.Fatalf("expected tasks to be regenerated after re-expand, got 0 added")
	}
}

// --- Issue 5: cancelled task cannot be completed ---
func TestCancelledTaskCannotBeCompleted(t *testing.T) {
	h, st := newAPI(t)
	pid := createPatient(t, h.Router())
	plan := &domain.Plan{
		PatientID: pid, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan, service.GenerateTasks(plan))
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	if err := st.ArchivePlan(context.Background(), plan.ID, plan.Version, "op"); err != nil {
		t.Fatal(err)
	}
	err := st.CompleteTask(context.Background(), tasks[0].ID, tasks[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"})
	if err == nil {
		t.Fatal("expected error completing cancelled task")
	}
}

// --- Issue 6: archived patient/plan tasks are cancelled ---
func TestArchivePatientCancelsTasks(t *testing.T) {
	h, st := newAPI(t)
	pid := createPatient(t, h.Router())
	plan := &domain.Plan{
		PatientID: pid, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 7, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan, service.GenerateTasks(plan))
	if err := st.ArchivePatient(context.Background(), pid, 0, "op"); err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	for _, tk := range tasks {
		if tk.Status == domain.TaskPending || tk.Status == domain.TaskOverdue {
			t.Errorf("task %d still open after patient archive: %s", tk.ID, tk.Status)
		}
	}
}

func TestArchivePlanCancelsTasks(t *testing.T) {
	h, st := newAPI(t)
	pid := createPatient(t, h.Router())
	plan := &domain.Plan{
		PatientID: pid, Name: "p", IntervalDays: 7,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 7, 7, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan, service.GenerateTasks(plan))
	if err := st.ArchivePlan(context.Background(), plan.ID, plan.Version, "op"); err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := st.ListTasks(context.Background(), domain.TaskFilter{PlanID: plan.ID, PerPage: 100})
	for _, tk := range tasks {
		if tk.Status == domain.TaskPending || tk.Status == domain.TaskOverdue {
			t.Errorf("task %d still open after plan archive: %s", tk.ID, tk.Status)
		}
	}
}

// --- Issue 9: multi-tag filter uses AND semantics ---
func TestMultiTagFilterANDSemantics(t *testing.T) {
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	plan1 := &domain.Plan{
		PatientID: pid, Name: "p1", IntervalDays: 7,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Tags: []string{"a"}, Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan1, service.GenerateTasks(plan1))
	plan2 := &domain.Plan{
		PatientID: pid, Name: "p2", IntervalDays: 7,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Tags: []string{"a", "b"}, Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan2, service.GenerateTasks(plan2))
	w := do(t, r, "GET", "/api/tasks?tags=a,b", "")
	if w.Code != 200 {
		t.Fatalf("list tasks: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 task with both tags, got %d", pg.Total)
	}
}

// --- Issue 10: invalid query params are rejected ---
func TestInvalidPlanIDParam(t *testing.T) {
	h, _ := newAPI(t)
	w := do(t, h.Router(), "GET", "/api/tasks?plan_id=abc", "")
	if w.Code != 400 {
		t.Fatalf("expected 400 for invalid plan_id, got %d: %s", w.Code, w.Body.String())
	}
}

func TestZeroPlanIDParam(t *testing.T) {
	h, _ := newAPI(t)
	w := do(t, h.Router(), "GET", "/api/tasks?plan_id=0", "")
	if w.Code != 400 {
		t.Fatalf("expected 400 for zero plan_id, got %d: %s", w.Code, w.Body.String())
	}
}

func TestInvalidPlannedFromParam(t *testing.T) {
	h, _ := newAPI(t)
	w := do(t, h.Router(), "GET", "/api/tasks?planned_from=not-a-date", "")
	if w.Code != 400 {
		t.Fatalf("expected 400 for invalid planned_from, got %d: %s", w.Code, w.Body.String())
	}
}

// --- Issue 11: stats from > to validation ---
func TestStatsFromAfterTo(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "GET", "/api/stats?from=2026-07-01&to=2026-06-01", "")
	if w.Code != 422 {
		t.Fatalf("expected 422 for from > to, got %d: %s", w.Code, w.Body.String())
	}
}

// --- Issue 12: list records for non-existent task returns 404 ---
func TestListRecordsNotFound(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "GET", "/api/tasks/99999/records", "")
	if w.Code != 404 {
		t.Fatalf("expected 404 for non-existent task records, got %d: %s", w.Code, w.Body.String())
	}
}

// --- Issue 12: archive non-existent patient/plan returns 404, not 409 ---
func TestArchiveNonExistentPatient(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "POST", "/api/patients/99999/archive?version=0", "")
	if w.Code != 404 {
		t.Fatalf("expected 404 for non-existent patient archive, got %d: %s", w.Code, w.Body.String())
	}
}

func TestArchiveNonExistentPlan(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "POST", "/api/plans/99999/archive?version=0", "")
	if w.Code != 404 {
		t.Fatalf("expected 404 for non-existent plan archive, got %d: %s", w.Code, w.Body.String())
	}
}

// --- Issue 13: plan change rejects excessive task count ---
func TestPlanChangeRejectsExcessiveTasks(t *testing.T) {
	h, st := newAPI(t)
	pid := createPatient(t, h.Router())
	plan := &domain.Plan{
		PatientID: pid, Name: "p", IntervalDays: 1,
		StartDate: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
		EndDate:   time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC),
		OwnerID:   "dr1", Status: domain.StatusActive,
	}
	st.CreatePlanWithTasks(context.Background(), plan, service.GenerateTasks(plan))
	huge := &domain.Plan{ID: plan.ID, Version: plan.Version, Name: plan.Name, IntervalDays: 1,
		StartDate: plan.StartDate, EndDate: plan.StartDate.AddDate(4, 0, 0), OwnerID: plan.OwnerID}
	_, err := st.ApplyPlanChange(context.Background(), plan.ID, huge, "op", "expand")
	if err == nil {
		t.Fatal("expected error for excessive task count")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
func itoaI(n int) string  { return strconv.Itoa(n) }
