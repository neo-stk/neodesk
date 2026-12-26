package wazuh

import (
	"bytes"
	"context"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// PackStatus is the content pack of a connection: what this server
// ships, what the connection's Wazuh runs, the run in work or the last
// one, and what waits for the admin.
type PackStatus struct {
	Shipped ShippedPack `json:"shipped"`
	// Base is the connection's rule id base, which an install uses.
	Base      int            `json:"base_rule_id"`
	Installed *InstalledView `json:"installed"`
	// UpdateAvailable: the shipped pack is newer than the installed one.
	UpdateAvailable bool `json:"update_available"`
	// Run is the run in work or the last one, with its stages; null before
	// the first. Running says it works now.
	Run     *PackRun `json:"run"`
	Running bool     `json:"running"`
	// Cluster: the connection's last test found that Wazuh runs as a
	// cluster. A change goes to its master, and every node loads it when
	// the admin reloads or restarts it.
	Cluster bool `json:"cluster"`
	// Interrupted: the run stopped half way, or could not put the files of
	// before back. NeoDesk's job puts them back within a minute or two of
	// the run's lease running out, and keeps trying; the run's to_restore
	// says what to do by hand meanwhile.
	Interrupted bool `json:"interrupted"`
	// Restart is a change that loads when the admin restarts the manager
	// (Wazuh before 4.13) or loads it on every node of a cluster; null when
	// none waits.
	Restart *RestartView `json:"restart"`
	// Reload says how the connection's Wazuh loads changed rules, by the
	// version its last test found: reload, restart, or unknown.
	Reload string `json:"reload"`
	// ManagerFiles are the files under the pack's names on the manager,
	// read when the status is asked for with live; null otherwise.
	ManagerFiles []ManagerFile `json:"manager_files"`
}

// ShippedPack is the pack this server ships.
type ShippedPack struct {
	Version    int      `json:"version"`
	SHA256     string   `json:"sha256"`
	MinWazuh   string   `json:"min_wazuh_version"`
	BelowWazuh string   `json:"below_wazuh_version"`
	Files      []string `json:"files"`
	Vectors    int      `json:"vector_count"`
	// Checks is how many events an install sends through logtest.
	Checks int `json:"check_count"`
}

// InstalledView is the installed pack as the routes answer it.
type InstalledView struct {
	Version int        `json:"version"`
	SHA256  string     `json:"sha256"`
	Base    int        `json:"base_rule_id"`
	Files   []PackFile `json:"files"`
	Partial []string   `json:"partial"`
	Missing []string   `json:"missing_lists"`
	// WorkersMissing are the lists workers of a cluster don't declare:
	// they skip the rules that need them
	WorkersMissing []NodeLists     `json:"workers_missing_lists"`
	InstalledAt    httpx.MilliTime `json:"installed_at"`
	InstalledBy    string          `json:"installed_by"`
}

// RestartView is a change that waits for the admin's restart.
type RestartView struct {
	Operation   string          `json:"operation"`
	RunID       string          `json:"run_id"`
	LastWriteAt httpx.MilliTime `json:"last_write_at"`
	Command     string          `json:"command"`
	// Loaded is loaded once analysisd started after the change's last
	// write, waiting before, unknown when its start can't be read.
	Loaded string `json:"loaded"`
	// Nodes are the nodes of a cluster with the same for each; empty for a
	// single manager
	Nodes []NodeLoaded `json:"nodes"`
}

// ManagerFile is a file under one of the pack's names on the manager.
type ManagerFile struct {
	Name  string   `json:"name"`
	Kind  FileKind `json:"kind"`
	Owner string   `json:"owner"`
}

// leaseHolder is the token holding the pack lease now, "" when none.
func leaseHolder(ctx context.Context, db *store.DB) string {
	var token string
	err := db.QueryRow(ctx, `SELECT token FROM wazuh_pack_lease WHERE name = ? AND until_ms >= `+dbNow(db), packLeaseName).Scan(&token)
	if err != nil {
		return ""
	}
	return token
}

// liveRead is how long the live status waits for each of the pack's files.
// Someone waits for the answer, so a manager that doesn't answer gets less
// time than in the background.
const liveRead = 10 * time.Second

// PackStatus reads a connection's pack state. With live it also reads the
// files under the pack's names from Wazuh (one request each) and says
// whose they are; the first one it can't read is a *RequestError. A change that waits for a restart costs one request,
// analysisd's start time, on a cluster one per node. Once the restart is confirmed, later reads
// use the saved state without calling the manager again.
func (s *Service) PackStatus(ctx context.Context, id string, live bool) (*PackStatus, error) {
	c, err := loadConnection(ctx, s.o.DB, id)
	if err != nil {
		return nil, err
	}
	if err := orgGone(ctx, s.o.DB, c); err != nil {
		return nil, err
	}
	p, err := s.packOf(c.PackBase)
	if err != nil {
		return nil, err
	}
	checks, err := spotChecks(p)
	if err != nil {
		return nil, err
	}
	st := &PackStatus{Base: c.PackBase, Reload: "unknown",
		Shipped: ShippedPack{Version: p.Version, SHA256: p.SHA256, MinWazuh: pack.MinWazuh, BelowWazuh: pack.BelowWazuh,
			Files: []string{}, Checks: len(checks)}}
	if rec := c.PackRun; rec != nil {
		run := rec.view(c.PackAudit == rec.ID)
		st.Run = &run
		holder := ""
		if rec.End == nil {
			holder = leaseHolder(ctx, s.o.DB)
		}
		st.Running = rec.End == nil && holder != "" && holder == rec.Lease
	}
	st.Interrupted = !st.Running && packInWork(c)
	st.Cluster = c.ClusterName != ""
	for _, f := range p.Files {
		if f.Dir != "" {
			st.Shipped.Files = append(st.Shipped.Files, f.Name)
		}
		if f.Kind == pack.Vectors {
			st.Shipped.Vectors = bytes.Count(f.Data, []byte("\n"))
		}
	}
	if v, ok := ParseVersion(c.Version); ok {
		st.Reload = "restart"
		if clientForVersion(v).CanReload(v) {
			st.Reload = "reload"
		}
	}
	if in := c.Pack.Installed; in != nil {
		st.Installed = &InstalledView{Version: in.Version, SHA256: in.SHA256, Base: in.Base, Files: in.Files, Partial: in.Partial,
			Missing: in.Missing, InstalledAt: httpx.MilliTime(in.InstalledMS), InstalledBy: in.InstalledBy}
		if st.Installed.Files == nil {
			st.Installed.Files = []PackFile{}
		}
		if st.Installed.Partial == nil {
			st.Installed.Partial = []string{}
		}
		if st.Installed.WorkersMissing = in.WorkersMissing; st.Installed.WorkersMissing == nil {
			st.Installed.WorkersMissing = []NodeLists{}
		}
		if st.Installed.Missing == nil {
			st.Installed.Missing = []string{}
		}
		st.UpdateAvailable = in.Version < p.Version
	}
	var cl *v4
	client := func() (*v4, error) {
		if cl == nil {
			cl, err = s.client(c, s.tokens)
		}
		return cl, err
	}
	if w := c.Pack.Restart; w != nil {
		st.Restart = &RestartView{Operation: w.Operation, RunID: w.RunID, LastWriteAt: httpx.MilliTime(w.LastWriteMS), Command: w.Command, Loaded: "unknown", Nodes: []NodeLoaded{}}
		if cl, err := client(); err == nil {
			// A manager that doesn't answer leaves it unknown; the page
			// asks again
			rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			reloaded := len(w.Reloaded)
			st.Restart.Loaded, st.Restart.Nodes = changeLoaded(rctx, cl, w)
			cancel()
			if !packInWork(c) && (st.Restart.Loaded == "loaded" || len(w.Reloaded) > reloaded) {
				if st.Restart.Loaded == "loaded" {
					w = nil
				}
				if err := s.saveRestart(ctx, c, w); err != nil {
					return nil, err
				}
			}
		}
	}
	if live {
		cl, err := client()
		if err != nil {
			return nil, err
		}
		st.ManagerFiles = []ManagerFile{}
		for _, f := range p.Files {
			kind, ok := fileKindOfDir(f.Dir)
			if !ok {
				continue
			}
			lctx, cancel := context.WithTimeout(ctx, s.liveRead)
			data, found, err := cl.ReadFile(lctx, kind, f.Name)
			cancel()
			if err != nil {
				return nil, err
			}
			mf := ManagerFile{Name: f.Name, Kind: kind, Owner: OwnerNone}
			switch {
			case kind == FileLists && found:
				mf.Owner = OwnerAdmin
			case kind != FileLists:
				mf.Owner, _ = ownerOf(f.Name, data, found)
			}
			st.ManagerFiles = append(st.ManagerFiles, mf)
		}
	}
	return st, nil
}

// A pack run can start or finish while the status request is on the manager.
// Change only the record we read, and leave the state to a run that holds
// the lease but hasn't saved its progress yet. w is the change that still
// waits, nil once it is loaded.
func (s *Service) saveRestart(ctx context.Context, c *Connection, w *PendingRestart) error {
	db := s.o.DB
	state := c.Pack
	state.Restart = w
	_, err := db.Exec(ctx, `UPDATE wazuh_connections SET pack_state = ?
		WHERE id = ? AND pack_state = ? AND pack_run = ? AND NOT EXISTS (
			SELECT 1 FROM wazuh_pack_lease WHERE name = ? AND connection_id = ? AND until_ms >= `+dbNow(db)+`
		)`, packJSON(state), c.ID, c.packStateJSON, c.packRunJSON, packLeaseName, c.ID)
	return err
}
