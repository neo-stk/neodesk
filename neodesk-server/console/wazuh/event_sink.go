package wazuh

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/encode"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

type eventFile struct {
	sync.Mutex
	writer   *encode.FileWriter
	group    *int
	groupErr error
}

func parseFileGroup(raw string) (*int, error) {
	if raw == "" {
		return nil, nil
	}
	gid, err := strconv.ParseUint(raw, 10, 31)
	if err != nil {
		return nil, errors.New("WAZUH_FILE_GID must be a nonnegative numeric group ID.")
	}
	value := int(gid)
	return &value, nil
}

type eventSink struct {
	wazuh *Service
	queue *integrations.Service
}

var _ integrations.DurableOrderedSink = (*eventSink)(nil)

func (s *Service) EventSink(queue *integrations.Service) integrations.OrderedSink {
	return &eventSink{wazuh: s, queue: queue}
}

func (k *eventSink) Name() string { return EventSinkName }

func (k *eventSink) Targets(ctx context.Context, ev integrations.Event) ([]string, error) {
	s := k.wazuh
	// The enabled column lets this query stay cheap on installations
	// without a target and avoids reading connection credentials.
	orgs := ev.Organizations()
	if len(orgs) == 0 {
		orgs = []string{""}
	}
	args := anylist.Of(orgs)
	rows, err := s.o.DB.Query(ctx, `SELECT id, scope, COALESCE(org_id, ''), event_settings FROM wazuh_connections
		WHERE event_enabled = 1 AND enabled = 1
		AND (scope = 'server' OR (org_id <> '' AND org_id IN (?`+strings.Repeat(", ?", len(orgs)-1)+`)))`, args...)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		id, scope, org, raw string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.scope, &c.org, &c.raw); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range candidates {
		if c.scope == ScopeOrganization {
			if !OrganizationReceives(ev) {
				continue
			}
			err := orgGone(ctx, s.o.DB, &Connection{Scope: c.scope, OrgID: c.org})
			if errors.Is(err, errOrgGone) {
				continue
			}
			if err != nil {
				return nil, err
			}
		}
		st, err := readEventSettings(c.raw)
		if err != nil {
			return nil, err
		}
		if len(st.Events) == 0 || slices.Contains(st.Events, ev.Type) {
			out = append(out, c.id)
		}
	}
	return out, nil
}

func (k *eventSink) Gone(context.Context, string, string) {}

func (k *eventSink) Deliver(ctx context.Context, d *integrations.Delivery, ev integrations.Event) integrations.Attempt {
	out := k.SendOrdered(ctx, d.TargetID, []integrations.Event{ev}, []*integrations.Delivery{d})
	if len(out) == 0 {
		return integrations.Attempt{Unattempted: true}
	}
	return out[0]
}

func (k *eventSink) Ready(ctx context.Context, id string) bool {
	c, err := k.wazuh.Connection(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return true // retire deliveries for a deleted connection
	}
	if err != nil || !c.Enabled || k.wazuh.orgMissing(ctx, c) {
		return false
	}
	st, err := k.wazuh.eventSettings(ctx, id)
	return err == nil && st.Enabled &&
		(st.Mode != ModeFile || k.wazuh.file.groupErr == nil && k.wazuh.holdsEventFile()) &&
		(st.Mode != ModeAPI || eventBudgetLimit(c) > 0 && (c.Version == "" || eventAPIReason(c.Version) == ""))
}

