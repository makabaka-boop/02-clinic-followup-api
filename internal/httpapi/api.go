// Package httpapi wires the service into HTTP handlers with a unified JSON
// error envelope, pagination and the X-Operator header for audit fields.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"clinic-followup-api/internal/domain"
	"clinic-followup-api/internal/errs"
	"clinic-followup-api/internal/service"
)

type Handler struct {
	svc *service.Service
}

func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.health)
	mux.HandleFunc("GET /readyz", h.ready)
	mux.HandleFunc("GET /api/patients", h.listPatients)
	mux.HandleFunc("POST /api/patients", h.createPatient)
	mux.HandleFunc("GET /api/patients/{id}", h.getPatient)
	mux.HandleFunc("PATCH /api/patients/{id}", h.updatePatient)
	mux.HandleFunc("POST /api/patients/{id}/archive", h.archivePatient)
	mux.HandleFunc("GET /api/plans", h.listPlans)
	mux.HandleFunc("POST /api/plans", h.createPlan)
	mux.HandleFunc("GET /api/plans/{id}", h.getPlan)
	mux.HandleFunc("PATCH /api/plans/{id}", h.updatePlan)
	mux.HandleFunc("POST /api/plans/{id}/archive", h.archivePlan)
	mux.HandleFunc("GET /api/tasks", h.listTasks)
	mux.HandleFunc("GET /api/tasks/{id}", h.getTask)
	mux.HandleFunc("POST /api/tasks/{id}/complete", h.completeTask)
	mux.HandleFunc("GET /api/tasks/{id}/records", h.listRecords)
	mux.HandleFunc("POST /api/tasks/batch-overdue", h.batchOverdue)
	mux.HandleFunc("GET /api/tags", h.listTags)
	mux.HandleFunc("GET /api/stats", h.stats)

	mux.HandleFunc("GET /api/metric-rules", h.listMetricRules)
	mux.HandleFunc("POST /api/metric-rules", h.createMetricRule)
	mux.HandleFunc("GET /api/metric-rules/{id}", h.getMetricRule)
	mux.HandleFunc("PATCH /api/metric-rules/{id}", h.updateMetricRule)

	mux.HandleFunc("GET /api/alerts", h.listAlerts)
	mux.HandleFunc("GET /api/alerts/{id}", h.getAlert)
	mux.HandleFunc("GET /api/alerts/{id}/logs", h.listAlertLogs)
	mux.HandleFunc("POST /api/alerts/{id}/acknowledge", h.acknowledgeAlert)
	mux.HandleFunc("POST /api/alerts/{id}/resolve", h.resolveAlert)

	mux.HandleFunc("GET /api/risk-stats", h.riskStats)
	return logMiddleware(recoverMiddleware(mux))
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"status": "ok"})
}

func (h *Handler) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.svc.Store().Ping(ctx); err != nil {
		writeJSON(w, 503, map[string]any{"status": "unavailable", "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "ready"})
}

type patientReq struct {
	Name      string   `json:"name"`
	Phone     string   `json:"phone"`
	Gender    string   `json:"gender"`
	BirthDate string   `json:"birth_date"`
	Notes     string   `json:"notes"`
	Status    string   `json:"status"`
	Tags      []string `json:"tags"`
	Version   int      `json:"version"`
}

type patientPatchReq struct {
	Name      *string   `json:"name"`
	Phone     *string   `json:"phone"`
	Gender    *string   `json:"gender"`
	BirthDate *string   `json:"birth_date"`
	Notes     *string   `json:"notes"`
	Status    *string   `json:"status"`
	Tags      *[]string `json:"tags"`
	Version   *int      `json:"version"`
}

func (h *Handler) createPatient(w http.ResponseWriter, r *http.Request) {
	var req patientReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	bd, err := parseDate(req.BirthDate)
	if err != nil {
		writeErr(w, err)
		return
	}
	p := &domain.Patient{
		Name: req.Name, Phone: req.Phone, Gender: req.Gender, BirthDate: ptrTime(bd),
		Notes: req.Notes, Tags: req.Tags, CreatedBy: operator(r), UpdatedBy: operator(r),
	}
	if err := h.svc.CreatePatient(r.Context(), p); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, p)
}

func (h *Handler) getPatient(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	p, err := h.svc.Store().GetPatient(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	rs, err := h.svc.PatientRiskSummary(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, patientDetail{Patient: p, RiskSummary: rs})
}

// patientDetail embeds the patient and attaches the current risk summary.
type patientDetail struct {
	*domain.Patient
	RiskSummary *domain.RiskSummary `json:"risk_summary"`
}

func (h *Handler) updatePatient(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req patientPatchReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if req.Version == nil {
		writeErr(w, errs.Invalid("version is required"))
		return
	}
	p, err := h.svc.Store().GetPatient(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if req.Name != nil {
		p.Name = *req.Name
	}
	if req.Phone != nil {
		p.Phone = *req.Phone
	}
	if req.Gender != nil {
		p.Gender = *req.Gender
	}
	if req.BirthDate != nil {
		bd, err := parseDate(*req.BirthDate)
		if err != nil {
			writeErr(w, err)
			return
		}
		p.BirthDate = ptrTime(bd)
	}
	if req.Notes != nil {
		p.Notes = *req.Notes
	}
	if req.Status != nil {
		p.Status = *req.Status
	}
	if req.Tags != nil {
		p.Tags = *req.Tags
	}
	p.Version = *req.Version
	p.UpdatedBy = operator(r)
	if err := h.svc.UpdatePatient(r.Context(), p); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

func (h *Handler) archivePatient(w http.ResponseWriter, r *http.Request) {
	h.archive(w, r, "patient")
}

func (h *Handler) archivePlan(w http.ResponseWriter, r *http.Request) {
	h.archive(w, r, "plan")
}

func (h *Handler) archive(w http.ResponseWriter, r *http.Request, kind string) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	ver := atoiDefault(r.URL.Query().Get("version"), -1)
	if ver < 0 {
		writeErr(w, errs.Invalid("version query parameter is required"))
		return
	}
	op := operator(r)
	var aerr error
	if kind == "patient" {
		aerr = h.svc.Store().ArchivePatient(r.Context(), id, ver, op)
	} else {
		aerr = h.svc.Store().ArchivePlan(r.Context(), id, ver, op)
	}
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "status": domain.StatusArchived})
}

func (h *Handler) listPatients(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, perPage := pagination(r)
	f := domain.PatientFilter{
		Q: q.Get("q"), Status: q.Get("status"), Tag: q.Get("tag"),
		Page: page, PerPage: perPage,
	}
	items, total, err := h.svc.Store().ListPatients(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: total, Page: page, PerPage: perPage})
}

