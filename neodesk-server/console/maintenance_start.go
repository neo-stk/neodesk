package console

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/maintenance"
)

// newMaintenance makes the maintenance windows' service: the devices of a
// window are resolved as a fleet task's targets are, by the API server
// (POST /api/fleet/targets/resolve), and site:<id> by the sites; the
// times are read in the server's time zone from Settings, Time.
func (s *Server) newMaintenance(api *goapi.Client, lease func() bool) *maintenance.Service {
	d := s.deps
	resolver := maintenance.Resolver{
		Fleet: func(ctx context.Context, text string) ([]string, error) {
			resp, err := api.Post(ctx, "/fleet/targets/resolve", goapi.Body(map[string]any{"targets": text}))
			if err != nil {
				failed := goapi.AsError(err)
				if failed.Status() == http.StatusBadRequest {
					if body, ok := failed.Data().(*goapi.Object); ok {
						var names []string
						if list, ok := body.Get("names").([]any); ok {
							for _, n := range list {
								if name, ok := n.(string); ok {
									names = append(names, name)
								}
							}
						}
						if len(names) == 0 {
							names = []string{text}
						}
						return nil, &maintenance.UnknownError{Names: names}
					}
				}
				return nil, err
			}
			var out []string
			if body, ok := resp.Data().(*goapi.Object); ok {
				if list, ok := body.Get("devices").([]any); ok {
					for _, v := range list {
						if id, ok := v.(string); ok {
							out = append(out, id)
						}
					}
				}
			}
			return out, nil
		},
		Site: func(ctx context.Context, siteID string) ([]string, bool, error) {
			if d.Sites == nil || d.Sites.DB() == nil {
				return nil, false, nil
			}
			site, err := d.Sites.DB().GetSite(siteID)
			if err != nil || site == nil {
				return nil, false, nil
			}
			var out []string
			for _, dev := range d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{}) {
				id := dev.Str("id")
				if ref := d.Sites.DeviceSite(id, dev.Str("ip")); ref != nil && ref.ID == siteID {
					out = append(out, id)
				}
			}
			return out, true, nil
		},
	}
	return maintenance.New(maintenance.Options{
		DB:      d.Store,
		Resolve: resolver.Resolve,
		Audit: func(ctx context.Context, action, details string) {
			if d.Audit != nil {
				_ = d.Audit.Write(ctx, 0, action, details, "")
			}
		},
		Logger: d.Log.Child("Maintenance"),
		Lease:  lease,
		Summary: func(ctx context.Context, sum *maintenance.Summary) {
			s.sendQuietSummary(ctx, sum)
		},
		Collected: func(ctx context.Context, sum *maintenance.Summary) {
			s.mailCollected(ctx, sum)
		},
		Emit: func(ctx context.Context, ev integrations.Event) { d.Integrations.Emit(ctx, ev) },
		FleetDone: func(ctx context.Context, taskID string) (time.Time, bool) {
			return fleetTaskDone(ctx, api, taskID)
		},
	})
}

// mailCollected mails the alerts of a rule that came after the ones mailed
// one by one. Its channels collect by themselves (integrations/collect.go).
func (s *Server) mailCollected(ctx context.Context, sum *maintenance.Summary) {
	if s.deps.Mail == nil {
		return
	}
	if _, err := s.deps.Mail.SendAlertSummary(ctx, mail.AlertSummary{RuleName: sum.RuleName, NotifyEmails: sum.NotifyEmails, Items: summaryItems(sum), Collected: true}); err != nil {
		s.deps.Log.Child("Maintenance").Error("Mail with the collected alerts failed:", err)
	}
}

func summaryItems(sum *maintenance.Summary) []mail.AlertSummaryItem {
	items := make([]mail.AlertSummaryItem, 0, len(sum.Items))
	for _, it := range sum.Items {
		items = append(items, mail.AlertSummaryItem{DeviceID: it.DeviceID, Severity: it.Severity, Message: it.Message, TriggeredAt: it.TriggeredAt, Reading: it.Reading})
	}
	return items
}

