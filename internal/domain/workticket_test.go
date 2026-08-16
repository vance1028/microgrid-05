package domain

import (
	"errors"
	"testing"
	"time"
)

func TestCanAcquireMaintenanceForbiddenOnGridActive(t *testing.T) {
	for _, st := range []BatteryState{BatteryBlackStart, BatteryGridSupport} {
		b := &BatteryCompartment{ID: "b1", State: st}
		maint := &WorkTicket{Type: TicketMaintenance, Workers: 2, Priority: PriorityMaintenance}
		if err := b.CanAcquire(maint); !errors.Is(err, ErrMaintenanceForbidden) {
			t.Fatalf("state %s: want ErrMaintenanceForbidden got %v", st, err)
		}
		insp := &WorkTicket{Type: TicketInspection, Workers: 1, Priority: PriorityInspection}
		if err := b.CanAcquire(insp); !errors.Is(err, ErrMaintenanceForbidden) {
			t.Fatalf("state %s: want ErrMaintenanceForbidden for inspection got %v", st, err)
		}
		// operation ticket is allowed on a grid-active compartment
		op := &WorkTicket{Type: TicketOperation, Workers: 1, Priority: PriorityBlackStart}
		if err := b.CanAcquire(op); err != nil {
			t.Fatalf("state %s: operation should be allowed, got %v", st, err)
		}
	}
}

func TestCanAcquireMaintenanceNeedsTwoWorkers(t *testing.T) {
	b := &BatteryCompartment{ID: "b1", State: BatteryIdle}
	one := &WorkTicket{Type: TicketMaintenance, Workers: 1, Priority: PriorityMaintenance}
	if err := b.CanAcquire(one); !errors.Is(err, ErrMaintenanceNeedsTwo) {
		t.Fatalf("want ErrMaintenanceNeedsTwo got %v", err)
	}
	two := &WorkTicket{Type: TicketMaintenance, Workers: 2, Priority: PriorityMaintenance}
	if err := b.CanAcquire(two); err != nil {
		t.Fatalf("two-worker maintenance should be allowed, got %v", err)
	}
}

func TestCanAcquirePriorityPreemption(t *testing.T) {
	now := time.Now()
	b := &BatteryCompartment{
		ID:     "b1",
		State:  BatteryInspection,
		Ticket: &WorkTicket{ID: "t1", Type: TicketInspection, Priority: PriorityInspection, IssuedAt: now},
	}
	// lower priority cannot preempt
	low := &WorkTicket{Type: TicketInspection, Workers: 1, Priority: PriorityInspection}
	if err := b.CanAcquire(low); !errors.Is(err, ErrLowerPriority) && !errors.Is(err, ErrCompartmentBusy) {
		t.Fatalf("want ErrLowerPriority/ErrCompartmentBusy got %v", err)
	}
	// higher priority maintenance (two workers) can preempt
	high := &WorkTicket{Type: TicketMaintenance, Workers: 2, Priority: PriorityMaintenance}
	if err := b.CanAcquire(high); err != nil {
		t.Fatalf("higher priority should preempt, got %v", err)
	}
}

func TestPriorityFor(t *testing.T) {
	cases := map[TicketType]Priority{
		TicketInspection:  PriorityInspection,
		TicketMaintenance: PriorityMaintenance,
		TicketOperation:   PriorityBlackStart,
	}
	for typ, want := range cases {
		if got := PriorityFor(typ); got != want {
			t.Errorf("%s: want %d got %d", typ, want, got)
		}
	}
}
