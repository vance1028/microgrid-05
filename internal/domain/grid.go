// Package domain contains the pure domain model for the Ejina Banner
// source-grid-load-storage microgrid: grid operating mode, battery compartment
// state machine, work-ticket adjudication rules and physical assets.
package domain

import (
	"errors"
	"fmt"
	"time"
)

// MicrogridMode is the overall operating mode of the microgrid.
type MicrogridMode string

const (
	ModeGridConnected MicrogridMode = "grid_connected" // 正常并网运行
	ModeBlackout      MicrogridMode = "blackout"       // 主网单回路失电
	ModeBlackStarting MicrogridMode = "black_starting" // 黑启动进行中
	ModeIslanded      MicrogridMode = "islanded"       // 离网运行（黑启动成功）
	ModeSyncing       MicrogridMode = "syncing"        // 申请并网/同期中
	ModeRecovery      MicrogridMode = "recovery"       // 故障恢复，柴发保障关键负荷
)

// CircuitState of the main-grid tie line.
type CircuitState string

const (
	CircuitEnergized CircuitState = "energized" // 主网带电并网
	CircuitLost      CircuitState = "lost"      // 主网失电
	CircuitRestored  CircuitState = "restored"  // 主网恢复待并网
)

// SyncConditions are the conditions the automatic synchronizing device must
// confirm before closing the breaker: voltage, frequency and phase match.
type SyncConditions struct {
	VoltageMatched   bool
	FrequencyMatched bool
	PhaseMatched     bool
}

// OK reports whether all synchronizing conditions are satisfied.
func (s SyncConditions) OK() bool {
	return s.VoltageMatched && s.FrequencyMatched && s.PhaseMatched
}

// Grid aggregates the main-grid tie line and the microgrid operating mode.
type Grid struct {
	Circuit             CircuitState
	Mode                MicrogridMode
	DispatchApproved    bool // 盟调度中心并网批准
	Sync                SyncConditions
	BlackStartStartedAt time.Time
	UpdatedAt           time.Time
}

// validTransitions defines the allowed mode graph.
var validTransitions = map[MicrogridMode][]MicrogridMode{
	ModeGridConnected: {ModeBlackout},
	ModeBlackout:      {ModeBlackStarting, ModeRecovery},
	ModeBlackStarting: {ModeIslanded, ModeRecovery},
	ModeIslanded:      {ModeSyncing, ModeRecovery},
	ModeSyncing:       {ModeGridConnected, ModeIslanded, ModeRecovery},
	ModeRecovery:      {ModeBlackStarting, ModeIslanded, ModeSyncing},
}

func canTransition(from, to MicrogridMode) bool {
	if from == to {
		return true
	}
	for _, m := range validTransitions[from] {
		if m == to {
			return true
		}
	}
	return false
}

// ErrInvalidTransition is returned when a mode jump is not allowed.
var ErrInvalidTransition = errors.New("invalid microgrid mode transition")

// Transition validates and applies a mode change.
func (g *Grid) Transition(to MicrogridMode, now time.Time) error {
	if g.Mode == to {
		return nil
	}
	if !canTransition(g.Mode, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, g.Mode, to)
	}
	g.Mode = to
	g.UpdatedAt = now
	return nil
}
