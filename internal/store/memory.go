package store

import (
	"context"
	"sort"
	"sync"

	"microgrid-duty/internal/domain"
)

// Memory is a concurrency-safe in-memory Store implementation.
type Memory struct {
	mu        sync.Mutex
	grid      domain.Grid
	gridSet   bool
	batteries map[string]domain.BatteryCompartment
	alarms    []domain.Alarm
	orders    []domain.WorkOrder
	reports   []domain.DispatchReport
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{batteries: make(map[string]domain.BatteryCompartment)}
}

func (m *Memory) SaveGrid(_ context.Context, g domain.Grid) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.grid = g
	m.gridSet = true
	return nil
}

func (m *Memory) LoadGrid(_ context.Context) (domain.Grid, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.gridSet {
		return domain.Grid{}, ErrNotFound
	}
	return m.grid, nil
}

func (m *Memory) SaveBattery(_ context.Context, b domain.BatteryCompartment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.batteries[b.ID] = b
	return nil
}

func (m *Memory) LoadBattery(_ context.Context, id string) (domain.BatteryCompartment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.batteries[id]
	if !ok {
		return domain.BatteryCompartment{}, ErrNotFound
	}
	return b, nil
}

// ListBatteries lists every stored compartment in identifier order.
//
// The compartments are held in a map and ranging a map yields a different order every
// time, so the listing is sorted before it is handed out.
func (m *Memory) ListBatteries(_ context.Context) ([]domain.BatteryCompartment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.BatteryCompartment, 0, len(m.batteries))
	for _, b := range m.batteries {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) SaveAlarms(_ context.Context, a []domain.Alarm) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]domain.Alarm, len(a))
	copy(cp, a)
	m.alarms = cp
	return nil
}

func (m *Memory) ListAlarms(_ context.Context) ([]domain.Alarm, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Alarm, len(m.alarms))
	copy(out, m.alarms)
	return out, nil
}

func (m *Memory) SaveWorkOrders(_ context.Context, w []domain.WorkOrder) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]domain.WorkOrder, len(w))
	copy(cp, w)
	m.orders = cp
	return nil
}

func (m *Memory) ListWorkOrders(_ context.Context) ([]domain.WorkOrder, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.WorkOrder, len(m.orders))
	copy(out, m.orders)
	return out, nil
}

func (m *Memory) SaveDispatchReports(_ context.Context, r []domain.DispatchReport) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]domain.DispatchReport, len(r))
	copy(cp, r)
	m.reports = cp
	return nil
}

func (m *Memory) ListDispatchReports(_ context.Context) ([]domain.DispatchReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.DispatchReport, len(m.reports))
	copy(out, m.reports)
	return out, nil
}

func (m *Memory) Snapshot(_ context.Context) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	batts := make([]domain.BatteryCompartment, 0, len(m.batteries))
	for _, b := range m.batteries {
		batts = append(batts, b)
	}
	sort.Slice(batts, func(i, j int) bool { return batts[i].ID < batts[j].ID })
	alarms := make([]domain.Alarm, len(m.alarms))
	copy(alarms, m.alarms)
	orders := make([]domain.WorkOrder, len(m.orders))
	copy(orders, m.orders)
	reports := make([]domain.DispatchReport, len(m.reports))
	copy(reports, m.reports)
	return Snapshot{
		Grid:            m.grid,
		Batteries:       batts,
		Alarms:          alarms,
		WorkOrders:      orders,
		DispatchReports: reports,
	}, nil
}

func (m *Memory) Close() error { return nil }
