// Package app implements the microgrid duty-officer orchestration: the single
// concurrency boundary that coordinates black start, grid synchronization,
// work-ticket adjudication, temperature alarms and failure recovery.
package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"microgrid-duty/config"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/store"
)

// ErrNotFound is returned when a referenced entity does not exist.
var ErrNotFound = errors.New("not found")

// ErrNotApplicable is returned when an operation is not valid for the current state.
var ErrNotApplicable = errors.New("operation not applicable in current state")

var idCounter uint64

// NewID generates a process-unique identifier with the given prefix.
//
// It reads a clock, so nothing that ends up in a response body uses it: identifiers
// that a caller can see are numbered off the aggregate's own counter by nextIDLocked,
// which makes a run over the same sequence of requests produce the same identifiers.
// This is kept for callers outside the aggregate that need a unique id and do not
// publish it.
func NewID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), atomic.AddUint64(&idCounter, 1))
}

// StatusView is a point-in-time, value-copied view of the whole microgrid.
type StatusView struct {
	Grid       domain.Grid                 `json:"grid"`
	Batteries  []domain.BatteryCompartment `json:"batteries"`
	Diesel     domain.DieselGenerator      `json:"diesel"`
	Loads      []domain.CriticalLoad       `json:"loads"`
	Assets     []domain.Asset              `json:"assets"`
	Alarms     []domain.Alarm              `json:"alarms"`
	WorkOrders []domain.WorkOrder          `json:"work_orders"`
	Reports    []domain.DispatchReport     `json:"reports"`
}

// DutyOfficer is the值班长: the central orchestrator and sole writer of the
// microgrid aggregate. All mutations are serialized under mu and snapshotted to
// the Store on every change.
type DutyOfficer struct {
	mu        sync.Mutex
	cfg       config.Resolved
	store     store.Store
	grid      domain.Grid
	batteries map[string]*domain.BatteryCompartment
	assets    []domain.Asset
	loads     []domain.CriticalLoad
	diesel    domain.DieselGenerator
	alarms    []domain.Alarm
	orders    []domain.WorkOrder
	reports   []domain.DispatchReport
	seq       uint64
}

// New creates a DutyOfficer backed by the given store.
func New(cfg config.Resolved, st store.Store) *DutyOfficer {
	return &DutyOfficer{
		cfg:       cfg,
		store:     st,
		batteries: make(map[string]*domain.BatteryCompartment),
	}
}

// Bootstrap seeds the initial aggregate (grid-connected with healthy assets)
// and persists it. It is idempotent for an empty officer.
func (d *DutyOfficer) Bootstrap(ctx context.Context, batteries []domain.BatteryCompartment, loads []domain.CriticalLoad, assets []domain.Asset) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.batteries) > 0 {
		return nil
	}
	for i := range batteries {
		b := batteries[i]
		d.batteries[b.ID] = &b
	}
	d.loads = loads
	d.assets = assets
	d.diesel = domain.DieselGenerator{ID: "diesel-1", Loads: loads}
	d.grid = domain.Grid{Circuit: domain.CircuitEnergized, Mode: domain.ModeGridConnected, UpdatedAt: time.Now()}
	d.persist(ctx)
	return nil
}

// State returns a value-copied snapshot of the whole aggregate.
//
// The compartments are held in a map, and ranging a map yields a different order on
// every call, so the snapshot sorts them by identifier. Every caller - the状态 route,
// the alarm and work-order routes, and the tests - therefore sees one fixed order.
func (d *DutyOfficer) State(_ context.Context) (StatusView, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	batts := make([]domain.BatteryCompartment, 0, len(d.batteries))
	for _, b := range d.batteries {
		batts = append(batts, *b)
	}
	sort.Slice(batts, func(i, j int) bool { return batts[i].ID < batts[j].ID })
	assets := make([]domain.Asset, len(d.assets))
	copy(assets, d.assets)
	loads := make([]domain.CriticalLoad, len(d.loads))
	copy(loads, d.loads)
	alarms := make([]domain.Alarm, len(d.alarms))
	copy(alarms, d.alarms)
	orders := make([]domain.WorkOrder, len(d.orders))
	copy(orders, d.orders)
	reports := make([]domain.DispatchReport, len(d.reports))
	copy(reports, d.reports)
	return StatusView{
		Grid:       d.grid,
		Batteries:  batts,
		Diesel:     d.diesel,
		Loads:      loads,
		Assets:     assets,
		Alarms:     alarms,
		WorkOrders: orders,
		Reports:    reports,
	}, nil
}

