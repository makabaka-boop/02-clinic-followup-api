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

func TestPatientPatchPreservesOmittedFieldsAndRejectsArchived(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "POST", "/api/patients", `{"name":"Patch Patient","phone":"13800138000","gender":"female","birth_date":"1990-02-03","notes":"keep","tags":["chronic"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create patient: %d %s", w.Code, w.Body.String())
	}
	var created domain.Patient
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	w = do(t, r, "PATCH", "/api/patients/"+itoa(created.ID), `{"name":"Renamed","version":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch patient: %d %s", w.Code, w.Body.String())
	}
	var patched domain.Patient
	if err := json.Unmarshal(w.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.Status != domain.StatusActive || patched.Gender != "female" || patched.Notes != "keep" || patched.BirthDate == nil || len(patched.Tags) != 1 || patched.Tags[0] != "chronic" {
		t.Fatalf("omitted fields changed: %+v", patched)
	}

	w = do(t, r, "POST", "/api/patients/"+itoa(created.ID)+"/archive?version="+itoaI(patched.Version), "")
	if w.Code != http.StatusOK {
		t.Fatalf("archive patient: %d %s", w.Code, w.Body.String())
	}
	w = do(t, r, "PATCH", "/api/patients/"+itoa(created.ID), `{"name":"Revived","version":2}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected archived patient conflict, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPlanPatchReschedulesTasksAndUpdatesOwnerAndTags(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	w := do(t, r, "POST", "/api/plans", `{"patient_id":`+itoa(pid)+`,"name":"Schedule","interval_days":3,"start_date":"2026-06-16","end_date":"2026-06-22","owner_id":"dr1","tags":["old"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}

	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), `{"interval_days":2,"start_date":"2026-06-17","end_date":"2026-06-21","owner_id":"dr2","tags":["priority","remote"],"version":0}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch plan: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Status != domain.StatusActive || plan.PatientID != pid || plan.CreatedAt.IsZero() || plan.CreatedBy != "tester" {
		t.Fatalf("plan response lost persisted fields: %+v", plan)
	}

	w = do(t, r, "GET", "/api/tasks?owner_id=dr2&tags=priority,remote", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list updated tasks: %d %s", w.Code, w.Body.String())
	}
	var page struct {
		Data  []domain.Task `json:"data"`
		Total int           `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	wantDates := []string{"2026-06-17", "2026-06-19", "2026-06-21"}
	if page.Total != len(wantDates) || len(page.Data) != len(wantDates) {
		t.Fatalf("updated task count=%d data=%d, want %d: %s", page.Total, len(page.Data), len(wantDates), w.Body.String())
	}
	for i, task := range page.Data {
		if got := task.PlannedDate.Format("2006-01-02"); got != wantDates[i] || task.OwnerID != "dr2" || len(task.Tags) != 2 {
			t.Fatalf("task %d not synchronized: %+v", i, task)
		}
	}

	for _, query := range []string{"planned_from=bad", "planned_to=2026-99-01"} {
		w = do(t, r, "GET", "/api/tasks?"+query, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("query %q: expected 400, got %d: %s", query, w.Code, w.Body.String())
		}
	}
}

func TestRetryChainTagsDatesRecordsAndTransferAudit(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	w := do(t, r, "POST", "/api/plans", `{"patient_id":`+itoa(pid)+`,"name":"Retry","interval_days":7,"start_date":"2026-06-16","end_date":"2026-06-16","owner_id":"dr1","tags":["call","priority"]}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create retry plan: %d %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1&tags=call,priority", "")
	var tasksPage struct {
		Data []domain.Task `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tasksPage); err != nil || len(tasksPage.Data) != 1 {
		t.Fatalf("load root task: err=%v body=%s", err, w.Body.String())
	}
	root := tasksPage.Data[0]

	w = do(t, r, "POST", "/api/tasks/"+itoa(root.ID)+"/complete", `{"result":"no_answer","contact_method":"phone","retry_date":"2026-06-20","version":0}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("first retry: %d %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/tasks?retry_only=true&planned_to=2026-06-20&tags=call,priority", "")
	if err := json.Unmarshal(w.Body.Bytes(), &tasksPage); err != nil || len(tasksPage.Data) != 1 {
		t.Fatalf("retry end-date/tag filter: err=%v body=%s", err, w.Body.String())
	}
	firstRetry := tasksPage.Data[0]
	w = do(t, r, "POST", "/api/tasks/"+itoa(firstRetry.ID)+"/complete", `{"result":"no_answer","contact_method":"phone","retry_date":"2026-06-21","version":0}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("second retry: %d %s", w.Code, w.Body.String())
	}

	w = do(t, r, "GET", "/api/tasks?retry_only=true&planned_to=2026-06-21&tags=call,priority", "")
	if err := json.Unmarshal(w.Body.Bytes(), &tasksPage); err != nil || len(tasksPage.Data) != 2 {
		t.Fatalf("load retry tasks: err=%v body=%s", err, w.Body.String())
	}
	secondRetry := tasksPage.Data[1]
	w = do(t, r, "GET", "/api/tasks/"+itoa(secondRetry.ID)+"/retry-chain", "")
	var chain []domain.Task
	if err := json.Unmarshal(w.Body.Bytes(), &chain); err != nil || len(chain) != 3 || chain[0].ID != root.ID {
		t.Fatalf("complete retry chain: err=%v chain=%+v body=%s", err, chain, w.Body.String())
	}

	w = do(t, r, "GET", "/api/tasks/"+itoa(firstRetry.ID)+"/records", "")
	var recordsPage struct {
		Data []domain.Record `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &recordsPage); err != nil || len(recordsPage.Data) != 1 || recordsPage.Data[0].RetryDate == nil || recordsPage.Data[0].RetryDate.Format("2006-01-02") != "2026-06-21" {
		t.Fatalf("retry_date not persisted: err=%v body=%s", err, w.Body.String())
	}

	w = do(t, r, "POST", "/api/tasks/"+itoa(secondRetry.ID)+"/reassign", `{"to_owner_id":"dr2","reason":"coverage","version":0}`)
	var transfer domain.TransferLog
	if err := json.Unmarshal(w.Body.Bytes(), &transfer); err != nil || w.Code != http.StatusOK || transfer.FromOwnerID != "dr1" || transfer.ToOwnerID != "dr2" {
		t.Fatalf("transfer audit incorrect: code=%d err=%v transfer=%+v body=%s", w.Code, err, transfer, w.Body.String())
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

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
func itoaI(n int) string  { return strconv.Itoa(n) }
