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
	st.CompleteTask(context.Background(), ts[0].ID, ts[0].Version, &domain.Record{Result: "ok", ContactMethod: "phone"}, nil, nil)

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

// --- metric rules, alerts, risk tests ----------------------------------

func createMetricRule(t *testing.T, h http.Handler) int64 {
	t.Helper()
	body := `{"metric":"sbp","name":"Systolic BP","unit":"mmHg",` +
		`"low_threshold":140,"medium_threshold":160,"high_threshold":180}`
	w := do(t, h, "POST", "/api/metric-rules", body)
	if w.Code != 201 {
		t.Fatalf("create metric rule: %d %s", w.Code, w.Body.String())
	}
	var r domain.MetricRule
	json.Unmarshal(w.Body.Bytes(), &r)
	return r.ID
}

func completeWithMetrics(t *testing.T, h http.Handler, taskID int64, version int) {
	t.Helper()
	body := `{"result":"high BP","contact_method":"phone","version":` + itoaI(version) +
		`,"metrics":[{"metric":"sbp","value":190}]}`
	w := do(t, h, "POST", "/api/tasks/"+itoa(taskID)+"/complete", body)
	if w.Code != 201 {
		t.Fatalf("complete: %d %s", w.Code, w.Body.String())
	}
}

func setupAlertScenario(t *testing.T) (*Handler, *mock.Store, int64, int64) {
	t.Helper()
	h, st := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	createMetricRule(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	var first domain.Task
	b, _ := json.Marshal(pg.Data.([]any)[0])
	json.Unmarshal(b, &first)
	completeWithMetrics(t, r, first.ID, first.Version)
	return h, st, pid, first.ID
}

func TestMetricRuleCRUD(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createMetricRule(t, r)

	// Detail.
	w := do(t, r, "GET", "/api/metric-rules/"+itoa(id), "")
	if w.Code != 200 {
		t.Fatalf("get rule: %d %s", w.Code, w.Body.String())
	}
	var rule domain.MetricRule
	json.Unmarshal(w.Body.Bytes(), &rule)
	if rule.Metric != "sbp" || rule.Enabled != true {
		t.Fatalf("rule: %+v", rule)
	}

	// Update (disable + raise thresholds).
	w = do(t, r, "PATCH", "/api/metric-rules/"+itoa(id),
		`{"metric":"sbp","name":"Systolic BP","unit":"mmHg","low_threshold":145,"medium_threshold":165,"high_threshold":185,"enabled":false,"version":0}`)
	if w.Code != 200 {
		t.Fatalf("update rule: %d %s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &rule)
	if rule.Enabled != false || rule.Version != 1 {
		t.Fatalf("updated rule: %+v", rule)
	}

	// Stale version -> conflict.
	w = do(t, r, "PATCH", "/api/metric-rules/"+itoa(id),
		`{"metric":"sbp","name":"x","low_threshold":145,"medium_threshold":165,"high_threshold":185,"enabled":true,"version":0}`)
	if w.Code != 409 {
		t.Fatalf("expected 409 stale rule, got %d", w.Code)
	}

	// List with enabled filter.
	w = do(t, r, "GET", "/api/metric-rules?enabled=false", "")
	if w.Code != 200 {
		t.Fatalf("list rules: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 disabled rule, got %d", pg.Total)
	}
}

func TestCompleteTaskGeneratesAlertViaHTTP(t *testing.T) {
	h, st, _, _ := setupAlertScenario(t)
	r := h.Router()

	alerts, total, _ := st.ListAlerts(context.Background(), domain.AlertFilter{})
	if total != 1 {
		t.Fatalf("expected 1 alert, got %d", total)
	}
	a := alerts[0]
	if a.Level != domain.AlertHigh || a.Status != domain.AlertPending {
		t.Fatalf("alert: %+v", a)
	}

	// List alerts filtered by level + status.
	w := do(t, r, "GET", "/api/alerts?level=high&status=pending", "")
	if w.Code != 200 {
		t.Fatalf("list alerts: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 filtered alert, got %d", pg.Total)
	}

	// Alert detail.
	w = do(t, r, "GET", "/api/alerts/"+itoa(a.ID), "")
	if w.Code != 200 {
		t.Fatalf("get alert: %d %s", w.Code, w.Body.String())
	}
}

func TestAlertLifecycleViaHTTP(t *testing.T) {
	h, st, pid, _ := setupAlertScenario(t)
	r := h.Router()
	alerts, _, _ := st.ListAlerts(context.Background(), domain.AlertFilter{PatientID: pid})
	a := alerts[0]

	// Acknowledge.
	w := do(t, r, "POST", "/api/alerts/"+itoa(a.ID)+"/acknowledge", `{"version":0,"note":"seen"}`)
	if w.Code != 200 {
		t.Fatalf("acknowledge: %d %s", w.Code, w.Body.String())
	}
	var acked domain.Alert
	json.Unmarshal(w.Body.Bytes(), &acked)
	if acked.Status != domain.AlertAcknowledged {
		t.Fatalf("status=%s", acked.Status)
	}

	// Resolve.
	w = do(t, r, "POST", "/api/alerts/"+itoa(a.ID)+"/resolve", `{"version":1,"note":"done"}`)
	if w.Code != 200 {
		t.Fatalf("resolve: %d %s", w.Code, w.Body.String())
	}

	// Logs.
	w = do(t, r, "GET", "/api/alerts/"+itoa(a.ID)+"/logs", "")
	if w.Code != 200 {
		t.Fatalf("logs: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 3 {
		t.Fatalf("expected 3 logs, got %d", pg.Total)
	}
}

func TestPatientDetailRiskSummary(t *testing.T) {
	h, _, pid, _ := setupAlertScenario(t)
	r := h.Router()
	w := do(t, r, "GET", "/api/patients/"+itoa(pid), "")
	if w.Code != 200 {
		t.Fatalf("get patient: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		domain.Patient
		RiskSummary *domain.RiskSummary `json:"risk_summary"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.RiskSummary == nil {
		t.Fatal("expected risk_summary on patient detail")
	}
	if resp.RiskSummary.OpenCount != 1 || resp.RiskSummary.HighOpenCount != 1 {
		t.Fatalf("risk summary: %+v", resp.RiskSummary)
	}
	if resp.RiskSummary.HighestOpenLevel != domain.AlertHigh {
		t.Fatalf("highest open level=%s", resp.RiskSummary.HighestOpenLevel)
	}
}

func TestTaskListHasOpenAlertFilter(t *testing.T) {
	h, _, _, _ := setupAlertScenario(t)
	r := h.Router()
	w := do(t, r, "GET", "/api/tasks?has_open_alert=true", "")
	if w.Code != 200 {
		t.Fatalf("list tasks: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 task with open alert, got %d", pg.Total)
	}
}

func TestRiskStatsEndpoint(t *testing.T) {
	h, _, pid, _ := setupAlertScenario(t)
	r := h.Router()
	w := do(t, r, "GET", "/api/risk-stats?patient_id="+itoa(pid), "")
	if w.Code != 200 {
		t.Fatalf("risk stats: %d %s", w.Code, w.Body.String())
	}
	var rs domain.RiskStats
	json.Unmarshal(w.Body.Bytes(), &rs)
	if rs.Total != 1 || rs.Pending != 1 {
		t.Fatalf("risk stats: %+v", rs)
	}
	if rs.Unprocessed != 1 {
		t.Fatalf("unprocessed=%d want 1", rs.Unprocessed)
	}

	today := time.Now().Format("2006-01-02")
	w = do(t, r, "GET", "/api/risk-stats?patient_id="+itoa(pid)+"&to="+today, "")
	if w.Code != 200 {
		t.Fatalf("same-day risk stats: %d %s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &rs)
	if rs.Total != 1 {
		t.Fatalf("same-day risk stats total=%d want 1", rs.Total)
	}
}

func TestRiskEndpointsRejectInvalidDates(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	for _, target := range []string{
		"/api/alerts?from=not-a-date",
		"/api/risk-stats?to=not-a-date",
	} {
		w := do(t, r, "GET", target, "")
		if w.Code != 400 {
			t.Fatalf("GET %s: got %d, want 400: %s", target, w.Code, w.Body.String())
		}
	}
}

func TestMetricRuleValidationHTTP(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "POST", "/api/metric-rules", `{"metric":"sbp","name":"BP"}`)
	if w.Code != 422 {
		t.Fatalf("expected 422 missing thresholds, got %d: %s", w.Code, w.Body.String())
	}
}

// --- regression tests for the confirmed follow-up API issues ---------------

// Issue: PATCH with only name+phone used to clear status, gender, birth_date,
// notes and tags. They must now be preserved.
func TestPatientPatchPreservesOmittedFields(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	id := createPatient(t, r)

	// Round-trip the created patient to capture its full state, then enrich it
	// with gender/birth_date/notes/tags via a PATCH carrying all fields.
	body := `{"name":"Zhang San","phone":"13800138000","gender":"male",` +
		`"birth_date":"1980-05-05","notes":"diabetic","tags":["diabetes","hypertension"],"version":0}`
	w := do(t, r, "PATCH", "/api/patients/"+itoa(id), body)
	if w.Code != 200 {
		t.Fatalf("enrich patch: %d %s", w.Code, w.Body.String())
	}

	// Now PATCH only name+phone+version: every other field must be preserved.
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"Zhang San Updated","phone":"13900139000","version":1}`)
	if w.Code != 200 {
		t.Fatalf("partial patch: %d %s", w.Code, w.Body.String())
	}
	p := domain.Patient{}
	json.Unmarshal(w.Body.Bytes(), &p)
	if p.Status != domain.StatusActive {
		t.Errorf("status=%s want active", p.Status)
	}
	if p.Gender != "male" {
		t.Errorf("gender=%s want male (should be preserved)", p.Gender)
	}
	if p.BirthDate == nil || p.BirthDate.Format("2006-01-02") != "1980-05-05" {
		t.Errorf("birth_date=%v want 1980-05-05", p.BirthDate)
	}
	if p.Notes != "diabetic" {
		t.Errorf("notes=%q want diabetic (should be preserved)", p.Notes)
	}
	if len(p.Tags) != 2 || p.Tags[0] != "diabetes" || p.Tags[1] != "hypertension" {
		t.Errorf("tags=%v want [diabetes hypertension]", p.Tags)
	}

	// A targeted PATCH changes only the supplied keys; omitted keys are kept.
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"ZS","phone":"13900139000","gender":"female","tags":["onlytag"],"version":2}`)
	if w.Code != 200 {
		t.Fatalf("targeted patch: %d %s", w.Code, w.Body.String())
	}
	p = domain.Patient{}
	json.Unmarshal(w.Body.Bytes(), &p)
	if p.Gender != "female" {
		t.Errorf("gender=%s want female (should be updated)", p.Gender)
	}
	if len(p.Tags) != 1 || p.Tags[0] != "onlytag" {
		t.Errorf("tags=%v want [onlytag] (should be replaced)", p.Tags)
	}
	if p.BirthDate == nil || p.BirthDate.Format("2006-01-02") != "1980-05-05" {
		t.Errorf("birth_date=%v want 1980-05-05 (should be preserved)", p.BirthDate)
	}
	if p.Notes != "diabetic" {
		t.Errorf("notes=%q want diabetic (should be preserved)", p.Notes)
	}
	if p.Status != domain.StatusActive {
		t.Errorf("status=%s want active", p.Status)
	}

	// Explicitly clearing tags with an empty array works.
	w = do(t, r, "PATCH", "/api/patients/"+itoa(id),
		`{"name":"ZS","phone":"13900139000","tags":[],"version":3}`)
	if w.Code != 200 {
		t.Fatalf("clear tags patch: %d %s", w.Code, w.Body.String())
	}
	p = domain.Patient{}
	json.Unmarshal(w.Body.Bytes(), &p)
	if len(p.Tags) != 0 {
		t.Errorf("tags=%v want [] (should be cleared)", p.Tags)
	}
}

// Issue: a request body with two consecutive JSON objects must be rejected
// rather than silently accepting the first.
func TestJSONBodyRejectsTrailingContent(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	cases := []struct {
		name string
		body string
	}{
		{"two objects", `{"name":"x","phone":"13800138000"}{"name":"y","phone":"13800138000"}`},
		{"trailing garbage", `{"name":"x","phone":"13800138000"}garbage`},
		{"trailing number", `{"name":"x","phone":"13800138000"}123`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := do(t, r, "POST", "/api/patients", c.body)
			if w.Code != 400 {
				t.Fatalf("expected 400 for trailing content, got %d: %s", w.Code, w.Body.String())
			}
			// No patient should have been created.
			w = do(t, r, "GET", "/api/patients", "")
			var pg domain.Page
			json.Unmarshal(w.Body.Bytes(), &pg)
			if pg.Total != 0 {
				t.Fatalf("expected no patients created, got %d", pg.Total)
			}
		})
	}
}

// Issue: date-range endpoints accepted from>to and silently returned empty
// results. They must now return a validation error.
func TestDateRangeRejectsFromAfterTo(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	targets := []string{
		"/api/stats?from=2026-06-30&to=2026-06-01",
		"/api/risk-stats?patient_id=" + itoa(pid) + "&from=2026-06-30&to=2026-06-01",
		"/api/alerts?from=2026-06-30&to=2026-06-01",
		"/api/tasks?planned_from=2026-06-30&planned_to=2026-06-01",
	}
	for _, target := range targets {
		w := do(t, r, "GET", target, "")
		if w.Code != 422 {
			t.Fatalf("GET %s: got %d, want 422: %s", target, w.Code, w.Body.String())
		}
		var resp map[string]map[string]any
		json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["error"]["code"] != "validation" {
			t.Fatalf("GET %s: unexpected error %s", target, w.Body.String())
		}
	}
}

// Issue: querying records of a non-existent task (or logs of a non-existent
// alert) returned an empty 200 list instead of 404.
func TestRecordsAndLogs404ForMissingResource(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	w := do(t, r, "GET", "/api/tasks/999/records", "")
	if w.Code != 404 {
		t.Fatalf("records of missing task: got %d, want 404: %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/alerts/999/logs", "")
	if w.Code != 404 {
		t.Fatalf("logs of missing alert: got %d, want 404: %s", w.Code, w.Body.String())
	}
}

// Issue: after archiving a patient, its plans must be archived too, and the
// incomplete tasks of archived plans/patients must not be completable.
func TestArchiveCascadeBlocksCompletion(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)

	// Grab one pending task to attempt completion after archive.
	var pg domain.Page
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	var task domain.Task
	b, _ := json.Marshal(pg.Data.([]any)[0])
	json.Unmarshal(b, &task)

	// Archive the plan: completing its pending tasks must now be rejected.
	w = do(t, r, "POST", "/api/plans/"+itoa(plan.ID)+"/archive?version=0", "")
	if w.Code != 200 {
		t.Fatalf("archive plan: %d %s", w.Code, w.Body.String())
	}
	w = do(t, r, "POST", "/api/tasks/"+itoa(task.ID)+"/complete",
		`{"result":"ok","contact_method":"phone","version":`+itoaI(task.Version)+`}`)
	if w.Code != 409 {
		t.Fatalf("complete archived-plan task: got %d, want 409: %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1&status=pending", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 0 {
		t.Fatalf("archived-plan pending tasks still queryable: total=%d", pg.Total)
	}

	// Create a second patient+plan, archive the patient: the plan should be
	// cascaded to archived and its task also uncompletable.
	pid2 := createPatient(t, r)
	body2 := `{"patient_id":` + itoa(pid2) + `,"name":"Weekly2","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr2","tags":["x"]}`
	w = do(t, r, "POST", "/api/plans", body2)
	if w.Code != 201 {
		t.Fatalf("create plan2: %d %s", w.Code, w.Body.String())
	}
	var plan2 domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan2)
	// Fetch the plan's version after creation for the archive call.
	w = do(t, r, "GET", "/api/plans/"+itoa(plan2.ID), "")
	json.Unmarshal(w.Body.Bytes(), &plan2)

	w = do(t, r, "GET", "/api/tasks?owner_id=dr2", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	b, _ = json.Marshal(pg.Data.([]any)[0])
	json.Unmarshal(b, &task)

	w = do(t, r, "POST", "/api/patients/"+itoa(pid2)+"/archive?version=0", "")
	if w.Code != 200 {
		t.Fatalf("archive patient: %d %s", w.Code, w.Body.String())
	}
	// The patient's plan must now be archived (cascaded).
	w = do(t, r, "GET", "/api/plans/"+itoa(plan2.ID), "")
	json.Unmarshal(w.Body.Bytes(), &plan2)
	if plan2.Status != domain.StatusArchived {
		t.Fatalf("cascaded plan status=%s want archived", plan2.Status)
	}
	w = do(t, r, "POST", "/api/tasks/"+itoa(task.ID)+"/complete",
		`{"result":"ok","contact_method":"phone","version":`+itoaI(task.Version)+`}`)
	if w.Code != 409 {
		t.Fatalf("complete archived-patient task: got %d, want 409: %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/tasks?owner_id=dr2&status=pending", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 0 {
		t.Fatalf("archived-patient pending tasks still queryable: total=%d", pg.Total)
	}
}

// Issue: after modifying a plan's owner/tags (no schedule change), existing
// pending tasks must adopt the new owner and tags; the response must carry the
// correct status, patient_id and audit fields.
func TestPlanUpdatePropagatesOwnerAndTags(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)

	// PATCH changes owner and tags, omits patient_id, keeps the schedule.
	patch := `{"name":"Weekly","interval_days":7,"start_date":"2026-06-16","end_date":"2026-07-07",` +
		`"owner_id":"dr2","tags":["bp"],"version":` + itoaI(plan.Version) + `}`
	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), patch)
	if w.Code != 200 {
		t.Fatalf("update plan: %d %s", w.Code, w.Body.String())
	}
	var upd domain.Plan
	json.Unmarshal(w.Body.Bytes(), &upd)
	// Response correctness: status, patient_id and created info must be present.
	if upd.Status != domain.StatusActive {
		t.Errorf("status=%s want active", upd.Status)
	}
	if upd.PatientID != pid {
		t.Errorf("patient_id=%d want %d (should be preserved)", upd.PatientID, pid)
	}
	if upd.CreatedBy != "tester" {
		t.Errorf("created_by=%q want tester", upd.CreatedBy)
	}
	if upd.CreatedAt.IsZero() {
		t.Errorf("created_at is zero (should be preserved)")
	}

	// Pending tasks now carry the new owner and tag; old owner matches none.
	var pg domain.Page
	w = do(t, r, "GET", "/api/tasks?owner_id=dr2&tags=bp", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 4 {
		t.Errorf("expected 4 tasks with dr2+bp, got %d", pg.Total)
	}
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 0 {
		t.Errorf("expected 0 tasks still owned by dr1, got %d", pg.Total)
	}
}

// Issue: a schedule change (interval/dates) must regenerate pending tasks with
// the new planned dates.
func TestPlanUpdateRegeneratesSchedule(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)

	// Tighten the schedule: 3-day interval over 2026-06-16..2026-06-22 => 3 tasks.
	patch := `{"name":"Weekly","interval_days":3,"start_date":"2026-06-16","end_date":"2026-06-22",` +
		`"owner_id":"dr1","tags":["cardio"],"version":` + itoaI(plan.Version) + `}`
	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), patch)
	if w.Code != 200 {
		t.Fatalf("update plan: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 3 {
		t.Fatalf("expected 3 regenerated tasks, got %d", pg.Total)
	}
	want := map[string]bool{"2026-06-16": true, "2026-06-19": true, "2026-06-22": true}
	for _, raw := range pg.Data.([]any) {
		b, _ := json.Marshal(raw)
		var tk domain.Task
		json.Unmarshal(b, &tk)
		d := tk.PlannedDate.Format("2006-01-02")
		if !want[d] {
			t.Errorf("unexpected planned date %s", d)
		}
		delete(want, d)
	}
	if len(want) != 0 {
		t.Errorf("missing planned dates: %v", want)
	}
}

// Issue: the alerts list `to=YYYY-MM-DD` filter missed alerts created after
// midnight on the end date; it must now span through the end of that day.
func TestAlertListToInclusiveOfDay(t *testing.T) {
	h, _, pid, _ := setupAlertScenario(t)
	r := h.Router()
	today := time.Now().Format("2006-01-02")
	w := do(t, r, "GET", "/api/alerts?patient_id="+itoa(pid)+"&to="+today, "")
	if w.Code != 200 {
		t.Fatalf("list alerts: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 alert created within to=%s, got %d (end-date boundary bug)", today, pg.Total)
	}
}

// Issue: task tag filtering is a combined (AND) filter, not "match any".
func TestTaskMultiTagFilterRequiresAll(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	// Three single-task plans with distinct tag sets.
	for _, c := range []struct {
		start string
		tags  string
	}{
		{"2026-06-16", `"tags":["a"]`},
		{"2026-06-17", `"tags":["a","b"]`},
		{"2026-06-18", `"tags":["b"]`},
	} {
		body := `{"patient_id":` + itoa(pid) + `,"name":"p","interval_days":1,` +
			`"start_date":"` + c.start + `","end_date":"` + c.start + `","owner_id":"dr1",` + c.tags + `}`
		w := do(t, r, "POST", "/api/plans", body)
		if w.Code != 201 {
			t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
		}
	}
	// tags=a,b must match only the task carrying both.
	w := do(t, r, "GET", "/api/tasks?owner_id=dr1&tags=a,b", "")
	if w.Code != 200 {
		t.Fatalf("list tasks: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 task matching both tags (AND), got %d", pg.Total)
	}
	// tags=a alone matches the two tasks carrying "a".
	w = do(t, r, "GET", "/api/tasks?owner_id=dr1&tags=a", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 2 {
		t.Fatalf("expected 2 tasks matching tag a, got %d", pg.Total)
	}
}

// Issue: the patient list and plan list must include tag data (verified against
// the in-memory store; the PostgreSQL variant is covered by integration tests).
func TestListReturnsTags(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r) // created with tags=["diabetes"]
	w := do(t, r, "GET", "/api/patients", "")
	if w.Code != 200 {
		t.Fatalf("list patients: %d %s", w.Code, w.Body.String())
	}
	var pg domain.Page
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 patient, got %d", pg.Total)
	}
	b, _ := json.Marshal(pg.Data.([]any)[0])
	var p domain.Patient
	json.Unmarshal(b, &p)
	if len(p.Tags) != 1 || p.Tags[0] != "diabetes" {
		t.Errorf("patient list tags=%v want [diabetes]", p.Tags)
	}

	// Plan list similarly carries tags derived from its tasks.
	body := `{"patient_id":` + itoa(pid) + `,"name":"p","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w = do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	w = do(t, r, "GET", "/api/plans", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 1 {
		t.Fatalf("expected 1 plan, got %d", pg.Total)
	}
	b, _ = json.Marshal(pg.Data.([]any)[0])
	var pl domain.Plan
	json.Unmarshal(b, &pl)
	if len(pl.Tags) != 1 || pl.Tags[0] != "cardio" {
		t.Errorf("plan list tags=%v want [cardio]", pl.Tags)
	}
}

// Issue: a plan PATCH omitting start_date/end_date must keep the current
// schedule (no garbage regeneration), and updating an archived plan is rejected.
func TestPlanUpdateEdgeCases(t *testing.T) {
	h, _ := newAPI(t)
	r := h.Router()
	pid := createPatient(t, r)
	body := `{"patient_id":` + itoa(pid) + `,"name":"Weekly","interval_days":7,` +
		`"start_date":"2026-06-16","end_date":"2026-07-07","owner_id":"dr1","tags":["cardio"]}`
	w := do(t, r, "POST", "/api/plans", body)
	if w.Code != 201 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body.String())
	}
	var plan domain.Plan
	json.Unmarshal(w.Body.Bytes(), &plan)

	// PATCH that omits start_date/end_date but changes owner: dates must be
	// preserved and tasks regenerated with the existing schedule + new owner.
	patch := `{"name":"Weekly","interval_days":7,"owner_id":"dr2","tags":["cardio"],` +
		`"version":` + itoaI(plan.Version) + `}`
	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), patch)
	if w.Code != 200 {
		t.Fatalf("update plan (omitted dates): %d %s", w.Code, w.Body.String())
	}
	var upd domain.Plan
	json.Unmarshal(w.Body.Bytes(), &upd)
	if upd.StartDate.Format("2006-01-02") != "2026-06-16" || upd.EndDate.Format("2006-01-02") != "2026-07-07" {
		t.Errorf("dates changed: start=%s end=%s", upd.StartDate.Format("2006-01-02"), upd.EndDate.Format("2006-01-02"))
	}
	var pg domain.Page
	w = do(t, r, "GET", "/api/tasks?owner_id=dr2", "")
	json.Unmarshal(w.Body.Bytes(), &pg)
	if pg.Total != 4 {
		t.Errorf("expected 4 tasks regenerated with new owner, got %d", pg.Total)
	}

	// Updating an archived plan must be rejected.
	w = do(t, r, "GET", "/api/plans/"+itoa(plan.ID), "")
	json.Unmarshal(w.Body.Bytes(), &plan)
	w = do(t, r, "POST", "/api/plans/"+itoa(plan.ID)+"/archive?version="+itoaI(plan.Version), "")
	if w.Code != 200 {
		t.Fatalf("archive plan: %d %s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &plan) // still old version; fetch fresh
	w = do(t, r, "GET", "/api/plans/"+itoa(plan.ID), "")
	json.Unmarshal(w.Body.Bytes(), &plan)
	patch = `{"name":"Weekly","interval_days":7,"start_date":"2026-06-16","end_date":"2026-07-07",` +
		`"owner_id":"dr2","tags":["cardio"],"version":` + itoaI(plan.Version) + `}`
	w = do(t, r, "PATCH", "/api/plans/"+itoa(plan.ID), patch)
	if w.Code != 409 {
		t.Fatalf("update archived plan: got %d, want 409: %s", w.Code, w.Body.String())
	}
}
