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
