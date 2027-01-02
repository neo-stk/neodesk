package wazuh

import (
	"context"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

func validStateManager(name string) bool {
	return name != "undefined" && name != "unknown" && (hostName.MatchString(name) || wazuhName.MatchString(name))
}

func stateManagerName(info Info) string {
	switch {
	case !info.Cluster.Known:
		return ""
	case info.Cluster.Enabled:
		if validStateManager(info.Cluster.Name) {
			return info.Cluster.Name
		}
	default:
		if validStateManager(info.Hostname) {
			return info.Hostname
		}
	}
	return ""
}

// changeStateManager is called with the connection row locked. Moving
// this boundary invalidates old state and any read already in flight.
func (s *Service) changeStateManager(ctx context.Context, tx *store.Tx, c *Connection, name, keepSync string) error {
	if c.StateManager == name {
		return nil
	}
	if c.StateManager != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_agents WHERE connection_id = ?`, c.ID); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `UPDATE wazuh_agents SET inventory_attempt_ms = 0, inventory_macs = '[]' WHERE connection_id = ?`, c.ID); err != nil {
		return err
	}
	// Device lifecycle changes lock the agent before its observations,
	// kept values and suggestions.
	if err := clearDeviceState(ctx, tx, c.ID); err != nil {
		return err
	}
	if err := s.clearFields(ctx, tx, c.ID); err != nil {
		return err
	}
	if c.StateManager != "" {
		if _, err := tx.Exec(ctx, `DELETE FROM wazuh_link_suggestions WHERE connection_id = ?`, c.ID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM wazuh_syncs WHERE connection_id = ? AND kind <> ?`, c.ID, keepSync); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE wazuh_connections SET state_manager = ?, inventory_gen = inventory_gen + 1,
		revision = revision + 1 WHERE id = ?`, name, c.ID); err != nil {
		return err
	}
	// Another manager is another stream of alerts: a new feed from now. The
	// first name known keeps the feed, which read nothing before it
	if c.StateManager != "" && c.Sync.Alerts {
		now := s.o.Now().UnixMilli()
		if err := newFeed(ctx, tx, c.ID, now, now); err != nil {
			return err
		}
	}
	c.StateManager = name
	c.InventoryGen++
	c.Revision++
	return nil
}

func (s *Service) refreshStateManager(readCtx, dbCtx context.Context, cl Client, c *Connection, run *syncRun) error {
	info, err := cl.Info(readCtx)
	if err != nil {
		return err
	}
	name := stateManagerName(info)
	err = s.o.DB.InTx(dbCtx, func(tx *store.Tx) error {
		if err := run.guard(dbCtx, tx); err != nil {
			return err
		}
		if err := s.changeStateManager(dbCtx, tx, c, name, SyncAgents); err != nil {
			return err
		}
		// (the manager's identity goes with the sync's proof: proveBySync)
		c.Version, c.ClusterName = info.Version.String(), info.Cluster.Name
		_, err := tx.Exec(dbCtx, `UPDATE wazuh_connections SET version = ?, cluster_name = ? WHERE id = ?`,
			c.Version, c.ClusterName, c.ID)
		return err
	})
	if err == nil {
		run.gen = c.InventoryGen
	}
	return err
}