// Store exposes the underlying store for inspection/testing.
func (d *DutyOfficer) Store() store.Store { return d.store }

// Config exposes the resolved configuration the officer judges against, so that layers
// above it can reuse the same thresholds instead of carrying their own copy.
func (d *DutyOfficer) Config() config.Resolved { return d.cfg }

// ---- main grid blackout & black start ----

// ReportBlackout records main-grid single-circuit loss and, when transitioning
// from grid-connected, immediately initiates black start.
func (d *DutyOfficer) ReportBlackout(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.grid.Circuit = domain.CircuitLost
	if d.grid.Mode == domain.ModeGridConnected {
		if err := d.grid.Transition(domain.ModeBlackout, now); err != nil {
			return err
		}
		d.appendReport("blackout", "主网单回路失电", now)
		d.persist(ctx)
		return d.blackStartLocked(ctx, "auto", now)
	}
	// already in an off-grid flow; record circuit loss only.
	d.persist(ctx)
	return nil
}

// BlackStart explicitly initiates or re-confirms a black start. It is idempotent:
// repeated calls with any request id while already black-starting or islanded
// are no-ops.
func (d *DutyOfficer) BlackStart(ctx context.Context, requestID string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.blackStartLocked(ctx, requestID, now)
}

func (d *DutyOfficer) blackStartLocked(ctx context.Context, requestID string, now time.Time) error {
	if d.grid.Mode == domain.ModeBlackStarting || d.grid.Mode == domain.ModeIslanded {
		return nil // idempotent
	}
	if d.grid.Mode != domain.ModeBlackout {
		return fmt.Errorf("%w: black start not allowed in mode %s", ErrNotApplicable, d.grid.Mode)
	}
	avail := make([]*domain.BatteryCompartment, 0)
	for _, b := range d.batteries {
		if b.AvailableForBlackStart(d.cfg.SOCThreshold) {
			avail = append(avail, b)
		}
	}
	if len(avail) == 0 {
		d.appendReport("blackstart_failed", "无可用构网型储能，黑启动失败", now)
		d.persist(ctx)
		return d.failoverLocked(ctx, "no_available_storage", now)
	}
	if err := d.grid.Transition(domain.ModeBlackStarting, now); err != nil {
		return err
	}
	d.grid.BlackStartStartedAt = now
	// The compartments come out of a map, so they are put in identifier order before
	// any identifier is handed out: the operation tickets are numbered off the
	// aggregate's own counter, and a counter walked in map order would number the
	// same compartments differently on every run.
	sort.Slice(avail, func(i, j int) bool { return avail[i].ID < avail[j].ID })
	for _, b := range avail {
		_ = b.SetState(domain.BatteryBlackStart, now)
		b.Ticket = &domain.WorkTicket{
			ID:            d.nextIDLocked("op"),
			CompartmentID: b.ID,
			Type:          domain.TicketOperation,
			Priority:      domain.PriorityBlackStart,
			IssuedAt:      now,
		}
	}
	d.appendReport("blackstart_started", "构网型储能黑启动启动", now)
	d.persist(ctx)
	return nil
}

// CompleteBlackStart finalizes grid forming: wind/PV come online and the
// microgrid enters islanded operation.
func (d *DutyOfficer) CompleteBlackStart(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grid.Mode != domain.ModeBlackStarting {
		return fmt.Errorf("%w: not black starting (mode %s)", ErrNotApplicable, d.grid.Mode)
	}
	formed := false
	for _, b := range d.batteries {
		if b.State == domain.BatteryBlackStart && b.SOC >= d.cfg.SOCThreshold {
			formed = true
			break
		}
	}
	if !formed {
		d.appendReport("blackstart_failed", "构网失败，无可支撑储能", now)
		d.persist(ctx)
		return d.failoverLocked(ctx, "forming_failed", now)
	}
	for i := range d.assets {
		if d.assets[i].Kind == domain.AssetWind || d.assets[i].Kind == domain.AssetPV {
			d.assets[i].Online = true
		}
	}
	if err := d.grid.Transition(domain.ModeIslanded, now); err != nil {
		return err
	}
	d.appendReport("blackstart_complete", "黑启动完成，离网运行", now)
	d.persist(ctx)
	return nil
}

// FailBlackStart marks an in-progress black start as failed and fails over to diesel.
func (d *DutyOfficer) FailBlackStart(ctx context.Context, reason string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.failBlackStartLocked(ctx, reason, now)
}

