package worker

import (
	"context"
	"time"

	"microgrid-duty/internal/app"
)

// RecoverySupervisor periodically enforces the black-start deadline and the
// low-SOC failover rule, and escalates overdue work orders.
type RecoverySupervisor struct {
	duty     *app.DutyOfficer
	interval time.Duration
}

// NewRecoverySupervisor creates a supervisor with the given cadence.
func NewRecoverySupervisor(duty *app.DutyOfficer, interval time.Duration) *RecoverySupervisor {
	return &RecoverySupervisor{duty: duty, interval: interval}
}

// Run drives the periodic supervision until ctx is cancelled.
func (s *RecoverySupervisor) Run(ctx context.Context) {
	if s.interval <= 0 {
		return
	}
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.SuperviseOnce(ctx, time.Now())
		}
	}
}

// SuperviseOnce performs a single supervision pass synchronously: the black-start
// deadline, the low-SOC failover rule, and the work-order dispatch deadline. An order
// nobody dispatched inside its deadline is reported to the dispatch centre without
// waiting for a duty officer to ask.
func (s *RecoverySupervisor) SuperviseOnce(ctx context.Context, now time.Time) {
	_ = s.duty.CheckBlackStartTimeout(ctx, now)
	_ = s.duty.CheckSocFailover(ctx, now)
	_, _ = s.duty.EscalateOverdueOrders(ctx, now)
}
