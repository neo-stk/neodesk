package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Wazuh's active response from NeoDesk (PLAN D3): for a device's linked
// agent, the stock commands its manager offers, each with the alert field
// it reads, run through the connection's API user. Commands a site added
// are not offered: NeoDesk can't know what they read or do.

// ARField is an alert field a command reads: kind address (srcip) or
// user (dstuser).
type ARField struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// stockARCommands are Wazuh 4.x's stock commands NeoDesk offers, with the
// field each reads.
var stockARCommands = map[string][]ARField{
	"firewall-drop":   {{Name: "srcip", Kind: "address"}},
	"host-deny":       {{Name: "srcip", Kind: "address"}},
	"route-null":      {{Name: "srcip", Kind: "address"}},
	"win_route-null":  {{Name: "srcip", Kind: "address"}},
	"netsh":           {{Name: "srcip", Kind: "address"}},
	"disable-account": {{Name: "dstuser", Kind: "user"}},
	"restart-wazuh":   {},
}

// ARCommand is a command offered for a device.
type ARCommand struct {
	Name   string    `json:"name"`
	Fields []ARField `json:"fields"`
	// Executable is what the manager maps the command to, the program the
	// agent runs
	Executable string `json:"executable"`
	// Lasting says the command leaves a state (a firewall rule, a route,
	// a disabled account) that stays until someone undoes it on the
	// device: Wazuh doesn't end a command NeoDesk sends
	Lasting bool `json:"lasting"`
}

// arOneShot are the stock commands that leave nothing to undo.
var arOneShot = map[string]bool{"restart-wazuh": true}

// ActiveResponse is what a device's linked agent offers. State is
// available, or why not: not_linked, connection_required,
// manager_agent, awaiting_sync, unavailable (the manager's version; the
// reason says why), no_commands.
type ActiveResponse struct {
	State        string      `json:"state"`
	Reason       string      `json:"reason,omitempty"`
	ConnectionID string      `json:"connection_id,omitempty"`
	AgentID      string      `json:"agent_id,omitempty"`
	AgentName    string      `json:"agent_name,omitempty"`
	OrgID        string      `json:"-"`
	Commands     []ARCommand `json:"commands"`
}

// ARRun is a run of a command NeoDesk sent.
type ARRun struct {
	ConnectionID string `json:"connection_id"`
	ConnName     string `json:"-"`
	AgentID      string `json:"agent_id"`
	Command      string `json:"command"`
	OrgID        string `json:"-"`
}

// arUser is an account name as the stock disable-account command takes one
// (a Linux or BSD login name): no space, no leading dash.
var arUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)

// DeviceActiveResponse reads what the device's linked agent offers, after
// the caller authorized the device.
func (s *Service) DeviceActiveResponse(ctx context.Context, deviceID, connID string) (ActiveResponse, error) {
	out := ActiveResponse{Commands: []ARCommand{}}
	c, a, _, reason, err := s.stateListLink(ctx, deviceID, connID)
	if err != nil || reason != "" {
		out.State = reason
		return out, err
	}
	out.ConnectionID, out.AgentID, out.AgentName, out.OrgID = c.ID, a.AgentID, a.Name, c.OrgID
	cl := newestClient()
	v := s.stateVersion(ctx, c, cl)
	switch {
	case a.AgentID == cl.ManagerAgent():
		out.State = "manager_agent"
		return out, nil
	case a.RegisteredMS <= 0:
		out.State = "awaiting_sync"
		return out, nil
	}
	// The client the version seam chooses says what the manager offers:
	// a 5.x manager's is refused before any request goes out
	for _, cp := range clientForVersion(v).Capabilities(v) {
		if cp.ID == "active_response" && !cp.Available {
			out.State, out.Reason = "unavailable", cp.Reason
			return out, nil
		}
	}
	client, err := s.clientFor(c)
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	names, err := client.ActiveResponseCommands(ctx)
	if err != nil {
		return out, err
	}
	for _, cmd := range names {
		if fields, ok := stockARCommands[cmd.Name]; ok {
			out.Commands = append(out.Commands, ARCommand{Name: cmd.Name, Fields: append([]ARField{}, fields...), Executable: cmd.Executable,
				Lasting: !arOneShot[cmd.Name]})
		}
	}
	out.State = "available"
	if len(out.Commands) == 0 {
		out.State = "no_commands"
	}
	return out, nil
}

