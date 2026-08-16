// Package api exposes the microgrid duty-officer operations over HTTP.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/worker"
)

// Handler wires HTTP requests to the DutyOfficer.
type Handler struct {
	duty  *app.DutyOfficer
	sweep *worker.CompartmentSweep
}

// NewHandler creates a handler bound to the given duty officer.
//
// The compartment sweep judges against the same thresholds the officer does, so it is
// built from the officer's own resolved configuration rather than being handed a second
// copy that could drift.
func NewHandler(duty *app.DutyOfficer) *Handler {
	cfg := duty.Config()
	return &Handler{
		duty: duty,
		sweep: worker.NewCompartmentSweep(duty, worker.Limits{
			SOCThreshold:   cfg.SOCThreshold,
			TempThresholdC: cfg.TempThresholdC,
		}),
	}
}

// Routes returns the configured ServeMux (Go 1.22+ method+path patterns).
func (h *Handler) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.HandleFunc("GET /api/state", h.getState)

	mux.HandleFunc("POST /api/grid/blackout", h.postBlackout)
	mux.HandleFunc("POST /api/grid/blackstart", h.postBlackStart)
	mux.HandleFunc("POST /api/grid/blackstart/complete", h.postCompleteBlackStart)
	mux.HandleFunc("POST /api/grid/blackstart/fail", h.postFailBlackStart)
	mux.HandleFunc("POST /api/grid/restore", h.postRestore)

	mux.HandleFunc("POST /api/grid/sync/apply", h.postSyncApply)
	mux.HandleFunc("POST /api/grid/sync/approve", h.postSyncApprove)
	mux.HandleFunc("POST /api/grid/sync/conditions", h.postSyncConditions)
	mux.HandleFunc("POST /api/grid/sync", h.postSync)

	mux.HandleFunc("POST /api/batteries/{id}/temperature", h.postTemperature)
	mux.HandleFunc("POST /api/batteries/{id}/work", h.postWork)
	mux.HandleFunc("POST /api/batteries/{id}/discharge", h.postDischarge)
	mux.HandleFunc("POST /api/batteries/{id}/lockout", h.postLockout)
	mux.HandleFunc("POST /api/batteries/{id}/release", h.postRelease)
	mux.HandleFunc("POST /api/batteries/{id}/recharge", h.postRecharge)

	mux.HandleFunc("POST /api/workorders/{id}/dispatch", h.postDispatchOrder)
	mux.HandleFunc("POST /api/workorders/{id}/close", h.postCloseOrder)

	mux.HandleFunc("POST /api/recovery/diesel", h.postDiesel)
	mux.HandleFunc("POST /api/recovery/retry", h.postRetry)

	mux.HandleFunc("POST /api/workorders/escalate", h.postEscalateOrders)

	mux.HandleFunc("GET /api/alarms", h.getAlarms)
	mux.HandleFunc("GET /api/workorders", h.getWorkOrders)
	mux.HandleFunc("GET /api/reports", h.getReports)
	mux.HandleFunc("GET /api/sweep", h.getSweep)
	return mux
}

func (h *Handler) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) getState(w http.ResponseWriter, r *http.Request) {
	st, err := h.duty.State(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeSnapshotJSON(w, http.StatusOK, st)
}

func (h *Handler) postBlackout(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.ReportBlackout(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "blackout_reported"})
}

type blackStartReq struct {
	RequestID string `json:"request_id"`
}

func (h *Handler) postBlackStart(w http.ResponseWriter, r *http.Request) {
	var req blackStartReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if req.RequestID == "" {
		req.RequestID = "auto"
	}
	if err := h.duty.BlackStart(r.Context(), req.RequestID, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	// The forming deadline is watched in the background; the response goes out now.
	h.watchBlackStart(r)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "black_starting"})
}

func (h *Handler) postCompleteBlackStart(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.CompleteBlackStart(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "islanded"})
}

type failReq struct {
	Reason string `json:"reason"`
}

func (h *Handler) postFailBlackStart(w http.ResponseWriter, r *http.Request) {
	var req failReq
	_ = decode(r, &req)
	if req.Reason == "" {
		req.Reason = "manual"
	}
	if err := h.duty.FailBlackStart(r.Context(), req.Reason, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "recovery"})
}

func (h *Handler) postRestore(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.ReportGridRestored(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored"})
}

func (h *Handler) postSyncApply(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.ApplyGridConnection(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "syncing"})
}