func (d *DutyOfficer) failBlackStartLocked(ctx context.Context, reason string, now time.Time) error {
	if d.grid.Mode != domain.ModeBlackStarting && d.grid.Mode != domain.ModeIslanded {
		return fmt.Errorf("%w: cannot fail black start from %s", ErrNotApplicable, d.grid.Mode)
	}
	d.appendReport("blackstart_failed", reason, now)
	d.persist(ctx)
	return d.failoverLocked(ctx, reason, now)
}

// failoverLocked releases storage from grid duty, takes DERs offline, energizes
// the diesel generator for critical loads, transitions to recovery, reports to
// dispatch and starts a fault review. Caller holds mu.
func (d *DutyOfficer) failoverLocked(ctx context.Context, reason string, now time.Time) error {
	for _, b := range d.batteries {
		if b.State.IsGridActive() {
			_ = b.SetState(domain.BatteryIdle, now)
			b.Ticket = nil
		}
	}
	for i := range d.assets {
		if d.assets[i].Kind == domain.AssetWind || d.assets[i].Kind == domain.AssetPV {
			d.assets[i].Online = false
		}
	}
	d.diesel.Energize(now)
	if d.grid.Mode != domain.ModeRecovery {
		_ = d.grid.Transition(domain.ModeRecovery, now)
	}
	d.appendReport("failover_diesel", "切换备用柴发保障关键负荷: "+reason, now)
	d.appendReport("dispatch_report", "已向盟调度中心报告失电及柴发保障", now)
	d.appendReport("fault_review", "启动故障复盘", now)
	d.persist(ctx)
	return nil
}

// FailoverToDiesel is the public manual trigger for diesel switchover.
func (d *DutyOfficer) FailoverToDiesel(ctx context.Context, reason string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.failoverLocked(ctx, reason, now)
}

// ---- grid restoration & synchronization ----

// ReportGridRestored records that the main grid has recovered and is ready for
// re-synchronization. Sync conditions and dispatch approval are reset.
func (d *DutyOfficer) ReportGridRestored(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.grid.Circuit = domain.CircuitRestored
	d.grid.Sync = domain.SyncConditions{}
	d.grid.DispatchApproved = false
	d.grid.UpdatedAt = now
	d.appendReport("grid_restored", "主网恢复，待并网", now)
	d.persist(ctx)
	return nil
}

// ApplyGridConnection requests grid-connection approval from the league dispatch
// center and enters the syncing mode.
func (d *DutyOfficer) ApplyGridConnection(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grid.Circuit != domain.CircuitRestored {
		return fmt.Errorf("%w: 主网未恢复 (circuit %s)", ErrNotApplicable, d.grid.Circuit)
	}
	if d.grid.Mode != domain.ModeIslanded && d.grid.Mode != domain.ModeRecovery {
		return fmt.Errorf("%w: 并网申请需在离网或恢复态 (mode %s)", ErrNotApplicable, d.grid.Mode)
	}
	if err := d.grid.Transition(domain.ModeSyncing, now); err != nil {
		return err
	}
	d.appendReport("sync_request", "向盟调度中心申请并网", now)
	d.persist(ctx)
	return nil
}

// ApproveDispatch records the league dispatch center's approval to connect.
func (d *DutyOfficer) ApproveDispatch(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grid.Mode != domain.ModeSyncing {
		return fmt.Errorf("%w: 未在并网流程中 (mode %s)", ErrNotApplicable, d.grid.Mode)
	}
	d.grid.DispatchApproved = true
	d.grid.UpdatedAt = now
	d.appendReport("sync_approved", "盟调度中心批准并网", now)
	d.persist(ctx)
	return nil
}

// ReportSyncConditions updates the measured synchronizing conditions.
func (d *DutyOfficer) ReportSyncConditions(ctx context.Context, cond domain.SyncConditions, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.grid.Sync = cond
	d.grid.UpdatedAt = now
	d.persist(ctx)
	return nil
}