type planReq struct {
	PatientID    int64    `json:"patient_id"`
	Name         string   `json:"name"`
	IntervalDays int      `json:"interval_days"`
	StartDate    string   `json:"start_date"`
	EndDate      string   `json:"end_date"`
	OwnerID      string   `json:"owner_id"`
	Notes        string   `json:"notes"`
	Tags         []string `json:"tags"`
	Version      int      `json:"version"`
}

type planPatchReq struct {
	PatientID    *int64    `json:"patient_id"`
	Name         *string   `json:"name"`
	IntervalDays *int      `json:"interval_days"`
	StartDate    *string   `json:"start_date"`
	EndDate      *string   `json:"end_date"`
	OwnerID      *string   `json:"owner_id"`
	Notes        *string   `json:"notes"`
	Tags         *[]string `json:"tags"`
	Version      *int      `json:"version"`
}

func (h *Handler) createPlan(w http.ResponseWriter, r *http.Request) {
	var req planReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	plan, err := buildPlan(&req)
	if err != nil {
		writeErr(w, err)
		return
	}
	plan.CreatedBy = operator(r)
	plan.UpdatedBy = operator(r)
	if err := h.svc.CreatePlan(r.Context(), plan); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, plan)
}

func (h *Handler) getPlan(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	p, err := h.svc.Store().GetPlan(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

func (h *Handler) updatePlan(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req planPatchReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if req.Version == nil {
		writeErr(w, errs.Invalid("version is required"))
		return
	}
	plan, err := h.svc.Store().GetPlan(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if req.PatientID != nil && *req.PatientID != plan.PatientID {
		writeErr(w, errs.Validation("patient_id cannot be changed"))
		return
	}
	if req.Name != nil {
		plan.Name = *req.Name
	}
	if req.IntervalDays != nil {
		plan.IntervalDays = *req.IntervalDays
	}
	if req.StartDate != nil {
		plan.StartDate, err = parseDate(*req.StartDate)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	if req.EndDate != nil {
		plan.EndDate, err = parseDate(*req.EndDate)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	if req.OwnerID != nil {
		plan.OwnerID = *req.OwnerID
	}
	if req.Notes != nil {
		plan.Notes = *req.Notes
	}
	if req.Tags != nil {
		plan.Tags = *req.Tags
	}
	plan.Version = *req.Version
	plan.UpdatedBy = operator(r)
	if err := h.svc.UpdatePlan(r.Context(), plan); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, plan)
}

func (h *Handler) listPlans(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, perPage := pagination(r)
	f := domain.PlanFilter{
		PatientID: int64(atoiDefault(q.Get("patient_id"), 0)),
		OwnerID:   q.Get("owner_id"), Status: q.Get("status"),
		Page: page, PerPage: perPage,
	}
	items, total, err := h.svc.Store().ListPlans(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: total, Page: page, PerPage: perPage})
}

func buildPlan(req *planReq) (*domain.Plan, error) {
	start, err := parseDate(req.StartDate)
	if err != nil {
		return nil, err
	}
	end, err := parseDate(req.EndDate)
	if err != nil {
		return nil, err
	}
	return &domain.Plan{
		PatientID: req.PatientID, Name: req.Name, IntervalDays: req.IntervalDays,
		StartDate: start, EndDate: end, OwnerID: req.OwnerID, Notes: req.Notes,
		Tags: req.Tags, Version: req.Version,
	}, nil
}

func (h *Handler) getTask(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	t, err := h.svc.Store().GetTask(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, t)
}

func (h *Handler) listTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, perPage := pagination(r)
	from, err := parseDate(q.Get("planned_from"))
	if err != nil {
		writeErr(w, err)
		return
	}
	to, err := parseDate(q.Get("planned_to"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := validateRange(from, to); err != nil {
		writeErr(w, err)
		return
	}
	f := domain.TaskFilter{
		OwnerID: q.Get("owner_id"), Status: q.Get("status"),
		PlannedFrom: from, PlannedTo: to,
		Tags: parseTags(q.Get("tags")), HasOpenAlert: q.Get("has_open_alert") == "true",
		Page: page, PerPage: perPage,
	}
	items, total, err := h.svc.Store().ListTasks(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: total, Page: page, PerPage: perPage})
}

type completeReq struct {
	Result         string               `json:"result"`
	ContactMethod  string               `json:"contact_method"`
	NextSuggestion string               `json:"next_suggestion"`
	Version        int                  `json:"version"`
	Metrics        []domain.MetricValue `json:"metrics,omitempty"`
}

func (h *Handler) completeTask(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req completeReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	rec := &domain.Record{
		Result: req.Result, ContactMethod: req.ContactMethod,
		NextSuggestion: req.NextSuggestion, CreatedBy: operator(r),
	}
	if err := h.svc.CompleteTask(r.Context(), id, req.Version, rec, req.Metrics); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, rec)
}

func (h *Handler) listRecords(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	items, err := h.svc.Store().ListRecords(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: len(items), Page: 1, PerPage: len(items)})
}

func (h *Handler) batchOverdue(w http.ResponseWriter, r *http.Request) {
	n, err := h.svc.BatchMarkOverdue(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"marked_overdue": n})
}

