// Package worker hosts background tasks: temperature inspection and failure
// recovery supervision.
package worker

import (
	"context"
	"time"

	"microgrid-duty/internal/app"
)

// TempSampler returns the latest temperature reading (°C) per battery compartment.
type TempSampler func() map[string]float64

// TemperatureMonitor periodically samples compartment temperatures and feeds
// readings to the duty officer, which enforces the >45°C derate/alarm rule.
type TemperatureMonitor struct {
	duty     *app.DutyOfficer
	interval time.Duration
	sampler  TempSampler
}

// NewTemperatureMonitor creates a monitor with the given sampling cadence.
func NewTemperatureMonitor(duty *app.DutyOfficer, interval time.Duration, sampler TempSampler) *TemperatureMonitor {
	return &TemperatureMonitor{duty: duty, interval: interval, sampler: sampler}
}

// Run drives the periodic scan until ctx is cancelled.
func (m *TemperatureMonitor) Run(ctx context.Context) {
	if m.interval <= 0 {
		return
	}
	t := time.NewTicker(m.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.ScanOnce(ctx, time.Now())
		}
	}
}

// ScanOnce performs a single temperature scan synchronously.
func (m *TemperatureMonitor) ScanOnce(ctx context.Context, now time.Time) {
	if m.sampler == nil {
		return
	}
	for id, temp := range m.sampler() {
		_ = m.duty.ReportTemperature(ctx, id, temp, now)
	}
}