// Synchronize performs the automatic synchronizing-device breaker close. It
// requires dispatch approval and satisfied sync conditions; on success the
// microgrid returns to grid-connected and the diesel generator shuts down.
func (d *DutyOfficer) Synchronize(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grid.Mode != domain.ModeSyncing {
		return fmt.Errorf("%w: 未在并网流程中 (mode %s)", ErrNotApplicable, d.grid.Mode)
	}
	if !d.grid.DispatchApproved {
		return fmt.Errorf("%w: 调度中心未批准并网", ErrNotApplicable)
	}
	if !d.grid.Sync.OK() {
		return fmt.Errorf("%w: 同期条件未满足（电压/频率/相位）", ErrNotApplicable)
	}
	for _, b := range d.batteries {
		if b.State == domain.BatteryBlackStart {
			_ = b.SetState(domain.BatteryGridSupport, now)
		}
	}
	d.diesel.Shutdown()
	if err := d.grid.Transition(domain.ModeGridConnected, now); err != nil {
		return err
	}
	d.grid.Circuit = domain.CircuitEnergized
	d.appendReport("sync_complete", "自动同期装置并网完成", now)
	d.persist(ctx)
	return nil
}

// ---- work-ticket adjudication & maintenance ----

// RequestWork adjudicates a work ticket for a battery compartment per the
// priority rules. On success the compartment is acquired (and any lower-priority
// work is preempted).
func (d *DutyOfficer) RequestWork(ctx context.Context, ticket *domain.WorkTicket, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.batteries[ticket.CompartmentID]
	if !ok {
		return ErrNotFound
	}
	ticket.Priority = domain.PriorityFor(ticket.Type)
	ticket.IssuedAt = now
	if ticket.ID == "" {
		ticket.ID = d.nextIDLocked("ticket")
	}
	if err := b.CanAcquire(ticket); err != nil {
		d.persist(ctx)
		return err
	}
	// preempt lower-priority holder
	if b.Ticket != nil && b.Ticket.Priority < ticket.Priority {
		_ = b.SetState(domain.BatteryIdle, now)
		b.Ticket = nil
		b.Workers = 0
	}
	b.Ticket = ticket
	b.Workers = ticket.Workers
	switch ticket.Type {
	case domain.TicketMaintenance:
		_ = b.SetState(domain.BatteryDischarging, now)
	case domain.TicketInspection:
		_ = b.SetState(domain.BatteryInspection, now)
	case domain.TicketOperation:
		if b.State == domain.BatteryIdle {
			_ = b.SetState(domain.BatteryGridSupport, now)
		}
	}
	d.appendReport("work_ticket", fmt.Sprintf("%s 申请 %s 工作票", ticket.CompartmentID, ticket.Type), now)
	d.persist(ctx)
	return nil
}

// CompleteDischarge drains the compartment (SOC to zero) as the mandatory step
// before lockout/tagout.
func (d *DutyOfficer) CompleteDischarge(ctx context.Context, id string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.batteries[id]
	if !ok {
		return ErrNotFound
	}
	if b.State != domain.BatteryDischarging {
		return fmt.Errorf("%w: 电池舱未在放电状态: %s", ErrNotApplicable, b.State)
	}
	b.SOC = 0
	b.Discharged = true
	b.UpdatedAt = now
	d.persist(ctx)
	return nil
}

// Lockout applies tagout (挂牌) after discharge, entering maintenance.
func (d *DutyOfficer) Lockout(ctx context.Context, id string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.batteries[id]
	if !ok {
		return ErrNotFound
	}
	if b.State != domain.BatteryDischarging {
		return fmt.Errorf("%w: 仅放电后可挂牌: %s", ErrNotApplicable, b.State)
	}
	if !b.Discharged {
		return domain.ErrMustDischargeFirst
	}
	if err := b.SetState(domain.BatteryMaintenance, now); err != nil {
		return err
	}
	b.Locked = true
	d.appendReport("lockout", id+" 检修挂牌", now)
	d.persist(ctx)
	return nil
}

// ReleaseWork releases the compartment from any work ticket and returns it to idle.
func (d *DutyOfficer) ReleaseWork(ctx context.Context, id string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.batteries[id]
	if !ok {
		return ErrNotFound
	}
	if b.Ticket == nil && b.State == domain.BatteryIdle {
		return nil
	}
	_ = b.SetState(domain.BatteryIdle, now)
	b.Ticket = nil
	b.Locked = false
	b.Discharged = false
	b.Workers = 0
	d.persist(ctx)
	return nil
}

// ---- temperature monitoring & work orders ----