func (h *Handler) listTags(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.Store().ListTags(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: len(items), Page: 1, PerPage: len(items)})
}

func (h *Handler) stats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := parseDate(q.Get("from"))
	if err != nil {
		writeErr(w, err)
		return
	}
	to, err := parseDate(q.Get("to"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if from.IsZero() || to.IsZero() {
		writeErr(w, errs.Invalid("from and to query parameters are required (YYYY-MM-DD)"))
		return
	}
	if err := validateRange(from, to); err != nil {
		writeErr(w, err)
		return
	}
	st, err := h.svc.Store().Stats(r.Context(), from, to)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, st)
}

// --- metric rules -------------------------------------------------------

type metricRuleReq struct {
	Metric          string   `json:"metric"`
	Name            string   `json:"name"`
	Unit            string   `json:"unit"`
	LowThreshold    *float64 `json:"low_threshold"`
	MediumThreshold *float64 `json:"medium_threshold"`
	HighThreshold   *float64 `json:"high_threshold"`
	Enabled         *bool    `json:"enabled"`
	Version         int      `json:"version"`
}

func (h *Handler) createMetricRule(w http.ResponseWriter, r *http.Request) {
	var req metricRuleReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	rule := &domain.MetricRule{
		Metric: req.Metric, Name: req.Name, Unit: req.Unit,
		LowThreshold: req.LowThreshold, MediumThreshold: req.MediumThreshold, HighThreshold: req.HighThreshold,
		Enabled: true, CreatedBy: operator(r), UpdatedBy: operator(r),
	}
	if req.Enabled != nil {
		rule.Enabled = *req.Enabled
	}
	if err := h.svc.CreateMetricRule(r.Context(), rule); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 201, rule)
}

func (h *Handler) getMetricRule(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rule, err := h.svc.Store().GetMetricRule(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, rule)
}

func (h *Handler) updateMetricRule(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req metricRuleReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	cur, err := h.svc.Store().GetMetricRule(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	rule := &domain.MetricRule{
		ID: id, Metric: req.Metric, Name: req.Name, Unit: req.Unit,
		LowThreshold: req.LowThreshold, MediumThreshold: req.MediumThreshold, HighThreshold: req.HighThreshold,
		Enabled: cur.Enabled, Version: req.Version, UpdatedBy: operator(r),
	}
	if req.Enabled != nil {
		rule.Enabled = *req.Enabled
	}
	if err := h.svc.UpdateMetricRule(r.Context(), rule); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, rule)
}