// RunDeviceActiveResponse runs a stock command the device's agent offers,
// with its field checked (checkARField): an address must be a single one
// a firewall rule may name and none the device needs to stay reachable
// (protectedAddresses), a user a plain account name other than root.
func (s *Service) RunDeviceActiveResponse(ctx context.Context, deviceID, connID, command string, fields map[string]string) (ARRun, error) {
	offer, err := s.DeviceActiveResponse(ctx, deviceID, connID)
	if err != nil {
		return ARRun{}, err
	}
	if offer.State != "available" {
		return ARRun{}, &ARRefusal{State: offer.State, Reason: offer.Reason}
	}
	i := slices.IndexFunc(offer.Commands, func(c ARCommand) bool { return c.Name == command })
	if i < 0 {
		return ARRun{}, &ARFieldError{Field: "command", Code: "unknown_command"}
	}
	data := map[string]string{}
	c, err := loadConnection(ctx, s.o.DB, offer.ConnectionID)
	if err != nil {
		return ARRun{}, err
	}
	protected, err := s.protectedAddresses(ctx, deviceID)
	if err != nil {
		return ARRun{}, err
	}
	for _, f := range offer.Commands[i].Fields {
		value, err := checkARField(f, fields[f.Name], protected)
		if err != nil {
			return ARRun{}, err
		}
		data[f.Name] = value
	}
	for name := range fields {
		if !slices.ContainsFunc(offer.Commands[i].Fields, func(f ARField) bool { return f.Name == name }) {
			return ARRun{}, &ARFieldError{Field: name, Code: "unknown_field"}
		}
	}
	client, err := s.clientFor(c)
	if err != nil {
		return ARRun{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := client.RunActiveResponse(ctx, offer.AgentID, offer.Commands[i].Executable, data); err != nil {
		return ARRun{}, err
	}
	return ARRun{ConnectionID: c.ID, ConnName: Label(c), AgentID: offer.AgentID, Command: command, OrgID: c.OrgID}, nil
}

// ARRefusal is a device whose agent can't run a command now.
type ARRefusal struct {
	State  string
	Reason string
}

func (e *ARRefusal) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	return "Wazuh's active response is not available for this device: " + e.State
}

// ARFieldError is a field's value a command may not take. Code is
// invalid_address, protected_address (Reason names whose address it is:
// neodesk_server, signal_host, relay_host, relay_node, wazuh_manager,
// device_address), invalid_user, unknown_command or unknown_field.
type ARFieldError struct {
	Field  string
	Code   string
	Reason string
}

func (e *ARFieldError) Error() string {
	switch e.Code {
	case "protected_address":
		return "Wazuh's active response may not take this address (" + e.Reason + "): the device would lose what it needs to reach"
	case "invalid_address":
		return "Enter a single address a firewall rule may name"
	case "invalid_user":
		return "Enter the name of an account other than root"
	case "unknown_command":
		return "The manager offers no such stock command"
	}
	return "The command reads no such field"
}

// SetARProtected names who knows the addresses the API server protects
// for a device (api.Server.ProtectedAddresses): host names or addresses,
// each with its reason.
func (s *Service) SetARProtected(fn func(deviceID string) (map[string]string, error)) {
	if fn == nil {
		s.arProtected.Store(nil)
		return
	}
	s.arProtected.Store(&fn)
}

// protectedAddresses are the addresses Wazuh's active response never
// takes for a device, each with its reason: the API server's (its own,
// its signal and relay hosts, the relay nodes, the device's public
// address), the hosts of every Wazuh connection (manager, indexer,
// dashboard) and the addresses of the device's network interfaces in its
// inventory. Host names are resolved; one that doesn't resolve protects
// nothing. NeoDesk doesn't know a device's gateway or resolvers. A list
// that can't be read in full is an error, and nothing runs.
func (s *Service) protectedAddresses(ctx context.Context, deviceID string) (map[string]string, error) {
	hosts := map[string]string{}
	if fn := s.arProtected.Load(); fn != nil {
		server, err := (*fn)(deviceID)
		if err != nil {
			return nil, err
		}
		maps.Copy(hosts, server)
	}
	conns, err := s.Connections(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range conns {
		for _, raw := range []string{c.APIURL, c.IndexerURL, c.DashboardURL} {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				hosts[strings.ToLower(u.Hostname())] = "wazuh_manager"
			}
		}
	}
	own, err := s.inventoryAddresses(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	for _, ip := range own {
		if _, ok := hosts[ip]; !ok {
			hosts[ip] = "device_address"
		}
	}
	out := map[string]string{}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for h, why := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			out[ip.String()] = why
			continue
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, h)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if _, ok := out[a.IP.String()]; !ok {
				out[a.IP.String()] = why
			}
		}
	}
	return out, nil
}

// inventoryAddresses are the addresses of the device's network
// interfaces in NeoDesk's inventory.
func (s *Service) inventoryAddresses(ctx context.Context, deviceID string) ([]string, error) {
	var doc string
	err := s.o.DB.QueryRow(ctx, `SELECT COALESCE(CAST(hardware AS TEXT), '') FROM device_inventory WHERE device_id = ?`, deviceID).Scan(&doc)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read the network interfaces of %s: %w", deviceID, err)
	}
	if !strings.Contains(doc, "network_interfaces") {
		return nil, nil
	}
	var hw struct {
		Interfaces []struct {
			IPs []string `json:"ip_addresses"`
		} `json:"network_interfaces"`
	}
	if err := json.Unmarshal([]byte(doc), &hw); err != nil {
		var text string
		if json.Unmarshal([]byte(doc), &text) != nil || json.Unmarshal([]byte(text), &hw) != nil {
			return nil, nil
		}
	}
	var out []string
	for _, nic := range hw.Interfaces {
		for _, raw := range nic.IPs {
			raw, _, _ = strings.Cut(strings.TrimSpace(raw), "/")
			if ip := net.ParseIP(raw); ip != nil {
				out = append(out, ip.String())
			}
		}
	}
	return out, nil
}

// checkARField checks a field's value for a command: a single address a
// firewall rule may name (not loopback, unspecified, multicast,
// link-local or the broadcast address, and none of protected, which
// would cut the device off NeoDesk, its manager or itself), or a plain
// account name other than root.
func checkARField(f ARField, value string, protected map[string]string) (string, error) {
	switch f.Kind {
	case "address":
		ip := net.ParseIP(value)
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() ||
			ip.Equal(net.IPv4bcast) {
			return "", &ARFieldError{Field: f.Name, Code: "invalid_address"}
		}
		if why, ok := protected[ip.String()]; ok {
			return "", &ARFieldError{Field: f.Name, Code: "protected_address", Reason: why}
		}
		return ip.String(), nil
	case "user":
		// root in any spelling: account names don't tell case apart on
		// every system
		if !arUser.MatchString(value) || strings.EqualFold(value, "root") {
			return "", &ARFieldError{Field: f.Name, Code: "invalid_user"}
		}
		return value, nil
	}
	return "", &ARFieldError{Field: f.Name, Code: "unknown_field"}
}