func (k *eventSink) SendOrdered(ctx context.Context, id string, evs []integrations.Event, _ []*integrations.Delivery) []integrations.Attempt {
	var out []integrations.Attempt
	for len(out) < len(evs) && ctx.Err() == nil {
		c, err := k.wazuh.Connection(ctx, id)
		if errors.Is(err, ErrNotFound) {
			for len(out) < len(evs) {
				out = append(out, integrations.Attempt{Skipped: true, Err: "the Wazuh connection was deleted"})
			}
			break
		}
		if err != nil {
			return append(out, integrations.Attempt{Err: "the Wazuh connection could not be read"})
		}
		st, err := k.wazuh.eventSettings(ctx, id)
		if err != nil {
			return append(out, integrations.Attempt{Err: "the Wazuh events settings could not be read"})
		}
		if !st.Enabled || !c.Enabled || k.wazuh.orgMissing(ctx, c) {
			break
		}
		start := time.Now()
		result := k.send(ctx, c, st, evs[len(out):])
		if len(result) == 0 {
			break
		}
		for i := range result {
			// A check reports its first failure and never holds up later
			// events while the target recovers.
			if evs[len(out)+i].Type == integrations.IntegrationHeartbeat && !result[i].Unattempted && eventWaiting(result[i]) {
				result[i].Final = true
			}
		}
		k.wazuh.countEvents(c.ID, st.Mode, evs[len(out):], result, time.Since(start))
		out = append(out, result...)
		if slices.ContainsFunc(result, eventWaiting) {
			break
		}
	}
	return out
}

func eventWaiting(a integrations.Attempt) bool {
	return !a.OK && !a.Skipped && !a.Final
}

func (k *eventSink) send(ctx context.Context, c *Connection, st EventSettings, evs []integrations.Event) []integrations.Attempt {
	size := len(evs)
	switch st.Mode {
	case ModeAPI:
		size = min(size, MaxEventBatch)
	case ModeSyslog:
		// Read the current settings between individual writes.
		size = 1
	}

	lines := make([][]byte, 0, size)
	q := k.queue
	server := encode.Server{Name: q.ServerName(), URL: q.BaseURL(), Version: q.Version()}
	for _, ev := range evs[:size] {
		if heartbeatExpired(k.wazuh.o.Now(), ev) {
			if len(lines) == 0 {
				return []integrations.Attempt{{Skipped: true, Err: "the heartbeat expired while waiting for delivery"}}
			}
			break
		}
		if c.Scope == ScopeOrganization {
			// Of a device in several organizations the connection's own
			ev = ev.ForOrganization(c.OrgID)
		}
		if c.Scope == ScopeOrganization && (ev.OrganizationID != c.OrgID || !OrganizationReceives(ev)) {
			if len(lines) == 0 {
				return []integrations.Attempt{{Skipped: true, Err: "the event is outside this connection's scope"}}
			}
			break
		}
		if server.Instance == "" && ev.Source != integrations.SourceWazuh {
			id, err := k.wazuh.installationID(ctx)
			if err != nil {
				return []integrations.Attempt{{Err: "NeoDesk could not read its Wazuh installation ID"}}
			}
			server.Instance = id
		}
		line, err := k.encode(ctx, c, st, ev, server)
		if err != nil {
			if len(lines) == 0 {
				return []integrations.Attempt{eventEncodeError(err)}
			}
			break // send the valid prefix before recording the poison event
		}
		lines = append(lines, line)
	}
	switch st.Mode {
	case ModeFile:
		return k.wazuh.writeEventFile(ctx, lines)
	case ModeAPI:
		return k.wazuh.writeEventAPI(ctx, c, st, lines)
	case ModeSyslog:
		n, last := k.queue.SendWazuhSyslog(ctx, st.SyslogAddress, evs[:len(lines)], lines)
		return batchPrefix(n, len(lines), last)
	default:
		return nil
	}
}

