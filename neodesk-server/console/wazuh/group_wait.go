package wazuh

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// An agent registered through the API is in no group until it first
// connects; only then does Wazuh put it into default (seen on 4.14.11
// and 4.10.5: right after POST /agents the agent's groups are empty). The
// one-group role acts on its organization's group and, for this step, on
// default, so it can't move the agent at registration: Wazuh answers 403,
// error 4000, "Resource type: agent:id". On a one-group connection the
// install registers and notes the registration as waiting for its group
// (W100); each agents sync then asks Wazuh to put every waiting
// registration into the organization's group, and refusals before the
// agent's first connection mean "not yet". After that NeoDesk reads the
// agent and checks it is the registration it noted; one that isn't is
// taken out of the group again at once. One that is, is then taken out
// of default (W104: the role holds group:modify_assignments on
// group:id:default for it), so it is in its organization's group only and
// no other one-group login can take it. Wazuh's force_single_group isn't
// used: it answers 1752 to the narrowed role (4.14.11 and 4.10.5).
//
// The narrowed role can't read the agent before the move (no agent:read
// on default, so an organization's login never lists other
// organizations' unassigned agents): the note keeps the name NeoDesk gave
// it and the time window of the registration request instead of Wazuh's
// registration time.

// CodeGroupPending is the code of a device's install whose agent waits
// for its first connection before NeoDesk puts it into the
// organization's group.
const CodeGroupPending = "group_pending"

// groupPendingMessage says what the device waits for.
const groupPendingMessage = "Waiting for the agent's first connection to Wazuh, then NeoDesk puts it into this organization's group."

// groupWaitBound is how long a registration is tried before NeoDesk
// gives up on it: an agent that hasn't connected in a week isn't coming.
const groupWaitBound = 7 * 24 * time.Hour

// registrationSkew is how far Wazuh's registration time may lie outside
// the request's time window (clocks of two hosts).
const registrationSkew = 2 * time.Minute

// waitingRegistration is a noted registration of a one-group connection
// that isn't in the organization's group yet.
type waitingRegistration struct {
	agentID, name, deviceID, deviceKey, keyFP string
	askedMS, answeredMS                       int64
}

