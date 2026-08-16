// Package store defines the persistence boundary for the microgrid aggregate.
package store

import (
	"context"
	"microgrid-duty/internal/domain"
)

// Store is the persistence interface for the microgrid aggregate. The runtime
// keeps authoritative state in memory and snapshots every mutation here so the
// durable layer can be swapped (e.g. for a real database) without changing the
// application layer.
type Store interface {
	SaveGrid(ctx context.Context, g domain.Grid) error
	LoadGrid(ctx context.Context) (domain.Grid, error)

	SaveBattery(ctx context.Context, b domain.BatteryCompartment) error
	LoadBattery(ctx context.Context, id string) (domain.BatteryCompartment, error)
	ListBatteries(ctx context.Context) ([]domain.BatteryCompartment, error)

	SaveAlarms(ctx context.Context, a []domain.Alarm) error
	ListAlarms(ctx context.Context) ([]domain.Alarm, error)

	SaveWorkOrders(ctx context.Context, w []domain.WorkOrder) error
	ListWorkOrders(ctx context.Context) ([]domain.WorkOrder, error)

	SaveDispatchReports(ctx context.Context, r []domain.DispatchReport) error
	ListDispatchReports(ctx context.Context) ([]domain.DispatchReport, error)

	Snapshot(ctx context.Context) (Snapshot, error)
	Close() error
}

// Snapshot is a point-in-time copy of the whole aggregate.
type Snapshot struct {
	Grid            domain.Grid
	Batteries       []domain.BatteryCompartment
	Alarms          []domain.Alarm
	WorkOrders      []domain.WorkOrder
	DispatchReports []domain.DispatchReport
}

// ErrNotFound is returned when an entity does not exist.
var ErrNotFound = errNotFound{}

type errNotFound struct{}

func (errNotFound) Error() string { return "entity not found" }
