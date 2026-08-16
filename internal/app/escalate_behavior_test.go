package app_test

import (
	"context"
	"testing"
	"time"

	"microgrid-duty/config"
	"microgrid-duty/internal/app"
	"microgrid-duty/internal/domain"
	"microgrid-duty/internal/store"
)

// t0 is the instant every case in this file is anchored to, so no clock is read.
var t0 = time.Date(2026, time.August, 17, 9, 0, 0, 0, time.UTC)

// escalateOfficer builds a duty officer with the given compartments, all idle and cool.
func escalateOfficer(t *testing.T, ids ...string) *app.DutyOfficer {
	t.Helper()
	cfg, err := config.Default().Resolve()
	if err != nil {
		t.Fatalf("resolve config: %v", err)
	}
	batteries := make([]domain.BatteryCompartment, 0, len(ids))
	for _, id := range ids {
		batteries = append(batteries, domain.BatteryCompartment{
			ID: id, SOC: 0.80, TempC: 30, State: domain.BatteryIdle, UpdatedAt: t0,
		})
	}
	duty := app.New(cfg, store.NewMemory())
	if err := duty.Bootstrap(context.Background(), batteries, nil, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	return duty
}

// overheat raises one over-temperature alarm on a compartment, which creates exactly one
// pending work order with a deadline ten minutes out.
func overheat(t *testing.T, duty *app.DutyOfficer, id string, at time.Time) {
	t.Helper()
	if err := duty.ReportTemperature(context.Background(), id, 52, at); err != nil {
		t.Fatalf("report temperature on %s: %v", id, err)
	}
}

// orders reads the work-order ledger.
func orders(t *testing.T, duty *app.DutyOfficer) []domain.WorkOrder {
	t.Helper()
	st, err := duty.State(context.Background())
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	return st.WorkOrders
}

// find returns the single order for a compartment.
func find(t *testing.T, all []domain.WorkOrder, compartment string) domain.WorkOrder {
	t.Helper()
	for _, o := range all {
		if o.CompartmentID == compartment {
			return o
		}
	}
	t.Fatalf("no work order for %s in %v", compartment, all)
	return domain.WorkOrder{}
}

// ledger builds the case this whole file turns on: three compartments raise an alarm each,
// and they raise them in an order that is **not** the order the ledger is read in. The
// order created first belongs to batt-3, which sorts last; the order that sorts first
// belongs to batt-1, which was created second. Anything that notes a position before the
// ledger is put in reading order and uses it afterwards therefore lands on batt-1 when it
// meant batt-3.
func ledger(t *testing.T) *app.DutyOfficer {
	t.Helper()
	duty := escalateOfficer(t, "batt-1", "batt-2", "batt-3")
	overheat(t, duty, "batt-3", t0)                    // deadline t0+10m, ledger position 0
	overheat(t, duty, "batt-1", t0.Add(time.Minute))   // deadline t0+11m, ledger position 1
	overheat(t, duty, "batt-2", t0.Add(2*time.Minute)) // deadline t0+12m, ledger position 2
	if got := len(orders(t, duty)); got != 3 {
		t.Fatalf("setup produced %d work orders, want 3", got)
	}
	return duty
}

// TestEscalateHitsTheOverdueOrderItself is the point of this file: the order that gets
// escalated has to be the order that is actually overdue.
func TestEscalateHitsTheOverdueOrderItself(t *testing.T) {
	duty := ledger(t)
	// 10m30s after the first alarm only batt-3's order is past its deadline.
	now := t0.Add(10*time.Minute + 30*time.Second)

	n, err := duty.EscalateOverdueOrders(context.Background(), now)
	if err != nil {
		t.Fatalf("escalate: %v", err)
	}
	if n != 1 {
		t.Fatalf("escalated %d orders, want 1", n)
	}

	all := orders(t, duty)
	if got := find(t, all, "batt-3").Status; got != domain.OrderEscalated {
		t.Errorf("batt-3 的工单本已超期，状态却是 %s，想要 escalated", got)
	}
	for _, id := range []string{"batt-1", "batt-2"} {
		if got := find(t, all, id).Status; got != domain.OrderPending {
			t.Errorf("%s 的工单尚未超期，状态却变成了 %s，想要 pending", id, got)
		}
	}
}

// TestEscalateWalksEveryOverdueCount walks the number of overdue orders from none to all
// three. A position noted before the ledger is re-ordered is right for one arrangement and
// wrong for the others, so the count has to be walked rather than sampled.
func TestEscalateWalksEveryOverdueCount(t *testing.T) {
	cases := []struct {
		when time.Time
		want []string
	}{
		{t0.Add(9 * time.Minute), nil},
		{t0.Add(10*time.Minute + 30*time.Second), []string{"batt-3"}},
		{t0.Add(11*time.Minute + 30*time.Second), []string{"batt-1", "batt-3"}},
		{t0.Add(12*time.Minute + 30*time.Second), []string{"batt-1", "batt-2", "batt-3"}},
	}
	for _, c := range cases {
		duty := ledger(t)
		n, err := duty.EscalateOverdueOrders(context.Background(), c.when)
		if err != nil {
			t.Errorf("%v: escalate: %v", c.when.Sub(t0), err)
			continue
		}
		if n != len(c.want) {
			t.Errorf("%v: escalated %d orders, want %d", c.when.Sub(t0), n, len(c.want))
		}
		want := map[string]bool{}
		for _, id := range c.want {
			want[id] = true
		}
		for _, o := range orders(t, duty) {
			escalated := o.Status == domain.OrderEscalated
			if escalated != want[o.CompartmentID] {
				t.Errorf("%v: %s 的工单 escalated=%v，想要 %v",
					c.when.Sub(t0), o.CompartmentID, escalated, want[o.CompartmentID])
			}
		}
	}
}

// TestEscalateNeverTouchesAnOrderThatIsNotOverdue states the half that matters most in
// operations: escalating a work order tells the dispatch centre somebody missed a
// deadline, so it must never be said about an order that still has time left.
func TestEscalateNeverTouchesAnOrderThatIsNotOverdue(t *testing.T) {
	duty := ledger(t)
	all := orders(t, duty)
	deadlines := map[string]time.Time{}
	for _, o := range all {
		deadlines[o.CompartmentID] = o.Deadline
	}

	now := t0.Add(10*time.Minute + 30*time.Second)
	if _, err := duty.EscalateOverdueOrders(context.Background(), now); err != nil {
		t.Fatalf("escalate: %v", err)
	}
	for _, o := range orders(t, duty) {
		if o.Status != domain.OrderEscalated {
			continue
		}
		if !now.After(deadlines[o.CompartmentID]) {
			t.Errorf("%s 的工单截止于 %v，而现在是 %v，还没超期就被上报了",
				o.CompartmentID, deadlines[o.CompartmentID].Sub(t0), now.Sub(t0))
		}
	}
}

// TestEscalateRaisesOneAlarmPerEscalatedOrder checks the paper trail: an escalation is
// only real if it names the compartment whose order was late.
func TestEscalateRaisesOneAlarmPerEscalatedOrder(t *testing.T) {
	duty := ledger(t)
	before, err := duty.State(context.Background())
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	now := t0.Add(11*time.Minute + 30*time.Second)
	n, err := duty.EscalateOverdueOrders(context.Background(), now)
	if err != nil {
		t.Fatalf("escalate: %v", err)
	}
	if n != 2 {
		t.Fatalf("escalated %d orders, want 2", n)
	}
	after, err := duty.State(context.Background())
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if got := len(after.Alarms) - len(before.Alarms); got != 2 {
		t.Errorf("升级产生了 %d 条告警，想要 2 条", got)
	}
	named := map[string]bool{}
	for _, a := range after.Alarms {
		if a.Kind == "work_order_overdue" {
			named[a.CompartmentID] = true
		}
	}
	for _, id := range []string{"batt-1", "batt-3"} {
		if !named[id] {
			t.Errorf("超期升级的告警里没有 %s", id)
		}
	}
	if named["batt-2"] {
		t.Error("batt-2 的工单尚未超期，却被开了超期告警")
	}
}

// TestEscalateIsIdempotent runs the pass twice: an order already escalated is not overdue
// and pending any more, so the second pass has nothing to do.
func TestEscalateIsIdempotent(t *testing.T) {
	duty := ledger(t)
	now := t0.Add(12*time.Minute + 30*time.Second)
	first, err := duty.EscalateOverdueOrders(context.Background(), now)
	if err != nil {
		t.Fatalf("first escalate: %v", err)
	}
	if first != 3 {
		t.Fatalf("first pass escalated %d, want 3", first)
	}
	second, err := duty.EscalateOverdueOrders(context.Background(), now.Add(time.Minute))
	if err != nil {
		t.Fatalf("second escalate: %v", err)
	}
	if second != 0 {
		t.Errorf("second pass escalated %d, want 0", second)
	}
}

// TestEscalateLeavesTheLedgerInReadingOrder states the other half of the pass: after it,
// the ledger is grouped by compartment.
func TestEscalateLeavesTheLedgerInReadingOrder(t *testing.T) {
	duty := ledger(t)
	if _, err := duty.EscalateOverdueOrders(context.Background(), t0.Add(13*time.Minute)); err != nil {
		t.Fatalf("escalate: %v", err)
	}
	all := orders(t, duty)
	want := []string{"batt-1", "batt-2", "batt-3"}
	if len(all) != len(want) {
		t.Fatalf("ledger holds %d orders, want %d", len(all), len(want))
	}
	for i, id := range want {
		if all[i].CompartmentID != id {
			t.Errorf("ledger position %d holds %s, want %s", i, all[i].CompartmentID, id)
		}
	}
}

// TestEscalateOnASingleCompartment is the control: with one compartment the reading order
// and the creation order are the same, so a position noted too early is accidentally
// right. It has to pass either way, which is what makes it worth stating.
func TestEscalateOnASingleCompartment(t *testing.T) {
	duty := escalateOfficer(t, "batt-1")
	overheat(t, duty, "batt-1", t0)
	n, err := duty.EscalateOverdueOrders(context.Background(), t0.Add(11*time.Minute))
	if err != nil {
		t.Fatalf("escalate: %v", err)
	}
	if n != 1 {
		t.Fatalf("escalated %d, want 1", n)
	}
	if got := find(t, orders(t, duty), "batt-1").Status; got != domain.OrderEscalated {
		t.Errorf("单舱时状态是 %s，想要 escalated", got)
	}
}

// TestEscalateOnAnEmptyLedger is the other edge.
func TestEscalateOnAnEmptyLedger(t *testing.T) {
	duty := escalateOfficer(t, "batt-1")
	n, err := duty.EscalateOverdueOrders(context.Background(), t0.Add(time.Hour))
	if err != nil {
		t.Fatalf("escalate: %v", err)
	}
	if n != 0 {
		t.Errorf("escalated %d on an empty ledger, want 0", n)
	}
}