func (h *Handler) listMetricRules(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, perPage := pagination(r)
	f := domain.MetricRuleFilter{
		Metric: q.Get("metric"), Enabled: q.Get("enabled"),
		Page: page, PerPage: perPage,
	}
	items, total, err := h.svc.Store().ListMetricRules(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: total, Page: page, PerPage: perPage})
}

// --- alerts & risk ------------------------------------------------------

func (h *Handler) listAlerts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, perPage := pagination(r)
	from, err := parseDate(q.Get("from"))
	if err != nil {
		writeErr(w, err)
		return
	}
	to, err := parseDate(q.Get("to"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := validateRange(from, to); err != nil {
		writeErr(w, err)
		return
	}
	if !to.IsZero() {
		to = endOfDay(to)
	}
	f := domain.AlertFilter{
		PatientID: int64(atoiDefault(q.Get("patient_id"), 0)),
		TaskID:    int64(atoiDefault(q.Get("task_id"), 0)),
		Level:     q.Get("level"), Status: q.Get("status"),
		From: from, To: to, Page: page, PerPage: perPage,
	}
	items, total, err := h.svc.Store().ListAlerts(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: total, Page: page, PerPage: perPage})
}

func (h *Handler) getAlert(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	a, err := h.svc.Store().GetAlert(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, a)
}

func (h *Handler) listAlertLogs(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	items, err := h.svc.Store().ListAlertLogs(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, domain.Page{Data: items, Total: len(items), Page: 1, PerPage: len(items)})
}

type alertActionReq struct {
	Version int    `json:"version"`
	Note    string `json:"note"`
}

func (h *Handler) acknowledgeAlert(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req alertActionReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.svc.AcknowledgeAlert(r.Context(), id, req.Version, operator(r), req.Note); err != nil {
		writeErr(w, err)
		return
	}
	a, err := h.svc.Store().GetAlert(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, a)
}

func (h *Handler) resolveAlert(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req alertActionReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.svc.ResolveAlert(r.Context(), id, req.Version, operator(r), req.Note); err != nil {
		writeErr(w, err)
		return
	}
	a, err := h.svc.Store().GetAlert(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, a)
}

func (h *Handler) riskStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, err := parseDate(q.Get("from"))
	if err != nil {
		writeErr(w, err)
		return
	}
	to, err := parseDate(q.Get("to"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := validateRange(from, to); err != nil {
		writeErr(w, err)
		return
	}
	if !to.IsZero() {
		to = endOfDay(to)
	}
	f := domain.RiskStatsFilter{
		PatientID: int64(atoiDefault(q.Get("patient_id"), 0)),
		From:      from, To: to,
	}
	st, err := h.svc.RiskStats(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func decode(r *http.Request, v any) error {
	if r.Body == nil {
		return errs.Invalid("request body is required")
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errs.Invalid("invalid JSON body: %v", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return errs.Invalid("invalid JSON body: multiple JSON values are not allowed")
		}
		return errs.Invalid("invalid JSON body: %v", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	if ae, ok := errs.As(err); ok {
		writeJSON(w, ae.Status, map[string]any{"error": ae})
		return
	}
	log.Printf("unhandled error: %v", err)
	writeJSON(w, 500, map[string]any{"error": map[string]any{"code": errs.CodeInternal, "message": "internal server error"}})
}

func parseID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errs.Invalid("invalid id")
	}
	return id, nil
}

func operator(r *http.Request) string {
	if op := r.Header.Get("X-Operator"); op != "" {
		return op
	}
	return "system"
}

func pagination(r *http.Request) (int, int) {
	page, perPage := atoiDefault(r.URL.Query().Get("page"), 1), atoiDefault(r.URL.Query().Get("per_page"), domain.DefaultPerPage)
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = domain.DefaultPerPage
	}
	if perPage > domain.MaxPerPage {
		perPage = domain.MaxPerPage
	}
	return page, perPage
}

func parseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02T15:04:05Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errs.Invalid("invalid date %q (use YYYY-MM-DD)", s)
}

func validateRange(from, to time.Time) error {
	if !from.IsZero() && !to.IsZero() && from.After(to) {
		return errs.Invalid("from must not be later than to")
	}
	return nil
}

func endOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location()).Add(-time.Nanosecond)
}

func parseTags(s string) []string {
	var tags []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}

func atoiDefault(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func ptrTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(ww, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, ww.status, time.Since(start))
	})
}

func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic: %v", rec)
				writeJSON(w, 500, map[string]any{"error": map[string]any{"code": errs.CodeInternal, "message": "internal server error"}})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
