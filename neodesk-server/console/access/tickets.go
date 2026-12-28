package access

import (
	"context"
	"strings"
)

// TicketsWithoutDeviceSetting is the setting that says who reads a ticket
// that names no device: TicketsAll, every account that reads tickets, or
// TicketsOwn, of the accounts limited to some devices only the ones it is
// assigned to or that opened it. Without a value it is TicketsAll; a new
// install starts with TicketsOwn (main.go).
const (
	TicketsWithoutDeviceSetting = "tickets_without_device"
	TicketsAll                  = "all"
	TicketsOwn                  = "own"
)

// TicketsWithoutDevice is the setting in force.
func (s *Service) TicketsWithoutDevice(ctx context.Context) (string, error) {
	value, err := s.data.setting(ctx, TicketsWithoutDeviceSetting)
	if err != nil {
		return "", err
	}
	if value == TicketsOwn {
		return TicketsOwn, nil
	}
	return TicketsAll, nil
}

// TicketReach is which tickets an account reads by the device they name.
type TicketReach struct {
	// Scope is the account's devices, nil for all of them.
	Scope *DeviceScope
	// own says that a ticket without a device is open to the account only
	// as username's own.
	own      bool
	username string
}

// TicketReach reads the reach of the account username with the scope.
func (s *Service) TicketReach(ctx context.Context, scope *DeviceScope, username string) (TicketReach, error) {
	if scope.Unlimited() {
		return TicketReach{}, nil
	}
	rule, err := s.TicketsWithoutDevice(ctx)
	if err != nil {
		return TicketReach{}, err
	}
	if rule == TicketsAll {
		return TicketReach{Scope: scope}, nil
	}
	return TicketReach{Scope: scope, own: true, username: username}, nil
}

// Reads reports whether the account reads a ticket of the device ("" for
// none) with its assignee, the source and who made it.
func (t TicketReach) Reads(device, assignee, source, createdBy string) bool {
	if device != "" || !t.own {
		return device == "" || t.Scope.Has(device)
	}
	return assignee == t.username || source == "staff" && createdBy == t.username
}

// Where is Reads as an SQL condition over the columns of the tickets table,
// "" when it reads every ticket. inScope is the condition for the devices of
// the scope and its arguments, "" for a scope without devices.
func (t TicketReach) Where(inScope string, args []any) (string, []any) {
	if t.Scope.Unlimited() {
		return "", nil
	}
	parts, out := []string{"(device_id IS NULL OR device_id = '')"}, []any{}
	if t.own {
		parts[0] = "(" + parts[0] + " AND (assigned_to = ? OR (source = 'staff' AND created_by = ?)))"
		out = append(out, t.username, t.username)
	}
	if inScope != "" {
		parts, out = append(parts, inScope), append(out, args...)
	}
	return "(" + strings.Join(parts, " OR ") + ")", out
}
