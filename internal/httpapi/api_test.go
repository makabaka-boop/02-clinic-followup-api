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

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
func itoaI(n int) string  { return strconv.Itoa(n) }

// TestListTasksRejectsInvalidDate verifies that an invalid planned_from or
// planned_to query parameter returns an error instead of being silently ignored.
func TestListTasksRejectsInvalidDate(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	for _, q := range []string{"planned_from=not-a-date", "planned_to=2026-13-99"} {
		w := do(t, r, "GET", "/api/tasks?"+q, "")
		if w.Code != 400 {
			t.Fatalf("%s: expected 400, got %d: %s", q, w.Code, w.Body.String())
		}
	}
}

// TestPlanUpdateSyncsTasksViaHTTP verifies the full PATCH /api/plans/{id} flow
// propagates a new owner to already-generated tasks.
func TestPlanUpdateSyncsTasksViaHTTP(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-06-30","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)

	// Update owner via PATCH (same dates/interval).
	upd := `{"name":"weekly","interval_days":7,"start_date":"2026-06-16","end_date":"2026-06-30",` +
		`"owner_id":"dr2","tags":["cardio"],"version":` + itoaI(plan.Version) + `}`
	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), upd)
	if w.Code != 200 {
		t.Fatalf("update plan: %d %s", w.Code, w.Body.String())
	}
	// Tasks should now be owned by dr2.
	w = do(t, r, "GET", "/api/tasks?owner_id=dr2", "")
	if w.Code != 200 {
		t.Fatalf("list tasks: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 3 {
		t.Fatalf("expected 3 synced tasks under dr2, got %d", pg.Total)
	}
}

// TestPatientListReturnsTagsHTTP verifies the patient list endpoint returns tags.
func TestPatientListReturnsTagsHTTP(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	createPatient(t, r) // creates with tag "diabetes"
	w := do(t, r, "GET", "/api/patients?per_page=10", "")
	if w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	arr := pg.Data.([]any)
	if len(arr) != 1 {
		t.Fatalf("expected 1 patient, got %d", len(arr))
	}
	tags := arr[0].(map[string]any)["tags"].([]any)
	found := false
	for _, tg := range tags {
		if tg.(string) == "diabetes" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected patient list to include diabetes tag, got %v", tags)
	}
}