// ReportTemperature applies a temperature reading. On a rising crossing of the
// threshold (>45°C) the compartment is derated, an alarm is raised and a work
// order with a 10-minute dispatch deadline is created.
func (d *DutyOfficer) ReportTemperature(ctx context.Context, id string, tempC float64, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.batteries[id]
	if !ok {
		return ErrNotFound
	}
	if b.ApplyTemperature(tempC, d.cfg.TempThresholdC, now) {
		alarm := domain.Alarm{
			ID:            d.nextIDLocked("alm"),
			CompartmentID: id,
			Kind:          "over_temperature",
			Message:       fmt.Sprintf("电池舱 %s 温度 %.1f°C 超限，已自动降功率", id, tempC),
			Severity:      "critical",
			At:            now,
		}
		d.alarms = append(d.alarms, alarm)
		order := domain.WorkOrder{
			ID:            d.nextIDLocked("wo"),
			AlarmID:       alarm.ID,
			CompartmentID: id,
			Reason:        alarm.Message + "；维修人员到场先隔离再处置",
			CreatedAt:     now,
			Deadline:      now.Add(d.cfg.WorkOrderDeadline),
			Status:        domain.OrderPending,
		}
		d.orders = append(d.orders, order)
		d.appendReport("alarm", alarm.Message, now)
	}
	d.persist(ctx)
	return nil
}

// DispatchWorkOrder marks a pending work order as dispatched (personnel assigned).
func (d *DutyOfficer) DispatchWorkOrder(ctx context.Context, orderID string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.orders {
		if d.orders[i].ID == orderID {
			if d.orders[i].Status != domain.OrderPending {
				return fmt.Errorf("%w: 工单 %s 状态 %s", ErrNotApplicable, orderID, d.orders[i].Status)
			}
			d.orders[i].Status = domain.OrderDispatched
			d.orders[i].DispatchedAt = now
			d.persist(ctx)
			return nil
		}
	}
	return ErrNotFound
}

// CloseWorkOrder closes a dispatched work order.
func (d *DutyOfficer) CloseWorkOrder(ctx context.Context, orderID string, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.orders {
		if d.orders[i].ID == orderID {
			if d.orders[i].Status != domain.OrderDispatched {
				return fmt.Errorf("%w: 工单 %s 状态 %s", ErrNotApplicable, orderID, d.orders[i].Status)
			}
			d.orders[i].Status = domain.OrderClosed
			d.persist(ctx)
			return nil
		}
	}
	return ErrNotFound
}

// EscalateOverdueOrders escalates every work order still waiting to be dispatched past
// its deadline: the order is marked escalated, an alarm is raised and the league dispatch
// centre is told. It hands back how many orders were escalated.
//
// The escalation pass also puts the work-order ledger into the order the duty officer
// reads it in - grouped by compartment, and inside a compartment by deadline - so that
// all of one compartment's overdue orders appear together. Anything that has to point at
// a particular order across that re-ordering therefore points at it **by identifier**:
// a position taken from the ledger before it is re-ordered names a different order
// afterwards, and the escalation would land on whatever slid into that position.
func (d *DutyOfficer) EscalateOverdueOrders(ctx context.Context, now time.Time) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	overdue := make([]string, 0, len(d.orders))
	for _, o := range d.orders {
		if o.Overdue(now) {
			overdue = append(overdue, o.ID)
		}
	}

	d.sortOrdersLocked()

	escalated := 0
	for _, id := range overdue {
		for i := range d.orders {
			if d.orders[i].ID != id {
				continue
			}
			d.orders[i].Status = domain.OrderEscalated
			d.orders[i].EscalatedAt = now
			d.alarms = append(d.alarms, domain.Alarm{
				ID:            d.nextIDLocked("alm"),
				CompartmentID: d.orders[i].CompartmentID,
				Kind:          "work_order_overdue",
				Message: fmt.Sprintf("工单 %s（电池舱 %s）超过派发时限未派发，已上报",
					d.orders[i].ID, d.orders[i].CompartmentID),
				Severity: "major",
				At:       now,
			})
			d.appendReport("work_order_escalated",
				fmt.Sprintf("工单 %s 超期未派发，已上报盟调度中心", d.orders[i].ID), now)
			escalated++
			break
		}
	}
	if escalated > 0 {
		d.persist(ctx)
	}
	return escalated, nil
}

// sortOrdersLocked puts the work-order ledger into reading order: grouped by
// compartment, then by deadline, then by identifier. Caller holds mu.
func (d *DutyOfficer) sortOrdersLocked() {
	sort.SliceStable(d.orders, func(i, j int) bool {
		if d.orders[i].CompartmentID != d.orders[j].CompartmentID {
			return d.orders[i].CompartmentID < d.orders[j].CompartmentID
		}
		if !d.orders[i].Deadline.Equal(d.orders[j].Deadline) {
			return d.orders[i].Deadline.Before(d.orders[j].Deadline)
		}
		return d.orders[i].ID < d.orders[j].ID
	})
}