func (k *eventSink) encode(ctx context.Context, c *Connection, st EventSettings, ev integrations.Event, server encode.Server) ([]byte, error) {
	in := encode.Input{Server: server}
	if ev.Source == integrations.SourceWazuh {
		return encode.Encode(ev, in)
	}
	if ev.OrganizationID != "" {
		_ = k.wazuh.o.DB.QueryRow(ctx, `SELECT name FROM organizations WHERE id = ?`, ev.OrganizationID).Scan(&in.OrgName)
	}
	if ev.Device != nil && ev.Device.ID != "" {
		in.Device.Known = k.wazuh.o.DB.QueryRow(ctx, `SELECT COALESCE(hostname, '') FROM peers WHERE id = ?`, ev.Device.ID).Scan(&in.Device.Name) == nil
		if st.CustomFields {
			t := &integrations.Target{}
			if c.Scope == ScopeOrganization {
				t.ScopeType, t.ScopeID = integrations.ScopeOrganization, c.OrgID
			} else if ev.OrganizationID != "" {
				// For a device shared by organizations, send only the
				// fields from the event's organization and the server.
				t.ScopeType, t.ScopeID = integrations.ScopeOrganization, ev.OrganizationID
			} else {
				// With no organization on the event, only server fields
				// may leave. No organization id can match an empty id.
				t.ScopeType = integrations.ScopeOrganization
			}
			in.SendFields = true
			in.Fields = k.queue.FieldsFor(ctx, t, ev).Device.Fields
		}
	}
	return encode.Encode(integrations.FileNamesFor(ev, st.IncludeFileNames), in)
}

func eventEncodeError(err error) integrations.Attempt {
	switch encode.OutcomeOf(err) {
	case encode.Skip:
		return integrations.Attempt{Skipped: true, Err: "events received from Wazuh are skipped"}
	case encode.Final:
		return integrations.Attempt{Final: true, Err: "the event could not be encoded for Wazuh"}
	default:
		return integrations.Attempt{Err: "the event could not be encoded yet"}
	}
}

func batchPrefix(n, lenBatch int, last integrations.Attempt) []integrations.Attempt {
	out := make([]integrations.Attempt, n, lenBatch)
	for i := range out {
		out[i].OK = true
	}
	if n < lenBatch {
		out = append(out, last)
	}
	return out
}

func (s *Service) holdsEventFile() bool {
	return s.o.FileLease == nil || s.o.FileLease()
}

func (s *Service) writeEventFile(ctx context.Context, lines [][]byte) []integrations.Attempt {
	s.file.Lock()
	defer s.file.Unlock()
	if !s.holdsEventFile() || ctx.Err() != nil {
		return nil
	}
	if s.file.groupErr != nil {
		return []integrations.Attempt{{Err: s.file.groupErr.Error()}}
	}
	if s.o.DataDir == "" {
		return []integrations.Attempt{{Err: "the server has no data directory for the Wazuh event file"}}
	}
	if s.file.writer == nil {
		w, err := encode.OpenFile(s.o.DataDir, encode.FileOptions{Group: s.file.group})
		if err != nil {
			return []integrations.Attempt{{Err: "the Wazuh event file could not be opened"}}
		}
		s.file.writer = w
	}
	n, err := s.file.writer.Write(ctx, lines)
	var last integrations.Attempt
	if err != nil {
		last.Final = encode.OutcomeOf(err) == encode.Final
		if last.Final {
			last.Err = "the event is not a single line for the Wazuh event file"
		} else {
			last.Err = "the Wazuh event file could not be written and synced"
		}
	}
	return batchPrefix(n, len(lines), last)
}

func (s *Service) closeEventFile() {
	s.file.Lock()
	defer s.file.Unlock()
	if s.file.writer != nil {
		_ = s.file.writer.Close()
		s.file.writer = nil
	}
}

// RunEventFile releases the file when another instance takes over.
func (s *Service) RunEventFile(ctx context.Context) {
	defer s.closeEventFile()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !s.holdsEventFile() {
				s.closeEventFile()
			}
		}
	}
}

