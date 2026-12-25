package wazuh

// Two connections on one Wazuh manager: an MSP's shared Wazuh with a
// connection per organization. NeoDesk tells one manager by its address
// and by what it says of itself:
//   - two connections whose API addresses name the same host and port;
//   - two whose manager answered GET / with the same host name and showed
//     the same API certificate (ManagerHost, APICertSHA256, read at the
//     test and at each state read), whatever name each reached it by;
//   - two whose indexer addresses match, with the same manager name on
//     the alerts (StateManager) or that name not known yet: they read one
//     stream of alerts.
//
// A load balancer in front of two managers makes them one address: they
// count as one manager, so the stricter rules apply and neither
// organization reads the other's agents through it. Two managers that
// share a certificate (a wildcard one) are told apart by their host
// names.
//
// On one manager:
//   - an organization's connection reads its own agent group by default
//     (neodesk-<organization id>), and no two connections read the same
//     group;
//   - a connection of the server and an organization's connection don't
//     share a manager: the server's would show and import the
//     organization's agents a second time;
//   - an organization's connection that reads the whole manager (a
//     Wazuh that serves only that organization, set by a server-wide
//     account) shares it with no other connection: any other on it
//     stops;
//   - one connection installs the content pack, which changes the
//     manager for everyone on it; the others are told it is installed
//     through another connection.

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// endpointOf is the host and port of an address, "" for none.
func endpointOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return net.JoinHostPort(host, port)
}

// OnOneManager reports whether two connections read one Wazuh manager.
// Each address counts only once both connections' logins worked there
// (W98): a made-up login never ties two connections together, and no
// refusal tells an address another connection uses.
func OnOneManager(a, b *Connection) bool {
	if a == nil || b == nil || a.ID == b.ID {
		return false
	}
	apiProven := a.ProvenMS > 0 && b.ProvenMS > 0
	if api := endpointOf(a.APIURL); apiProven && api != "" && api == endpointOf(b.APIURL) {
		return true
	}
	if apiProven && a.ManagerHost != "" && a.ManagerHost == b.ManagerHost && a.APICertSHA256 != "" && a.APICertSHA256 == b.APICertSHA256 {
		return true
	}
	idx := endpointOf(a.IndexerURL)
	return a.IndexerProvenMS > 0 && b.IndexerProvenMS > 0 && idx != "" && idx == endpointOf(b.IndexerURL) &&
		(a.StateManager == "" || b.StateManager == "" || a.StateManager == b.StateManager)
}

// SharingManager lists the other connections on c's manager that count:
// switched on and proven, that is signed in to the manager under their
// own login (a test or an agent sync). A connection that only names an
// address, made up or not, counts for nothing.
func (s *Service) SharingManager(ctx context.Context, c *Connection) ([]*Connection, error) {
	all, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return nil, err
	}
	var out []*Connection
	for _, o := range all {
		if o.Enabled && OnOneManager(c, o) {
			out = append(out, o)
		}
	}
	return out, nil
}

// MadeBefore is madeBefore for the routes.
func MadeBefore(o, c *Connection) bool { return madeBefore(o, c) }

// madeBefore reports whether o was made before c: in a clash on one manager
// the newer connection stops, never the older.
func madeBefore(o, c *Connection) bool {
	return o.CreatedMS < c.CreatedMS || (o.CreatedMS == c.CreatedMS && o.ID < c.ID)
}

// sharedRefusal says why c may not read its manager while others share
// it, "" when it may. The words name no other connection: it may be
// another organization's.
func (s *Service) sharedRefusal(ctx context.Context, c *Connection) (string, error) {
	others, err := s.SharingManager(ctx, c)
	if err != nil {
		return "", err
	}
	for _, o := range others {
		// Only an older connection stops this one
		if !madeBefore(o, c) {
			continue
		}
		switch {
		case o.WholeManager || c.WholeManager:
			return refusalWholeManager, nil
		case c.Scope == ScopeServer && o.Scope == ScopeOrganization:
			return refusalOrgOnManager, nil
		case c.Scope == ScopeOrganization && o.Scope == ScopeServer:
			return refusalServerOnManager, nil
		case c.Scope == ScopeOrganization && o.Scope == ScopeOrganization && c.AgentGroup == o.AgentGroup:
			return fmt.Sprintf(refusalGroupTaken, c.AgentGroup), nil
		}
	}
	return "", nil
}

// ErrPackElsewhere refuses a pack install or removal through a connection
// whose manager has the pack through another connection.
var ErrPackElsewhere = &InvalidError{Field: "pack", Message: "The content pack on this Wazuh manager is installed through another connection: it changes the manager for every connection on it, so only that connection installs, updates or removes it."}

// packElsewhere reports whether another connection on c's manager has the
// content pack installed, or a run of it in work.
func (s *Service) packElsewhere(ctx context.Context, c *Connection) (bool, error) {
	others, err := s.SharingManager(ctx, c)
	if err != nil {
		return false, err
	}
	for _, o := range others {
		// The newer connection yields: an older one's pack, installed,
		// waiting for a restart, or in work
		if !madeBefore(o, c) {
			continue
		}
		if !o.Pack.IsEmpty() || (o.PackRun != nil && o.PackRun.End == nil) {
			return true, nil
		}
	}
	return false, nil
}

// leftGroup keeps out the agents a connection that reads one group missed
// in its last complete listing: an agent that left the group is another
// organization's from the first sync that misses it (W94), although its
// link ends only after the second, as for any agent.
func leftGroup(c *Connection) string {
	if c.AgentGroup == "" {
		return ""
	}
	return ` AND missed = 0`
}

// The one-manager refusals, as the sync and the alert import store them;
// the routes answer them in the console's language (SharedRefusalKey).
const (
	refusalWholeManager    = "This Wazuh manager serves only one organization through another connection: no other connection may read it."
	refusalOrgOnManager    = "An organization's connection reads this Wazuh manager: a connection of the server would show its agents a second time. Read the manager through the organizations' connections only."
	refusalServerOnManager = "A connection of the server reads this Wazuh manager: an organization's connection would show its agents a second time. Ask a server administrator to remove the server's connection."
	refusalGroupTaken      = "Another connection reads the agent group %s on this Wazuh manager: give this connection its organization's own group."
)

// refusalNoGroup refuses to read through an organization's connection that
// names no agent group (groupMissing).
const refusalNoGroup = "An organization's connection reads the agents of one Wazuh group: name the group, %s by default."

// SharedRefusalKey names the api_errors string of a refusal of this file
// stored as text, with the group it names; ok is false for any other text.
func SharedRefusalKey(text string) (key, group string, ok bool) {
	switch text {
	case refusalWholeManager:
		return "wazuh_shared_whole_manager", "", true
	case refusalOrgOnManager:
		return "wazuh_shared_org_on_manager", "", true
	case refusalServerOnManager:
		return "wazuh_shared_server_on_manager", "", true
	}
	for _, t := range []struct{ key, text string }{
		{"wazuh_shared_group_taken", refusalGroupTaken}, {"wazuh_agent_group_required", refusalNoGroup},
	} {
		head, tail, _ := strings.Cut(t.text, "%s")
		if group, found := strings.CutPrefix(text, head); found {
			if group, found = strings.CutSuffix(group, tail); found && wazuhName.MatchString(group) {
				return t.key, group, true
			}
		}
	}
	return "", "", false
}
