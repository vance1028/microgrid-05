package domain

import (
	"errors"
	"fmt"
	"time"
)

// BatteryState of a storage battery compartment.
type BatteryState string

const (
	BatteryIdle        BatteryState = "idle"         // 空闲
	BatteryBlackStart  BatteryState = "black_start"  // 构网型储能黑启动支撑
	BatteryGridSupport BatteryState = "grid_support" // 并网/离网运行支撑
	BatteryDischarging BatteryState = "discharging"  // 检修前放电
	BatteryMaintenance BatteryState = "maintenance"  // 检修（挂牌）
	BatteryInspection  BatteryState = "inspection"   // 例行巡检
	BatteryFault       BatteryState = "fault"        // 故障隔离
)

// IsServicing reports whether the compartment is occupied by maintenance-type work.
func (s BatteryState) IsServicing() bool {
	return s == BatteryDischarging || s == BatteryMaintenance || s == BatteryInspection
}

// IsGridActive reports whether the compartment is actively supporting the grid
// (black-start forming or grid support). In these states maintenance is forbidden.
func (s BatteryState) IsGridActive() bool {
	return s == BatteryBlackStart || s == BatteryGridSupport
}

// batteryTransitions defines the allowed battery state-machine edges.
var batteryTransitions = map[BatteryState][]BatteryState{
	BatteryIdle:        {BatteryBlackStart, BatteryGridSupport, BatteryInspection, BatteryDischarging, BatteryFault},
	BatteryBlackStart:  {BatteryGridSupport, BatteryIdle, BatteryFault},
	BatteryGridSupport: {BatteryIdle, BatteryFault},
	BatteryDischarging: {BatteryMaintenance, BatteryIdle},
	BatteryMaintenance: {BatteryIdle},
	BatteryInspection:  {BatteryIdle},
	BatteryFault:       {BatteryIdle},
}

func canBatteryTransition(from, to BatteryState) bool {
	if from == to {
		return true
	}
	for _, s := range batteryTransitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// ErrInvalidBatteryState is returned when a battery state jump is not allowed.
var ErrInvalidBatteryState = errors.New("invalid battery state transition")

// BatteryCompartment models a single 储能电池舱.
type BatteryCompartment struct {
	ID         string
	SOC        float64 // state of charge 0..1
	TempC      float64
	Derated    bool // 温度超限自动降功率
	State      BatteryState
	Ticket     *WorkTicket // current holding work ticket, if any
	Workers    int         // 持票到场人数
	Discharged bool        // 放电完成
	Locked     bool        // 挂牌闭锁
	UpdatedAt  time.Time
}

// SetState validates and applies a battery state transition.
func (b *BatteryCompartment) SetState(to BatteryState, now time.Time) error {
	if b.State == to {
		return nil
	}
	if !canBatteryTransition(b.State, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidBatteryState, b.State, to)
	}
	b.State = to
	b.UpdatedAt = now
	return nil
}

// AvailableForBlackStart reports whether the compartment can be assigned to
// grid-forming black-start duty: idle, healthy (not derated) and sufficiently charged.
func (b *BatteryCompartment) AvailableForBlackStart(socThreshold float64) bool {
	return b.State == BatteryIdle && !b.Derated && b.SOC >= socThreshold
}

// ApplyTemperature enforces the >45°C derating rule: above the threshold the
// compartment is automatically derated. Returns true when a new derating event
// (a rising crossing of the threshold) occurred so callers can raise an alarm.
func (b *BatteryCompartment) ApplyTemperature(tempC, threshold float64, now time.Time) bool {
	b.TempC = tempC
	if tempC > threshold && !b.Derated {
		b.Derated = true
		b.UpdatedAt = now
		return true
	}
	if tempC <= threshold && b.Derated {
		b.Derated = false
		b.UpdatedAt = now
	}
	return false
}
