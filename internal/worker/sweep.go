package worker

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
)

// Verdict is what a sweep concluded about one battery compartment.
type Verdict struct {
	CompartmentID string   `json:"compartment_id"`
	State         string   `json:"state"`
	SOCPercent    int      `json:"soc_percent"`
	TempC         float64  `json:"temp_c"`
	Derated       bool     `json:"derated"`
	Healthy       bool     `json:"healthy"`
	Faults        []string `json:"faults"`
}

// CompartmentSweep checks every battery compartment at once and reports a verdict per
// compartment.
//
// One goroutine is started per compartment, and each reports on a channel that has room
// for every verdict **before any goroutine starts**: a send into a channel with room
// waits for nobody, and that is the only reason it is safe to wait for all the goroutines
// first and read what they left afterwards. Give the channel no room and the same
// arrangement stops dead - the first send waits for a reader, the reader sits on the far
// side of a wait that is waiting for the sender, and nothing moves again.
//
// Each goroutine works only on its own copy of a compartment and touches nothing shared,
// so the sweep reads the aggregate once and never writes to it. The verdicts are sorted
// by identifier before they are handed back, so what a caller sees does not depend on
// which goroutine happened to finish first.
type CompartmentSweep struct {
	duty *app.DutyOfficer
	cfg  Limits
}

// Limits are the thresholds a sweep judges against.
type Limits struct {
	SOCThreshold   float64
	TempThresholdC float64
}

// NewCompartmentSweep creates a sweep bound to the given duty officer.
func NewCompartmentSweep(duty *app.DutyOfficer, limits Limits) *CompartmentSweep {
	return &CompartmentSweep{duty: duty, cfg: limits}
}

// Run sweeps every compartment and hands back the verdicts in identifier order.
func (s *CompartmentSweep) Run(ctx context.Context) ([]Verdict, error) {
	st, err := s.duty.State(ctx)
	if err != nil {
		return nil, err
	}
	if len(st.Batteries) == 0 {
		return []Verdict{}, nil
	}

	verdicts := make(chan Verdict, len(st.Batteries))
	var wg sync.WaitGroup
	for _, b := range st.Batteries {
		wg.Add(1)
		go func(one domain.BatteryCompartment) {
			defer wg.Done()
			verdicts <- s.judge(one)
		}(b)
	}
	wg.Wait()
	close(verdicts)

	out := make([]Verdict, 0, len(st.Batteries))
	for v := range verdicts {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CompartmentID < out[j].CompartmentID })
	return out, nil
}

// judge works out one compartment's verdict. It is a pure function of the copy it is
// handed, which is what makes it safe to run every compartment at the same time.
func (s *CompartmentSweep) judge(b domain.BatteryCompartment) Verdict {
	v := Verdict{
		CompartmentID: b.ID,
		State:         string(b.State),
		SOCPercent:    int(b.SOC*100 + 0.5),
		TempC:         b.TempC,
		Derated:       b.Derated,
		Faults:        []string{},
	}
	if b.SOC < s.cfg.SOCThreshold {
		v.Faults = append(v.Faults, fmt.Sprintf("电量 %d%% 低于阈值 %.0f%%",
			v.SOCPercent, s.cfg.SOCThreshold*100))
	}
	if b.TempC > s.cfg.TempThresholdC {
		v.Faults = append(v.Faults, fmt.Sprintf("温度 %.1f°C 超过阈值 %.1f°C",
			b.TempC, s.cfg.TempThresholdC))
	}
	if b.Derated {
		v.Faults = append(v.Faults, "已自动降功率")
	}
	if b.State == domain.BatteryFault {
		v.Faults = append(v.Faults, "处于故障隔离状态")
	}
	if b.State.IsGridActive() && b.Ticket == nil {
		v.Faults = append(v.Faults, "支撑电网但没有运行操作工作票")
	}
	if b.State == domain.BatteryMaintenance && !b.Locked {
		v.Faults = append(v.Faults, "检修中但未挂牌")
	}
	v.Healthy = len(v.Faults) == 0
	return v
}

// Unhealthy counts the verdicts that found something.
func Unhealthy(all []Verdict) int {
	n := 0
	for _, v := range all {
		if !v.Healthy {
			n++
		}
	}
	return n
}