// sendQuietSummary mails the summary of a rule's quiet hours to its
// recipients and hands it to its channels as alert.summary.
func (s *Server) sendQuietSummary(ctx context.Context, sum *maintenance.Summary) {
	d := s.deps
	items := summaryItems(sum)
	var lines []string
	for _, it := range sum.Items {
		lines = append(lines, it.Message)
	}
	if d.Mail != nil {
		if _, err := d.Mail.SendAlertSummary(ctx, mail.AlertSummary{RuleName: sum.RuleName, NotifyEmails: sum.NotifyEmails, Items: items}); err != nil {
			d.Log.Child("Maintenance").Error("Quiet hours summary mail failed:", err)
		}
	}
	if len(lines) > 20 {
		lines = append(lines[:20], "…")
	}
	// a summary of alerts raised from Wazuh keeps their source and never
	// goes back to a Wazuh target, whatever the rule's type is by now
	if source := s.summarySource(ctx, sum.Items); source != "" {
		ctx = auditlog.WithSource(ctx, source)
	}
	d.Integrations.Emit(ctx, integrations.Event{
		Type: integrations.AlertSummary, Subject: sum.RuleName, Link: integrations.AlertsLink(),
		Data: map[string]any{"rule_id": strconv.FormatInt(sum.RuleID, 10), "rule_name": sum.RuleName,
			"count": len(sum.Items), "alerts": sum.Items, "text": strings.Join(lines, "\n")},
	})
}

// summarySource is the source of the alerts a summary sums up: wazuh
// when one of them was raised from Wazuh, "" when none was. When they
// can't be read it is wazuh too: what can't be placed never goes back to
// Wazuh.
func (s *Server) summarySource(ctx context.Context, items []maintenance.SummaryItem) string {
	if len(items) == 0 {
		return ""
	}
	marks := strings.Repeat(", ?", len(items))[2:]
	args := make([]any, 0, len(items))
	for _, it := range items {
		args = append(args, it.AlertID)
	}
	var n int
	if err := s.deps.Store.QueryRow(ctx, `SELECT COUNT(*) FROM alert_history WHERE source = ? AND id IN (`+marks+`)`,
		append([]any{alerts.SourceWazuh}, args...)...).Scan(&n); err != nil || n > 0 {
		return integrations.SourceWazuh
	}
	return ""
}

// fleetTaskDone reports whether every device of a fleet task reported
// (none of its runs waits for its device) and when the last one did. A
// task that is gone is done now; one whose runs are not queued yet is not.
func fleetTaskDone(ctx context.Context, api *goapi.Client, taskID string) (time.Time, bool) {
	resp, err := api.Get(ctx, "/fleet/tasks/"+url.PathEscape(taskID))
	if err != nil {
		if goapi.AsError(err).Status() == http.StatusNotFound {
			return time.Now(), true
		}
		return time.Time{}, false
	}
	body, ok := resp.Data().(*goapi.Object)
	if !ok {
		return time.Time{}, false
	}
	runs, _ := body.Get("runs").([]any)
	if len(runs) == 0 {
		return time.Time{}, false
	}
	var last time.Time
	for _, item := range runs {
		run, ok := item.(*goapi.Object)
		if !ok {
			continue
		}
		switch status, _ := run.Get("status").(string); status {
		case "pending", "running":
			return time.Time{}, false
		}
		for _, key := range []string{"finished_at", "updated_at"} {
			if text, _ := run.Get(key).(string); text != "" {
				if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
					if at.After(last) {
						last = at
					}
					break
				}
			}
		}
	}
	if last.IsZero() {
		last = time.Now()
	}
	return last, true
}

// maintenanceLease is the lease name of the maintenance sweep: it runs
// with the alert sweep, on the instance that holds that lease.
const maintenanceLease = kit.LeaseAlertSweep
