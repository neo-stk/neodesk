package wazuh

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Where the results of the NeoDesk client's policy stand in Wazuh, for a
// device whose report names the policy file NeoDesk placed (W101). Wazuh
// lists each policy of an agent with the SHA-256 of its file (hash_file),
// the hash of the bytes the job wrote, which is the job's sha256:
//
//   - current: Wazuh lists neodesk_client with that file's hash;
//   - earlier: Wazuh lists it with another hash, results of an earlier text;
//   - not_listed: Wazuh lists no neodesk_client.
//
// The agent evaluates a new policy right after the job's restart, but its
// event buffer is often full in the first seconds after a start and drops
// the results; the agent's next scheduled scan (12 hours by default) puts
// them right. Neither state is a failure.
const (
	PolicyResultsCurrent   = "current"
	PolicyResultsEarlier   = "earlier"
	PolicyResultsNotListed = "not_listed"
)

var fileHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// fileHashOf is Wazuh's hash_file in lower case, "" when it isn't a
// SHA-256 in hex.
func fileHashOf(raw string) string {
	h := strings.ToLower(raw)
	if !fileHashPattern.MatchString(h) {
		return ""
	}
	return h
}

// policyFilesTables keep the SHA-256 of every policy file NeoDesk made for
// a job, by its name: a device's report names only the file, and the
// name stands for one text (the hash of the text without its file: line).
// made_ms is when a job last carried the file; prunePolicyFiles drops the
// files no device's report names once that is policyFilesKept ago.
var policyFilesTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_policy_files (
			name TEXT PRIMARY KEY,
			sha256 TEXT NOT NULL,
			made_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_policy_files (
			name TEXT PRIMARY KEY,
			sha256 TEXT NOT NULL,
			made_ms BIGINT NOT NULL
		)`},
}

func init() { rolloutTables = append(rolloutTables, policyFilesTables...) }

// notePolicyFile keeps the policy's file hash by its name, made now. A
// failed write only leaves the policy's results without a state.
func (s *Service) notePolicyFile(ctx context.Context, p *ClientPolicy) {
	if p == nil {
		return
	}
	_, _ = s.o.DB.Exec(ctx, `INSERT INTO wazuh_policy_files (name, sha256, made_ms) VALUES (?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET made_ms = excluded.made_ms`, p.Name, strings.ToLower(p.SHA256), s.o.Now().UnixMilli())
}

// policyFilesKept is how long a file's hash stays after a job last carried
// it while no device's report names it: longer than a job waits for its
// device, so a file on its way is still known when the device reports it.
const policyFilesKept = 7 * 24 * time.Hour

// prunePolicyFilesEvery is how often the reader of configuration checks
// prunes the files.
const prunePolicyFilesEvery = 24 * time.Hour

// prunePolicyFiles drops the hashes of the files that no device's last
// report names (fresh or not: a device back from a long sleep still has
// its file) and that no job carried for policyFilesKept. A device that
// names a dropped file later gets no state for its results, as for a file
// NeoDesk didn't make.
func (s *Service) prunePolicyFiles(ctx context.Context) (int, error) {
	cutoff := s.o.Now().Add(-policyFilesKept).UnixMilli()
	old, err := store.ReadStrings(ctx, s.o.DB, `SELECT name FROM wazuh_policy_files WHERE made_ms < ?`, cutoff)
	if err != nil || len(old) == 0 {
		return 0, err
	}
	rows, err := s.o.DB.Query(ctx, `SELECT CAST(payload AS TEXT) FROM device_telemetry_snapshots WHERE kind = 'wazuh_agent'`)
	if err != nil {
		return 0, err
	}
	named := map[string]bool{}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			rows.Close()
			return 0, err
		}
		if r, ok := parseReport(payload, "", 0, time.Time{}); ok && r.Policy != nil {
			named[*r.Policy] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	dropped := 0
	for _, name := range old {
		if named[name] {
			continue
		}
		res, err := s.o.DB.Exec(ctx, `DELETE FROM wazuh_policy_files WHERE name = ? AND made_ms < ?`, name, cutoff)
		if err != nil {
			return dropped, err
		}
		n, _ := res.RowsAffected()
		dropped += int(n)
	}
	return dropped, nil
}

// placedPolicy is the policy file the device's report says NeoDesk placed
// for the agent, and that file's hash; both "" when the report is older
// than ReportFresh, of another agent or names none, and the hash "" when
// NeoDesk made no file of that name.
func (s *Service) placedPolicy(ctx context.Context, deviceID, agentID string) (name, hash string) {
	r, _, ok := s.deviceReportAt(ctx, deviceID)
	if !ok || !r.Installed || !r.Managed || r.AgentID != agentID || r.Policy == nil || *r.Policy == "" {
		return "", ""
	}
	name = *r.Policy
	_ = s.o.DB.QueryRow(ctx, `SELECT sha256 FROM wazuh_policy_files WHERE name = ?`, name).Scan(&hash)
	return name, hash
}

// policyResults compares Wazuh's listing with the hash of the placed
// file: "" when that hash is unknown, or when Wazuh lists the policy
// without a hash (nothing tells current from earlier then, so the
// listing counts as Wazuh shows it).
func policyResults(sca *SCAState, hash string) string {
	if hash == "" {
		return ""
	}
	if sca != nil {
		for _, p := range sca.Policies {
			if p.ID != SCAPolicyID {
				continue
			}
			switch p.FileHash {
			case "":
				return ""
			case hash:
				return PolicyResultsCurrent
			}
			return PolicyResultsEarlier
		}
	}
	return PolicyResultsNotListed
}

// scoreCurrent sets the state's score to the lowest of its policies',
// without the NeoDesk client's policy when its results are of an earlier
// text: a check that failed against a file the device no longer has
// would lower the device's score for something it doesn't do any more.
// The policy and its checks stay in the listing, marked as earlier.
func scoreCurrent(sca *SCAState, results string) {
	if sca == nil {
		return
	}
	sca.Score = nil
	for _, p := range sca.Policies {
		if p.ID == SCAPolicyID && results == PolicyResultsEarlier {
			continue
		}
		if sca.Score == nil || p.Score < *sca.Score {
			score := p.Score
			sca.Score = &score
		}
	}
}