func (h *Handler) postSyncApprove(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.ApproveDispatch(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "approved"})
}

type syncReq struct {
	VoltageMatched   bool `json:"voltage_matched"`
	FrequencyMatched bool `json:"frequency_matched"`
	PhaseMatched     bool `json:"phase_matched"`
}

func (h *Handler) postSyncConditions(w http.ResponseWriter, r *http.Request) {
	var req syncReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	cond := domain.SyncConditions{VoltageMatched: req.VoltageMatched, FrequencyMatched: req.FrequencyMatched, PhaseMatched: req.PhaseMatched}
	if err := h.duty.ReportSyncConditions(r.Context(), cond, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": cond.OK()})
}

func (h *Handler) postSync(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.Synchronize(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "grid_connected"})
}

func (h *Handler) postTemperature(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		TempC float64 `json:"temp_c"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.duty.ReportTemperature(r.Context(), id, req.TempC, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"compartment_id": id, "temp_c": req.TempC})
}

type workReq struct {
	Type    string `json:"type"`
	Workers int    `json:"workers"`
	Holder  string `json:"holder"`
}

func (h *Handler) postWork(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req workReq
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	ticket := &domain.WorkTicket{
		CompartmentID: id,
		Type:          domain.TicketType(req.Type),
		Workers:       req.Workers,
		Holder:        req.Holder,
	}
	if err := h.duty.RequestWork(r.Context(), ticket, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ticket)
}

func (h *Handler) postDischarge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.duty.CompleteDischarge(r.Context(), id, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "discharged"})
}

func (h *Handler) postLockout(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.duty.Lockout(r.Context(), id, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "locked_out"})
}

func (h *Handler) postRelease(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.duty.ReleaseWork(r.Context(), id, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "idle"})
}

func (h *Handler) postRecharge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		SOC string `json:"soc"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	soc, err := strconv.ParseFloat(req.SOC, 64)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := h.duty.SetSOC(r.Context(), id, soc, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"compartment_id": id, "soc": soc})
}

func (h *Handler) postDispatchOrder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.duty.DispatchWorkOrder(r.Context(), id, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "dispatched"})
}

func (h *Handler) postCloseOrder(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.duty.CloseWorkOrder(r.Context(), id, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "closed"})
}

func (h *Handler) postDiesel(w http.ResponseWriter, r *http.Request) {
	var req failReq
	_ = decode(r, &req)
	if req.Reason == "" {
		req.Reason = "manual"
	}
	if err := h.duty.FailoverToDiesel(r.Context(), req.Reason, time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "diesel_online"})
}

func (h *Handler) postRetry(w http.ResponseWriter, r *http.Request) {
	if err := h.duty.RetryAfterRecovery(r.Context(), time.Now()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "retrying"})
}

func (h *Handler) postEscalateOrders(w http.ResponseWriter, r *http.Request) {
	n, err := h.duty.EscalateOverdueOrders(r.Context(), time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"escalated": n})
}

func (h *Handler) getAlarms(w http.ResponseWriter, r *http.Request) {
	st, err := h.duty.State(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeSnapshotJSON(w, http.StatusOK, st.Alarms)
}

func (h *Handler) getWorkOrders(w http.ResponseWriter, r *http.Request) {
	st, err := h.duty.State(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeSnapshotJSON(w, http.StatusOK, st.WorkOrders)
}

func (h *Handler) getReports(w http.ResponseWriter, r *http.Request) {
	st, err := h.duty.State(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeSnapshotJSON(w, http.StatusOK, st.Reports)
}

func (h *Handler) getSweep(w http.ResponseWriter, r *http.Request) {
	verdicts, err := h.sweep.Run(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeSnapshotJSON(w, http.StatusOK, map[string]any{
		"compartments": verdicts,
		"unhealthy":    worker.Unhealthy(verdicts),
	})
}

// ---- helpers ----

func decode(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	writeJSON(w, statusFor(err), map[string]string{"error": err.Error()})
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, app.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, app.ErrNotApplicable),
		errors.Is(err, domain.ErrInvalidTransition),
		errors.Is(err, domain.ErrInvalidBatteryState),
		errors.Is(err, domain.ErrMaintenanceForbidden),
		errors.Is(err, domain.ErrMaintenanceNeedsTwo),
		errors.Is(err, domain.ErrMustDischargeFirst),
		errors.Is(err, domain.ErrLowerPriority),
		errors.Is(err, domain.ErrCompartmentBusy):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}
