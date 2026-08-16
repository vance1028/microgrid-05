package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"microgrid-duty/config"
	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/store"
)

func newDuty(t *testing.T) *app.DutyOfficer {
	t.Helper()
	r, err := config.Default().Resolve()
	if err != nil {
		t.Fatal(err)
	}
	d := app.New(r, store.NewMemory())
	batteries := []domain.BatteryCompartment{
		{ID: "batt-1", SOC: 0.82, TempC: 34, State: domain.BatteryIdle, UpdatedAt: time.Now()},
		{ID: "batt-2", SOC: 0.76, TempC: 36, State: domain.BatteryIdle, UpdatedAt: time.Now()},
		{ID: "batt-3", SOC: 0.70, TempC: 33, State: domain.BatteryIdle, UpdatedAt: time.Now()},
	}
	loads := []domain.CriticalLoad{
		{ID: "load-hospital", Name: "医院", PowerKW: 200},
		{ID: "load-water", Name: "水厂", PowerKW: 80},
	}
	assets := []domain.Asset{
		{ID: "wind-1", Kind: domain.AssetWind, Online: true, PowerKW: 1500},
		{ID: "pv-1", Kind: domain.AssetPV, Online: true, PowerKW: 800},
	}
	if err := d.Bootstrap(context.Background(), batteries, loads, assets); err != nil {
		t.Fatal(err)
	}
	return d
}

func do(t *testing.T, mux *http.ServeMux, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != nil {
		buf, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(buf))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("want status %d, got %d body=%s", code, w.Code, w.Body.String())
	}
}

func TestAPIBlackStartAndSyncFlow(t *testing.T) {
	d := newDuty(t)
	mux := NewHandler(d).Routes()

	wantStatus(t, do(t, mux, "POST", "/api/grid/blackout", map[string]any{}), http.StatusAccepted)

	w := do(t, mux, "GET", "/api/state", nil)
	wantStatus(t, w, http.StatusOK)
	var st app.StatusView
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st.Grid.Mode != domain.ModeBlackStarting {
		t.Fatalf("want black_starting, got %s", st.Grid.Mode)
	}

	wantStatus(t, do(t, mux, "POST", "/api/grid/blackstart/complete", map[string]any{}), http.StatusOK)
	wantStatus(t, do(t, mux, "POST", "/api/grid/restore", map[string]any{}), http.StatusOK)
	wantStatus(t, do(t, mux, "POST", "/api/grid/sync/apply", map[string]any{}), http.StatusAccepted)
	wantStatus(t, do(t, mux, "POST", "/api/grid/sync/approve", map[string]any{}), http.StatusOK)
	wantStatus(t, do(t, mux, "POST", "/api/grid/sync/conditions", map[string]any{
		"voltage_matched": true, "frequency_matched": true, "phase_matched": true,
	}), http.StatusOK)
	wantStatus(t, do(t, mux, "POST", "/api/grid/sync", map[string]any{}), http.StatusOK)

	w = do(t, mux, "GET", "/api/state", nil)
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st.Grid.Mode != domain.ModeGridConnected {
		t.Fatalf("want grid_connected, got %s", st.Grid.Mode)
	}
}

func TestAPISyncWithoutApprovalRejected(t *testing.T) {
	d := newDuty(t)
	mux := NewHandler(d).Routes()
	wantStatus(t, do(t, mux, "POST", "/api/grid/blackout", map[string]any{}), http.StatusAccepted)
	wantStatus(t, do(t, mux, "POST", "/api/grid/blackstart/complete", map[string]any{}), http.StatusOK)
	wantStatus(t, do(t, mux, "POST", "/api/grid/restore", map[string]any{}), http.StatusOK)
	wantStatus(t, do(t, mux, "POST", "/api/grid/sync/apply", map[string]any{}), http.StatusAccepted)
	// sync without dispatch approval -> conflict
	wantStatus(t, do(t, mux, "POST", "/api/grid/sync", map[string]any{}), http.StatusConflict)
}

func TestAPIMaintenanceForbidden(t *testing.T) {
	d := newDuty(t)
	mux := NewHandler(d).Routes()
	wantStatus(t, do(t, mux, "POST", "/api/grid/blackout", map[string]any{}), http.StatusAccepted)
	// batt-2 is grid-active after black start -> maintenance forbidden
	wantStatus(t, do(t, mux, "POST", "/api/batteries/batt-2/work", map[string]any{
		"type": "maintenance", "workers": 2, "holder": "检修班",
	}), http.StatusConflict)
}

func TestAPITemperatureAlarm(t *testing.T) {
	d := newDuty(t)
	mux := NewHandler(d).Routes()
	wantStatus(t, do(t, mux, "POST", "/api/batteries/batt-1/temperature", map[string]any{
		"temp_c": 50.0,
	}), http.StatusOK)

	w := do(t, mux, "GET", "/api/alarms", nil)
	wantStatus(t, w, http.StatusOK)
	var alarms []domain.Alarm
	_ = json.Unmarshal(w.Body.Bytes(), &alarms)
	if len(alarms) != 1 {
		t.Fatalf("want 1 alarm, got %d", len(alarms))
	}
	if alarms[0].Kind != "over_temperature" {
		t.Fatalf("want over_temperature, got %s", alarms[0].Kind)
	}

	// a pending work order should exist and be dispatchable
	w = do(t, mux, "GET", "/api/workorders", nil)
	var orders []domain.WorkOrder
	_ = json.Unmarshal(w.Body.Bytes(), &orders)
	if len(orders) != 1 || orders[0].Status != domain.OrderPending {
		t.Fatalf("want 1 pending order, got %+v", orders)
	}
	wantStatus(t, do(t, mux, "POST", "/api/workorders/"+orders[0].ID+"/dispatch", map[string]any{}), http.StatusOK)
}

func TestAPIHealthz(t *testing.T) {
	d := newDuty(t)
	mux := NewHandler(d).Routes()
	w := do(t, mux, "GET", "/healthz", nil)
	wantStatus(t, w, http.StatusOK)
}