// PendingOverdueOrders returns work orders still pending past their dispatch deadline.
func (d *DutyOfficer) PendingOverdueOrders(now time.Time) []domain.WorkOrder {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]domain.WorkOrder, 0)
	for _, o := range d.orders {
		if o.Overdue(now) {
			out = append(out, o)
		}
	}
	return out
}

// NoteWatch records a background-watch observation on the dispatch report ledger.
func (d *DutyOfficer) NoteWatch(ctx context.Context, kind, msg string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.appendReport(kind, msg, now)
	d.persist(ctx)
}

// ---- recovery supervision hooks ----

// CheckBlackStartTimeout fails over to diesel if a black start has exceeded the
// 15-minute deadline.
func (d *DutyOfficer) CheckBlackStartTimeout(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grid.Mode != domain.ModeBlackStarting {
		return nil
	}
	if now.Sub(d.grid.BlackStartStartedAt) > d.cfg.BlackStartTimeout {
		return d.failBlackStartLocked(ctx, "黑启动超时（超过15分钟）", now)
	}
	return nil
}

// CheckSocFailover fails over to diesel if any grid-active battery drops below
// the SOC threshold while the microgrid is islanded or syncing.
func (d *DutyOfficer) CheckSocFailover(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch d.grid.Mode {
	case domain.ModeBlackStarting, domain.ModeIslanded, domain.ModeSyncing:
	default:
		return nil
	}
	for _, b := range d.batteries {
		if b.State.IsGridActive() && b.SOC < d.cfg.SOCThreshold {
			return d.failoverLocked(ctx, fmt.Sprintf("储能电量低于%.0f%%", d.cfg.SOCThreshold*100), now)
		}
	}
	return nil
}

// RetryAfterRecovery attempts reconnection after storage has recovered: if the
// main grid is restored it applies for sync, otherwise it re-attempts black start.
func (d *DutyOfficer) RetryAfterRecovery(ctx context.Context, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.grid.Mode != domain.ModeRecovery {
		return fmt.Errorf("%w: 仅在故障恢复态可重试 (mode %s)", ErrNotApplicable, d.grid.Mode)
	}
	recovered := false
	for _, b := range d.batteries {
		if b.SOC >= d.cfg.SOCThreshold && b.State == domain.BatteryIdle {
			recovered = true
			break
		}
	}
	if !recovered {
		return fmt.Errorf("%w: 储能未恢复，无法重新并网", ErrNotApplicable)
	}
	d.diesel.Shutdown()
	if d.grid.Circuit == domain.CircuitRestored {
		_ = d.grid.Transition(domain.ModeSyncing, now)
		d.appendReport("sync_request", "储能恢复，重新申请并网", now)
	} else {
		_ = d.grid.Transition(domain.ModeBlackStarting, now)
		d.grid.BlackStartStartedAt = now
		for _, b := range d.batteries {
			if b.State == domain.BatteryIdle && b.SOC >= d.cfg.SOCThreshold {
				_ = b.SetState(domain.BatteryBlackStart, now)
			}
		}
		d.appendReport("blackstart_retry", "储能恢复，重新黑启动", now)
	}
	d.persist(ctx)
	return nil
}

// SetSOC sets a compartment's state of charge (used for recovery simulation and
// SCADA updates).
func (d *DutyOfficer) SetSOC(ctx context.Context, id string, soc float64, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.batteries[id]
	if !ok {
		return ErrNotFound
	}
	b.SOC = soc
	b.UpdatedAt = now
	d.persist(ctx)
	return nil
}

// ---- internals ----

func (d *DutyOfficer) appendReport(kind, msg string, now time.Time) {
	d.reports = append(d.reports, domain.DispatchReport{
		ID:      d.nextIDLocked("rpt"),
		Kind:    kind,
		Message: msg,
		At:      now,
	})
}

func (d *DutyOfficer) nextIDLocked(prefix string) string {
	d.seq++
	return fmt.Sprintf("%s-%d", prefix, d.seq)
}

// persist snapshots the whole aggregate to the store. Caller holds mu.
func (d *DutyOfficer) persist(ctx context.Context) {
	_ = d.store.SaveGrid(ctx, d.grid)
	for _, b := range d.batteries {
		_ = d.store.SaveBattery(ctx, *b)
	}
	_ = d.store.SaveAlarms(ctx, d.alarms)
	_ = d.store.SaveWorkOrders(ctx, d.orders)
	_ = d.store.SaveDispatchReports(ctx, d.reports)
}
