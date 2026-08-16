package worker

import (
	"context"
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

func TestTemperatureMonitorScanOnce(t *testing.T) {
	d := newDuty(t)
	ctx := context.Background()
	now := time.Now()

	sampler := func() map[string]float64 {
		return map[string]float64{"batt-1": 50.0, "batt-2": 30.0}
	}
	m := NewTemperatureMonitor(d, 0, sampler)
	m.ScanOnce(ctx, now)

	st, _ := d.State(ctx)
	if len(st.Alarms) != 1 {
		t.Fatalf("want 1 alarm for batt-1, got %d", len(st.Alarms))
	}
	if st.Alarms[0].CompartmentID != "batt-1" {
		t.Fatalf("alarm should target batt-1, got %s", st.Alarms[0].CompartmentID)
	}
	// batt-2 below threshold: no alarm and not derated
	if st.Batteries[1].Derated {
		t.Fatal("batt-2 should not be derated at 30C")
	}
}

func TestRecoverySupervisorFailoverOnLowSoc(t *testing.T) {
	d := newDuty(t)
	ctx := context.Background()
	now := time.Now()

	if err := d.ReportBlackout(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSOC(ctx, "batt-1", 0.10, now); err != nil {
		t.Fatal(err)
	}

	s := NewRecoverySupervisor(d, 0)
	s.SuperviseOnce(ctx, now)

	st, _ := d.State(ctx)
	if st.Grid.Mode != domain.ModeRecovery {
		t.Fatalf("want recovery, got %s", st.Grid.Mode)
	}
	if !st.Diesel.Online {
		t.Fatal("diesel should be online after supervised SOC failover")
	}
}

func TestRecoverySupervisorTimeout(t *testing.T) {
	d := newDuty(t)
	ctx := context.Background()
	t0 := time.Now()
	if err := d.ReportBlackout(ctx, t0); err != nil {
		t.Fatal(err)
	}

	s := NewRecoverySupervisor(d, 0)
	// within deadline: no change
	s.SuperviseOnce(ctx, t0)
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeBlackStarting {
		t.Fatalf("want black_starting, got %s", st.Grid.Mode)
	}
	// past deadline: failover
	s.SuperviseOnce(ctx, t0.Add(16*time.Minute))
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeRecovery {
		t.Fatalf("want recovery after timeout, got %s", st.Grid.Mode)
	}
}

func TestRunHonorsCancellation(t *testing.T) {
	d := newDuty(t)
	// long interval so the only exit path is context cancellation
	m := NewTemperatureMonitor(d, time.Hour, func() map[string]float64 { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("monitor did not stop after context cancellation")
	}

	// supervisor too
	s := NewRecoverySupervisor(d, time.Hour)
	sctx, scancel := context.WithCancel(context.Background())
	sdone := make(chan struct{})
	go func() {
		s.Run(sctx)
		close(sdone)
	}()
	scancel()
	select {
	case <-sdone:
	case <-time.After(time.Second):
		t.Fatal("supervisor did not stop after context cancellation")
	}
}
