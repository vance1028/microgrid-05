package domain

import (
	"errors"
	"fmt"
	"time"
)

// TicketType categorizes a 工作票.
type TicketType string

const (
	TicketInspection  TicketType = "inspection"  // 例行巡检
	TicketMaintenance TicketType = "maintenance" // 检修
	TicketOperation   TicketType = "operation"   // 运行操作（黑启动/并网支撑）
)

// Priority orders competing work tickets; higher wins adjudication.
type Priority int

const (
	PriorityInspection  Priority = 1 // lowest
	PriorityMaintenance Priority = 2
	PriorityGridSupport Priority = 3
	PriorityBlackStart  Priority = 4 // highest
)

// PriorityFor returns the effective priority of a ticket type.
func PriorityFor(t TicketType) Priority {
	switch t {
	case TicketOperation:
		return PriorityBlackStart
	case TicketMaintenance:
		return PriorityMaintenance
	case TicketInspection:
		return PriorityInspection
	default:
		return PriorityInspection
	}
}

// WorkTicket is a single work ticket contesting a battery compartment.
type WorkTicket struct {
	ID            string
	CompartmentID string
	Type          TicketType
	Priority      Priority
	Workers       int    // 持票人数（检修须双人）
	Holder        string // 班组负责人
	IssuedAt      time.Time
}

// Adjudication errors.
var (
	ErrMaintenanceForbidden = errors.New("maintenance forbidden on grid-active compartment")
	ErrMaintenanceNeedsTwo  = errors.New("maintenance requires two workers with ticket")
	ErrMustDischargeFirst   = errors.New("must discharge before lockout/tagout")
	ErrLowerPriority        = errors.New("lower priority ticket cannot preempt active work")
	ErrCompartmentBusy      = errors.New("compartment held by equal-or-higher priority work")
)

// CanAcquire reports whether newTicket may acquire the compartment given its
// current state and any held ticket, applying the duty-officer adjudication rules:
//
//   - A compartment in black-start or grid-support state forbids maintenance and
//     inspection (only grid operation work is permitted, and it is already active).
//   - Otherwise a new ticket must strictly outrank the held ticket to preempt it.
//   - Maintenance tickets require at least two workers (双人持票).
func (b *BatteryCompartment) CanAcquire(newTicket *WorkTicket) error {
	if newTicket.Type == TicketMaintenance && newTicket.Workers < 2 {
		return ErrMaintenanceNeedsTwo
	}
	if b.State.IsGridActive() {
		if newTicket.Type == TicketMaintenance || newTicket.Type == TicketInspection {
			return ErrMaintenanceForbidden
		}
		return nil
	}
	if b.Ticket != nil {
		if newTicket.Priority < b.Ticket.Priority {
			return fmt.Errorf("%w: new %d < active %d", ErrLowerPriority, newTicket.Priority, b.Ticket.Priority)
		}
		if newTicket.Priority == b.Ticket.Priority && newTicket.Type == b.Ticket.Type {
			return ErrCompartmentBusy
		}
	}
	return nil
}