func (s *Service) writeEventAPI(ctx context.Context, c *Connection, st EventSettings, lines [][]byte) []integrations.Attempt {
	cl, err := s.client(c, s.tokens)
	if err != nil {
		return []integrations.Attempt{{Err: "the Wazuh API client could not be opened"}}
	}
	defer cl.api.http.CloseIdleConnections()
	if cl.indexer != nil {
		defer cl.indexer.http.CloseIdleConnections()
	}
	if c.Version == "" {
		version, _, err := cl.apiVersion(ctx)
		if err != nil {
			return []integrations.Attempt{s.eventAPIError(err)}
		}
		c.Version = version.String()
		res, err := s.o.DB.Exec(ctx, `UPDATE wazuh_connections SET version = ?, detected_ms = ?
			WHERE id = ? AND revision = ? AND version = ''`, c.Version, s.o.Now().UnixMilli(), c.ID, c.Revision)
		if affected(res, err) != nil {
			return nil
		}
	}
	if eventAPIReason(c.Version) != "" {
		return nil
	}
	// Wazuh can expand a two-byte UTF-8 character to six bytes in
	// the echoed JSON. Leave room for that expansion and the envelope.
	const maxBatchBytes = maxAnswer / 4
	payload := make([]string, 0, len(lines))
	bytes := 0
	for _, line := range lines {
		if len(payload) > 0 && bytes+len(line) > maxBatchBytes {
			break
		}
		bytes += len(line)
		payload = append(payload, string(line))
	}
	return s.ingest(ctx, cl, payload, func(ctx context.Context) error {
		return s.reserveEventRequest(ctx, c, st.RequestBudget)
	})
}

func (s *Service) ingest(ctx context.Context, client Client, lines []string, reserve func(context.Context) error) []integrations.Attempt {
	receipts, err := client.IngestEvents(ctx, lines, reserve)
	if err != nil {
		var req *RequestError
		if errors.As(err, &req) && req.Status == http.StatusRequestEntityTooLarge {
			if len(lines) == 1 {
				return []integrations.Attempt{{Final: true, Status: req.Status, Err: "Wazuh's API refused the size of this line"}}
			}
			mid := len(lines) / 2
			left := s.ingest(ctx, client, lines[:mid], reserve)
			if slices.ContainsFunc(left, eventWaiting) {
				return left
			}
			return append(left, s.ingest(ctx, client, lines[mid:], reserve)...)
		}
		return []integrations.Attempt{s.eventAPIError(err)}
	}
	out := make([]integrations.Attempt, len(receipts))
	for i, r := range receipts {
		out[i] = integrations.Attempt{OK: r.Accepted, Final: r.Final, Status: http.StatusOK}
		if !r.Accepted {
			out[i].Err = "Wazuh's API refused this line (" + strconv.Itoa(r.Code) + ")"
		}
	}
	return out
}

func (s *Service) eventAPIError(err error) integrations.Attempt {
	var req *RequestError
	if errors.As(err, &req) {
		return integrations.Attempt{Status: req.Status, Err: req.Error(), RetryAfter: max(0, req.RetryAt.Sub(s.o.Now()))}
	}
	return integrations.Attempt{Err: "NeoDesk could not submit events to Wazuh"}
}

// OrganizationReceives reports whether an organization's event target may
// get the event once it names the organization: an audit entry or event
// whose catalogue row is not server-wide (catalogue.Row.ServerWide).
// Sign-ins are the accounts', never an organization's.
func OrganizationReceives(ev integrations.Event) bool {
	switch {
	case ev.OrganizationID == "":
		return false
	case ev.Type == integrations.AuditEntry:
		return !catalogue.ServerWideOf(catalogue.AuditAction, auditActionOf(ev))
	case integrations.IsAuditType(ev.Type):
		return false
	}
	return !catalogue.ServerWideOf(catalogue.Event, string(ev.Type))
}

// auditActionOf is the action of an audit entry's event, as made or as
// read back from the queue.
func auditActionOf(ev integrations.Event) string {
	switch a := ev.Data["audit"].(type) {
	case integrations.AuditData:
		return a.Action
	case *integrations.AuditData:
		if a != nil {
			return a.Action
		}
	case map[string]any:
		action, _ := a["action"].(string)
		return action
	}
	return ""
}