// waitingRegistrations are the connection's registrations still waiting
// for the group, of its current generation.
func (s *Service) waitingRegistrations(ctx context.Context, c *Connection) ([]waitingRegistration, error) {
	rows, err := s.o.DB.Query(ctx, `SELECT agent_id, agent_name, device_id, device_key, key_fp, asked_ms, created_ms FROM wazuh_registrations
		WHERE connection_id = ? AND group_pending = 1 AND conn_gen = ? ORDER BY created_ms`, c.ID, c.InventoryGen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []waitingRegistration
	for rows.Next() {
		var w waitingRegistration
		if err := rows.Scan(&w.agentID, &w.name, &w.deviceID, &w.deviceKey, &w.keyFP, &w.askedMS, &w.answeredMS); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// groupWaiting reports whether the device's agent on the connection still
// waits for its group.
func (s *Service) groupWaiting(ctx context.Context, connID, deviceID, agentID string) bool {
	var n int
	_ = s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_registrations WHERE connection_id = ? AND device_id = ? AND agent_id = ? AND group_pending = 1`,
		connID, deviceID, agentID).Scan(&n)
	return n > 0
}

// moveWaitingRegistrations asks Wazuh to put each waiting registration of
// a one-group connection into the organization's group only (W100, W104).
// It is the only code that uses the role's permissions on the default
// group and its agents (TestOnlyTheWaitingRegistrationsLeaveTheDefaultGroup). A refusal
// is "not yet": the agent hasn't connected. A registration whose install
// ended without the device taking it, or that waited longer than
// groupWaitBound, is given up and listed for removal. listed are the agents
// of the group: one given up that an earlier sync put there is taken out
// first.
//
// It answers the agents the sync must not store this time: the waiting
// registrations not checked yet, and the agents taken out again. An error
// means that nobody knows which those are, so the sync stores none.
func (s *Service) moveWaitingRegistrations(wazuhCtx, dbCtx context.Context, cl Client, c *Connection, listed map[string]Agent, res *SyncResult) (map[string]bool, error) {
	hold := map[string]bool{}
	group := RoleGroup(c)
	if group == "" {
		return hold, nil
	}
	waiting, err := s.waitingRegistrations(dbCtx, c)
	if err != nil {
		return nil, fmt.Errorf("the agents waiting for the group %s can't be read: %w", group, err)
	}
	now := s.o.Now()
	for _, w := range waiting {
		_, inGroup := listed[w.agentID]
		if s.givenUp(dbCtx, c, w, inGroup, now) {
			hold[w.agentID] = true
			note := "Agent " + w.agentID + " never connected to Wazuh: NeoDesk stopped waiting to put it into the group " + group + "."
			if inGroup {
				if err := cl.RemoveAgentGroup(wazuhCtx, w.agentID, group); err != nil {
					// It stays waiting, so the next sync tries again
					res.Notes = append(res.Notes, "Agent "+w.agentID+" couldn't be taken out of the group "+group+" yet: it isn't listed. "+err.Error())
					continue
				}
				note = "Agent " + w.agentID + " was taken out of the group " + group + " again: its install ended, or its device left the organization."
			}
			s.dropWaiting(dbCtx, c, w)
			s.noteRemoval(dbCtx, removal{conn: c.ID, agent: w.agentID, name: w.name, gen: c.InventoryGen, manager: c.ClusterName, device: w.deviceID, org: c.OrgID},
				"group_never_joined")
			res.Notes = append(res.Notes, note)
			continue
		}
		// From here until the agent is in its group only, it is not stored
		hold[w.agentID] = true
		if err := cl.AssignAgentGroup(wazuhCtx, w.agentID, group); err != nil {
			// Before its first connection Wazuh refuses (403, 4000): not yet
			continue
		}
		a, err := readRegistration(wazuhCtx, cl, w.agentID)
		if err != nil {
			// In the group but not read: the next sync puts it there again
			// (a no-op in Wazuh) and checks it then; its listing waits
			res.Notes = append(res.Notes, "Agent "+w.agentID+" is in the group "+group+" but couldn't be read back yet: it isn't listed until it is.")
			continue
		}
		if a != nil && a.Name == w.name && a.RegisteredMS >= w.askedMS-registrationSkew.Milliseconds() &&
			a.RegisteredMS <= w.answeredMS+registrationSkew.Milliseconds() {
			// The agent NeoDesk registered: out of default, then it is the
			// organization's. A failed removal leaves it waiting, and the
			// next sync does both steps again.
			if slices.Contains(a.Groups, "default") {
				if err := cl.RemoveAgentGroup(wazuhCtx, w.agentID, "default"); err != nil {
					res.Notes = append(res.Notes, "Agent "+w.agentID+" is in the group "+group+" but couldn't be taken out of the default group yet: it isn't listed until it is. If this stays, run the connection's setup again (the role needs group:modify_assignments on group:id:default). "+err.Error())
					continue
				}
			}
			s.groupJoined(dbCtx, c, w, a.RegisteredMS)
			delete(hold, w.agentID)
			continue
		}
		// Wazuh gave the id to another agent meanwhile: out of the group
		// again at once, never shown
		if err := cl.RemoveAgentGroup(wazuhCtx, w.agentID, group); err != nil {
			// It stays waiting, so the next sync tries again and doesn't
			// list it
			res.Notes = append(res.Notes, "Agent "+w.agentID+" wasn't the agent NeoDesk registered for the device, and taking it out of the group "+group+" again failed: "+err.Error())
			continue
		}
		s.dropWaiting(dbCtx, c, w)
		if s.o.Audit != nil {
			s.o.Audit(ConnectionRefs(dbCtx, c, w.deviceID), "wazuh_agent_install_finished",
				fmt.Sprintf("%s: device %s, agent %s: group_undone", Label(c), w.deviceID, w.agentID))
		}
		res.Notes = append(res.Notes, "Agent "+w.agentID+" wasn't the agent NeoDesk registered for the device: taken out of the group "+group+" again.")
	}
	return hold, nil
}

// givenUp reports whether NeoDesk stops waiting for the registration:
// the device's install for it ended without success, another install
// replaced it, the device left the connection's organization, or it
// waited longer than groupWaitBound without joining the group.
func (s *Service) givenUp(ctx context.Context, c *Connection, w waitingRegistration, inGroup bool, now time.Time) bool {
	if !inGroup && now.Sub(time.UnixMilli(w.answeredMS)) > groupWaitBound {
		return true
	}
	// (a failed read decides nothing: the next sync asks again)
	var in int
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM org_devices WHERE device_id = ? AND org_id = ?`, w.deviceID, c.OrgID).Scan(&in); err == nil && in == 0 {
		return true
	}
	j, err := loadJob(ctx, s.o.DB, c.ID, w.deviceID)
	if err != nil {
		return false
	}
	return j == nil || j.AgentID != w.agentID || j.State == AgentFailed
}

// groupJoined records that the registration is in the group: Wazuh's
// registration time takes the window's place, so the registration proves
// the agent from now (applyProofs).
func (s *Service) groupJoined(ctx context.Context, c *Connection, w waitingRegistration, registeredMS int64) {
	_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_registrations SET group_pending = 0, registered_ms = ? WHERE connection_id = ? AND agent_id = ? AND group_pending = 1`,
		registeredMS, c.ID, w.agentID)
	_, _ = s.o.DB.Exec(ctx, `UPDATE wazuh_agent_jobs SET registered_ms = ? WHERE connection_id = ? AND device_id = ? AND agent_id = ? AND registered_ms = 0`,
		registeredMS, c.ID, w.deviceID, w.agentID)
}

// dropWaiting forgets a waiting registration.
func (s *Service) dropWaiting(ctx context.Context, c *Connection, w waitingRegistration) {
	_, _ = s.o.DB.Exec(ctx, `DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ? AND group_pending = 1`, c.ID, w.agentID)
}
