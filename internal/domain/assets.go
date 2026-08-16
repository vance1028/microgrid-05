package domain

import "time"

// AssetKind enumerates controllable distributed energy resources.
type AssetKind string

const (
	AssetWind    AssetKind = "wind"    // 风电场
	AssetPV      AssetKind = "pv"      // 光伏电站
	AssetDiesel  AssetKind = "diesel"  // 备用柴油发电机组
	AssetBattery AssetKind = "battery" // 储能电池舱
)

// Asset is a generically controllable DER.
type Asset struct {
	ID      string
	Kind    AssetKind
	Online  bool
	PowerKW float64
}

// CriticalLoad is a load that must be protected during failure (医院、水厂).
type CriticalLoad struct {
	ID      string
	Name    string
	PowerKW float64
}

// DieselGenerator is the backup that guarantees critical loads when storage
// cannot black-start or SOC drops below threshold.
type DieselGenerator struct {
	ID        string
	Online    bool
	Loads     []CriticalLoad
	StartedAt time.Time
}

// Energize brings the diesel generator online to support critical loads.
func (d *DieselGenerator) Energize(now time.Time) {
	d.Online = true
	d.StartedAt = now
}

// Shutdown takes the diesel generator offline after storage recovery.
func (d *DieselGenerator) Shutdown() {
	d.Online = false
	d.StartedAt = time.Time{}
}

// Alarm is a pushed operations alarm.
type Alarm struct {
	ID            string
	CompartmentID string
	Kind          string
	Message       string
	Severity      string
	At            time.Time
	Acknowledged  bool
}

// WorkOrderStatus of a dispatched work order.
type WorkOrderStatus string

const (
	OrderPending    WorkOrderStatus = "pending"
	OrderDispatched WorkOrderStatus = "dispatched"
	OrderEscalated  WorkOrderStatus = "escalated" // 超期未派发，已上报
	OrderClosed     WorkOrderStatus = "closed"
)

// WorkOrder is a 工单 dispatched against an alarm.
type WorkOrder struct {
	ID            string
	AlarmID       string
	CompartmentID string
	Reason        string
	CreatedAt     time.Time
	DispatchedAt  time.Time
	EscalatedAt   time.Time
	Deadline      time.Time
	Status        WorkOrderStatus
}

// Overdue reports whether the order is still waiting to be dispatched past its
// deadline.
func (w WorkOrder) Overdue(now time.Time) bool {
	return w.Status == OrderPending && now.After(w.Deadline)
}

// DispatchReport records communication with the league dispatch center
// (盟调度中心) and fault-review (故障复盘) outcomes.
type DispatchReport struct {
	ID      string
	Kind    string // blackout, blackstart_*, failover_diesel, sync_*, fault_review, alarm
	Message string
	At      time.Time
}
