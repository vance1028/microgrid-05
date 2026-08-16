package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"microgrid-duty/config"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/store"
)

func newOfficer(t *testing.T) *DutyOfficer {
	t.Helper()
	r, err := config.Default().Resolve()
	if err != nil {
		t.Fatal(err)
	}
	d := New(r, store.NewMemory())
	batteries := []domain.BatteryCompartment{
		{ID: "batt-1", SOC: 0.82, TempC: 34, State: domain.BatteryIdle, UpdatedAt: time.Now()},
		{ID: "batt-2", SOC: 0.76, TempC: 36, State: domain.BatteryIdle, UpdatedAt: time.Now()},
		{ID: "batt-3", SOC: 0.70, TempC: 33, State: domain.BatteryIdle, UpdatedAt: time.Now()},
	}
	loads := []domain.CriticalLoad{
		{ID: "load-hospital", Name: "额济纳旗医院", PowerKW: 200},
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

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func batteryState(t *testing.T, d *DutyOfficer, id string) domain.BatteryState {
	t.Helper()
	st, err := d.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range st.Batteries {
		if b.ID == id {
			return b.State
		}
	}
	t.Fatalf("battery %s not found", id)
	return ""
}

func TestBlackStartSuccess(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()

	must(t, d.ReportBlackout(ctx, now))
	st, _ := d.State(ctx)
	if st.Grid.Mode != domain.ModeBlackStarting {
		t.Fatalf("want black_starting, got %s", st.Grid.Mode)
	}
	if batteryState(t, d, "batt-1") != domain.BatteryBlackStart {
		t.Fatal("batt-1 should be in black_start")
	}

	must(t, d.CompleteBlackStart(ctx, now))
	st, _ = d.State(ctx)
	if st.Grid.Mode != domain.ModeIslanded {
		t.Fatalf("want islanded, got %s", st.Grid.Mode)
	}
}

func TestBlackStartIdempotent(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	must(t, d.ReportBlackout(ctx, now))
	// a second explicit black start must be a no-op, not an error
	must(t, d.BlackStart(ctx, "req-2", now))
	st, _ := d.State(ctx)
	if st.Grid.Mode != domain.ModeBlackStarting {
		t.Fatalf("want black_starting, got %s", st.Grid.Mode)
	}
}

func TestBlackStartNoStorageFailover(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	// drain all storage below threshold so no battery can black start
	for _, id := range []string{"batt-1", "batt-2", "batt-3"} {
		must(t, d.SetSOC(ctx, id, 0.10, now))
	}
	if err := d.ReportBlackout(ctx, now); err != nil {
		t.Fatalf("blackout should fail over, got %v", err)
	}
	st, _ := d.State(ctx)
	if st.Grid.Mode != domain.ModeRecovery {
		t.Fatalf("want recovery, got %s", st.Grid.Mode)
	}
	if !st.Diesel.Online {
		t.Fatal("diesel should be online to protect critical loads")
	}
}

func TestSynchronizeRequiresApproval(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	must(t, d.ReportBlackout(ctx, now))
	must(t, d.CompleteBlackStart(ctx, now))
	must(t, d.ReportGridRestored(ctx, now))
	must(t, d.ApplyGridConnection(ctx, now))
	// no dispatch approval yet
	if err := d.Synchronize(ctx, now); err == nil {
		t.Fatal("synchronize without approval should fail")
	}
}

func TestSynchronizeRequiresSyncConditions(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	must(t, d.ReportBlackout(ctx, now))
	must(t, d.CompleteBlackStart(ctx, now))
	must(t, d.ReportGridRestored(ctx, now))
	must(t, d.ApplyGridConnection(ctx, now))
	must(t, d.ApproveDispatch(ctx, now))
	// sync conditions not satisfied
	if err := d.Synchronize(ctx, now); err == nil {
		t.Fatal("synchronize without sync conditions should fail")
	}
}

func TestSynchronizeSuccess(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	must(t, d.ReportBlackout(ctx, now))
	must(t, d.CompleteBlackStart(ctx, now))
	must(t, d.ReportGridRestored(ctx, now))
	must(t, d.ApplyGridConnection(ctx, now))
	must(t, d.ApproveDispatch(ctx, now))
	must(t, d.ReportSyncConditions(ctx, domain.SyncConditions{VoltageMatched: true, FrequencyMatched: true, PhaseMatched: true}, now))
	must(t, d.Synchronize(ctx, now))

	st, _ := d.State(ctx)
	if st.Grid.Mode != domain.ModeGridConnected {
		t.Fatalf("want grid_connected, got %s", st.Grid.Mode)
	}
	if st.Diesel.Online {
		t.Fatal("diesel should be shut down after synchronization")
	}
	if batteryState(t, d, "batt-1") != domain.BatteryGridSupport {
		t.Fatal("batt-1 should be in grid_support after sync")
	}
}

func TestMaintenanceFlowAndForbidden(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()

	// full maintenance path: request(maintenance,2) -> discharge -> lockout -> release
	ticket := &domain.WorkTicket{CompartmentID: "batt-1", Type: domain.TicketMaintenance, Workers: 2, Holder: "检修班"}
	must(t, d.RequestWork(ctx, ticket, now))
	if batteryState(t, d, "batt-1") != domain.BatteryDischarging {
		t.Fatal("batt-1 should be discharging")
	}
	if err := d.Lockout(ctx, "batt-1", now); !errors.Is(err, domain.ErrMustDischargeFirst) {
		t.Fatalf("lockout before discharge should fail, got %v", err)
	}
	must(t, d.CompleteDischarge(ctx, "batt-1", now))
	must(t, d.Lockout(ctx, "batt-1", now))
	if batteryState(t, d, "batt-1") != domain.BatteryMaintenance {
		t.Fatal("batt-1 should be in maintenance after lockout")
	}
	must(t, d.ReleaseWork(ctx, "batt-1", now))
	if batteryState(t, d, "batt-1") != domain.BatteryIdle {
		t.Fatal("batt-1 should be idle after release")
	}

	// maintenance forbidden on a grid-active compartment
	must(t, d.ReportBlackout(ctx, now))
	maint := &domain.WorkTicket{CompartmentID: "batt-2", Type: domain.TicketMaintenance, Workers: 2, Holder: "检修班"}
	if err := d.RequestWork(ctx, maint, now); !errors.Is(err, domain.ErrMaintenanceForbidden) {
		t.Fatalf("maintenance on grid-active battery should be forbidden, got %v", err)
	}
}

func TestTemperatureAlarmAndWorkOrder(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	t0 := time.Now()

	must(t, d.ReportTemperature(ctx, "batt-1", 50, t0))
	st, _ := d.State(ctx)
	if len(st.Alarms) != 1 {
		t.Fatalf("want 1 alarm, got %d", len(st.Alarms))
	}
	if len(st.WorkOrders) != 1 {
		t.Fatalf("want 1 work order, got %d", len(st.WorkOrders))
	}
	wo := st.WorkOrders[0]
	if wo.Status != domain.OrderPending {
		t.Fatalf("want pending, got %s", wo.Status)
	}
	wantDeadline := t0.Add(10 * time.Minute)
	if !wo.Deadline.Equal(wantDeadline) {
		t.Fatalf("deadline want %v got %v", wantDeadline, wo.Deadline)
	}

	// not overdue yet
	if overdue := d.PendingOverdueOrders(t0); len(overdue) != 0 {
		t.Fatalf("want 0 overdue, got %d", len(overdue))
	}
	// overdue past 10-minute deadline while still pending
	if overdue := d.PendingOverdueOrders(t0.Add(11 * time.Minute)); len(overdue) != 1 {
		t.Fatalf("want 1 overdue, got %d", len(overdue))
	}

	// dispatch and confirm idempotency
	must(t, d.DispatchWorkOrder(ctx, wo.ID, t0))
	if err := d.DispatchWorkOrder(ctx, wo.ID, t0); err == nil {
		t.Fatal("re-dispatching should fail")
	}
}

func TestSocFailover(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	must(t, d.ReportBlackout(ctx, now))
	// drain a grid-active battery below threshold
	must(t, d.SetSOC(ctx, "batt-1", 0.10, now))
	must(t, d.CheckSocFailover(ctx, now))

	st, _ := d.State(ctx)
	if st.Grid.Mode != domain.ModeRecovery {
		t.Fatalf("want recovery, got %s", st.Grid.Mode)
	}
	if !st.Diesel.Online {
		t.Fatal("diesel should be online after SOC failover")
	}
}

func TestBlackStartTimeoutFailover(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	t0 := time.Now()
	must(t, d.ReportBlackout(ctx, t0))

	// within deadline: no failover
	must(t, d.CheckBlackStartTimeout(ctx, t0))
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeBlackStarting {
		t.Fatalf("want black_starting, got %s", st.Grid.Mode)
	}
	// past 15-minute deadline: failover
	must(t, d.CheckBlackStartTimeout(ctx, t0.Add(16*time.Minute)))
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeRecovery {
		t.Fatalf("want recovery after timeout, got %s", st.Grid.Mode)
	}
}

func TestRetryAfterRecovery(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	// force failover via low SOC
	must(t, d.ReportBlackout(ctx, now))
	must(t, d.SetSOC(ctx, "batt-1", 0.10, now))
	must(t, d.CheckSocFailover(ctx, now))
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeRecovery {
		t.Fatal("expected recovery before retry")
	}

	// grid restored and storage recovered
	must(t, d.ReportGridRestored(ctx, now))
	must(t, d.SetSOC(ctx, "batt-1", 0.90, now))
	must(t, d.RetryAfterRecovery(ctx, now))
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeSyncing {
		t.Fatalf("want syncing after retry, got %s", st.Grid.Mode)
	}
	if st, _ := d.State(ctx); st.Diesel.Online {
		t.Fatal("diesel should be off after retry")
	}
	// complete reconnection
	must(t, d.ApproveDispatch(ctx, now))
	must(t, d.ReportSyncConditions(ctx, domain.SyncConditions{VoltageMatched: true, FrequencyMatched: true, PhaseMatched: true}, now))
	must(t, d.Synchronize(ctx, now))
	if st, _ := d.State(ctx); st.Grid.Mode != domain.ModeGridConnected {
		t.Fatalf("want grid_connected, got %s", st.Grid.Mode)
	}
}

func TestWorkTicketPriorityAdjudication(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()

	insp := &domain.WorkTicket{CompartmentID: "batt-1", Type: domain.TicketInspection, Workers: 1, Holder: "巡检班"}
	must(t, d.RequestWork(ctx, insp, now))
	if batteryState(t, d, "batt-1") != domain.BatteryInspection {
		t.Fatal("batt-1 should be in inspection")
	}

	// higher-priority maintenance preempts inspection
	maint := &domain.WorkTicket{CompartmentID: "batt-1", Type: domain.TicketMaintenance, Workers: 2, Holder: "检修班"}
	must(t, d.RequestWork(ctx, maint, now))
	if batteryState(t, d, "batt-1") != domain.BatteryDischarging {
		t.Fatal("batt-1 should be discharging after maintenance preempts inspection")
	}

	// lower-priority inspection can no longer preempt maintenance
	again := &domain.WorkTicket{CompartmentID: "batt-1", Type: domain.TicketInspection, Workers: 1, Holder: "巡检班"}
	if err := d.RequestWork(ctx, again, now); !errors.Is(err, domain.ErrLowerPriority) {
		t.Fatalf("want ErrLowerPriority got %v", err)
	}

	// maintenance with fewer than two workers is rejected on another battery
	one := &domain.WorkTicket{CompartmentID: "batt-2", Type: domain.TicketMaintenance, Workers: 1, Holder: "检修班"}
	if err := d.RequestWork(ctx, one, now); !errors.Is(err, domain.ErrMaintenanceNeedsTwo) {
		t.Fatalf("want ErrMaintenanceNeedsTwo got %v", err)
	}
}

func TestPersistenceAfterBlackStart(t *testing.T) {
	d := newOfficer(t)
	ctx := context.Background()
	now := time.Now()
	must(t, d.ReportBlackout(ctx, now))

	g, err := d.Store().LoadGrid(ctx)
	if err != nil {
		t.Fatalf("load grid: %v", err)
	}
	if g.Mode != domain.ModeBlackStarting {
		t.Fatalf("persisted grid mode want black_starting, got %s", g.Mode)
	}
	b, err := d.Store().LoadBattery(ctx, "batt-1")
	if err != nil {
		t.Fatalf("load battery: %v", err)
	}
	if b.State != domain.BatteryBlackStart {
		t.Fatalf("persisted battery state want black_start, got %s", b.State)
	}
}
