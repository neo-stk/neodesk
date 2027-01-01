package cdapstudio

import (
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

// maxFlowBytes is the longest flow JSON that is stored, in bytes: the
// limit of a request body. A flow sent as text cannot be longer; one sent
// as a JSON value can, when its numbers grow as they are written out
// again (1e20 is stored as 21 digits).
const maxFlowBytes = 2_000_000

// maxExportFlowBytes is the most bytes a flow may take in its export,
// where it is written with two spaces per level: deep nesting makes that
// many times its stored length, so a flow over it is refused when it is
// stored and is not exported.
const maxExportFlowBytes = 8 << 20

// exportTooLarge reports whether the flow, one level into the export file,
// takes more than maxExportFlowBytes there.
func exportTooLarge(flow jsjson.Value) bool {
	return indentedLen(stringify(flow), 1, maxExportFlowBytes) > maxExportFlowBytes
}

const (
	notFound    = "Flow not found"
	invalidJSON = "Invalid flow JSON"
)

// flowTooLarge refuses a flow over maxFlowBytes.
var flowTooLarge = "Flow data too large (max " + humanize.System(time.UTC).Bytes(maxFlowBytes) + ")"

type flowList struct {
	Success bool         `json:"success"`
	Flows   []listedFlow `json:"flows"`
}

type oneFlow struct {
	Success bool  `json:"success"`
	Flow    *flow `json:"flow"`
}

type created struct {
	Success bool   `json:"success"`
	ID      string `json:"id"`
}

type deployed struct {
	Success bool   `json:"success"`
	Status  string `json:"status"`
}

// failed logs why a route could not answer and sends 500 with the
// route's own message.
func (h *handlers) failed(w http.ResponseWriter, r *http.Request, what string, err error, message string) {
	h.log.Error("[cdap-studio] "+what+":", err)
	kit.Fail(w, r, http.StatusInternalServerError, message)
}

// mayAccess reports whether the account may see and change the flow: a
// super admin any (an API token only when it carries all of the account's
// permissions), everyone else their own.
func mayAccess(r *http.Request, user *session.User, f *flow) bool {
	return user != nil && (access.IsSuperAdminRole(user.Role) && kit.RoleTrusted(r) || string(f.CreatedBy) == user.Username)
}

// flowOfAccount loads the flow of the address for an account that may see
// and change it. For any other account, and for an id that names no flow,
// it answers 404 and returns nil, so the flow of somebody else reads like
// one that does not exist.
func (h *handlers) flowOfAccount(w http.ResponseWriter, r *http.Request) (*flow, error) {
	f, err := getFlow(r.Context(), h.db, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if f == nil || !mayAccess(r, kit.User(r), f) {
		kit.Fail(w, r, http.StatusNotFound, notFound)
		return nil, nil
	}
	return f, nil
}

// flowText turns the flow_json of a request into the text that is
// stored: a string as it is, anything else written out as JSON, and {}
// for nothing. problem is the message for the client when the text is
// too long or not JSON.
func flowText(value middleware.Value) (text, problem string) {
	if s, isString := value.Str(); isString {
		text = s
	} else {
		text = "{}"
		if value.Truthy() {
			parsed, err := parseJSON(string(value.Raw()))
			if err != nil {
				return "", invalidJSON
			}
			text = stringify(parsed)
		}
	}
	if len(text) > maxFlowBytes {
		return "", flowTooLarge
	}
	parsed, err := parseJSON(text)
	if err != nil {
		return "", invalidJSON
	}
	if exportTooLarge(parsed) {
		return "", flowTooLarge
	}
	return text, ""
}

// trimmed is value.trim() for a string, and "" with false for anything
// else.
func trimmed(value middleware.Value) (string, bool) {
	s, isString := value.Str()
	if !isString {
		return "", false
	}
	return strings.TrimFunc(s, httpx.IsJSSpace), true
}

// firstUnits is s.slice(0, n): the first n characters as JavaScript
// counts them.
func firstUnits(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

// description is the description of a request: trimmed and cut to 500
// characters, "" when it is no string.
func description(value middleware.Value) string {
	text, _ := trimmed(value)
	return firstUnits(text, 500)
}

// newID makes the id of a new flow: 8 random bytes in hex.
func (h *handlers) newID() (string, error) {
	id := make([]byte, 8)
	if _, err := io.ReadFull(h.random, id); err != nil {
		return "", err
	}
	return hex.EncodeToString(id), nil
}

// store saves a new flow for the signed-in account and answers its id.
func (h *handlers) store(w http.ResponseWriter, r *http.Request, name, description, text string) error {
	user := kit.User(r)
	if user == nil {
		return errors.New("the session has no user")
	}
	id, err := h.newID()
	if err != nil {
		return err
	}
	if err := createFlow(r.Context(), h.db, id, name, description, text, user.Username, h.now()); err != nil {
		return err
	}
	kit.JSON(w, r, http.StatusOK, created{Success: true, ID: id})
	return nil
}

// list answers GET /api/cdap-studio/flows: the flows without their JSON,
// all of them for a super admin and the account's own for everyone else.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	var owner *string
	if user := kit.User(r); user != nil && !(access.IsSuperAdminRole(user.Role) && kit.RoleTrusted(r)) {
		owner = &user.Username
	}
	flows, err := listFlows(r.Context(), h.db, owner)
	if err != nil {
		h.failed(w, r, "list flows", err, "Failed to list flows")
		return
	}
	kit.JSON(w, r, http.StatusOK, flowList{Success: true, Flows: flows})
}

// get answers GET /api/cdap-studio/flows/{id} with the whole flow.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	f, err := h.flowOfAccount(w, r)
	if err != nil {
		h.failed(w, r, "get flow", err, "Failed to get flow")
		return
	}
	if f == nil {
		return
	}
	kit.JSON(w, r, http.StatusOK, oneFlow{Success: true, Flow: f})
}

// create answers POST /api/cdap-studio/flows with the body
// {"name", "description", "flow_json"}. flow_json may be JSON text or the
// JSON value itself.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	name, _ := trimmed(body.Get("name"))
	if name == "" || jsjson.Length(name) > 100 {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_flow_name", nil))
		return
	}
	text, problem := flowText(body.Get("flow_json"))
	if problem == "" {
		problem = oldFlowRefusal(text)
	}
	if problem != "" {
		kit.Fail(w, r, http.StatusBadRequest, problem)
		return
	}
	if err := h.store(w, r, name, description(body.Get("description")), text); err != nil {
		h.failed(w, r, "create flow", err, "Failed to create flow")
	}
}

// update answers PUT /api/cdap-studio/flows/{id}. What the body leaves
// out keeps its value; so does a name that is empty or no string.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	existing, err := h.flowOfAccount(w, r)
	if err != nil {
		h.failed(w, r, "update flow", err, "Failed to update flow")
		return
	}
	if existing == nil {
		return
	}
	text := string(existing.FlowJSON)
	if value := body.Get("flow_json"); value.Exists() {
		var problem string
		if text, problem = flowText(value); problem == "" {
			problem = oldFlowRefusal(text)
		}
		if problem != "" {
			kit.Fail(w, r, http.StatusBadRequest, problem)
			return
		}
	}
	name := string(existing.Name)
	if given, _ := trimmed(body.Get("name")); given != "" {
		name = firstUnits(given, 100)
	}
	about := string(existing.Description)
	if value := body.Get("description"); value.Exists() {
		about = description(value)
	}
	if err := updateFlow(r.Context(), h.db, string(existing.ID), name, about, text, h.now()); err != nil {
		h.failed(w, r, "update flow", err, "Failed to update flow")
		return
	}
	kit.OK(w, r, nil)
}

// remove answers DELETE /api/cdap-studio/flows/{id}.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	existing, err := h.flowOfAccount(w, r)
	if err == nil && existing != nil {
		err = deleteFlow(r.Context(), h.db, string(existing.ID))
	}
	if err != nil {
		h.failed(w, r, "delete flow", err, "Failed to delete flow")
		return
	}
	if existing != nil {
		kit.OK(w, r, nil)
	}
}

// deploy answers POST /api/cdap-studio/flows/{id}/deploy: it marks the
// flow as deployed. Nothing is started.
func (h *handlers) deploy(w http.ResponseWriter, r *http.Request) {
	existing, err := h.flowOfAccount(w, r)
	if err == nil && existing != nil {
		err = setFlowStatus(r.Context(), h.db, string(existing.ID), "deployed", h.now())
	}
	if err != nil {
		h.failed(w, r, "deploy flow", err, "Failed to deploy flow")
		return
	}
	if existing != nil {
		kit.JSON(w, r, http.StatusOK, deployed{Success: true, Status: "deployed"})
	}
}

// test answers POST /api/cdap-studio/flows/{id}/test with a dry run: one
// made-up result per node of the flow, and the numbers of nodes and
// wires. Nothing of the flow runs.
func (h *handlers) test(w http.ResponseWriter, r *http.Request) {
	f, err := h.flowOfAccount(w, r)
	if err != nil {
		h.failed(w, r, "test flow", err, "Failed to test flow")
		return
	}
	if f == nil {
		return
	}
	data, err := parseJSON(string(f.FlowJSON))
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, invalidJSON)
		return
	}
	kit.JSON(w, r, http.StatusOK, dryRun(data))
}

// dryRunAnswer is the answer of a test run. What a node doesn't have is left
// out.
type dryRunAnswer struct {
	Success   bool           `json:"success"`
	Results   []dryRunResult `json:"results"`
	NodeCount int            `json:"node_count"`
	WireCount int            `json:"wire_count"`
}

type dryRunResult struct {
	NodeID   jsjson.Value `json:"node_id,omitzero"`
	NodeType jsjson.Value `json:"node_type,omitzero"`
	Label    jsjson.Value `json:"label,omitzero"`
	Status   string       `json:"status"`
	Output   dryRunOutput `json:"output"`
}

type dryRunOutput struct {
	Simulated bool          `json:"_simulated"`
	Value     jsjson.Quoted `json:"value"`
}

// dryRun builds the answer of a test run from the parsed flow. nodes and
// wires count only when they are lists; anything else counts as an empty
// list. A node that is no object, or whose type cannot be written as text,
// gets no result; node_count still counts it.
func dryRun(data jsjson.Value) dryRunAnswer {
	nodes := data.Get("nodes").Items()
	answer := dryRunAnswer{Success: true, Results: []dryRunResult{}, NodeCount: len(nodes), WireCount: len(data.Get("wires").Items())}
	for _, node := range nodes {
		kind := node.Get("type")
		text, err := kind.Text()
		if node.Kind() != jsjson.Object || err != nil {
			continue
		}
		answer.Results = append(answer.Results, dryRunResult{NodeID: node.Get("id"), NodeType: kind, Label: node.Get("label").Or(kind), Status: "ok",
			Output: dryRunOutput{Simulated: true, Value: jsjson.Quoted("Mock data from " + text)}})
	}
	return answer
}

// exported is a .bdflow file. Version 2.0 (NeoDesk 4.0.0) names its
// members and the flow's in snake_case; importing an older file is
// refused (oldFlowName).
type exported struct {
	Version     string        `json:"version"`
	Format      string        `json:"format"`
	Name        jsjson.Quoted `json:"name"`
	Description jsjson.Quoted `json:"description"`
	Flow        jsjson.Value  `json:"flow"`
	ExportedAt  string        `json:"exported_at"`
	ExportedBy  jsjson.Quoted `json:"exported_by"`
}

// export answers GET /api/cdap-studio/flows/{id}/export with the flow as
// a .bdflow file: JSON with two spaces of indentation, named after the
// flow with everything but letters, digits, _ and - replaced by _. The
// file is never compressed.
func (h *handlers) export(w http.ResponseWriter, r *http.Request) {
	f, err := h.flowOfAccount(w, r)
	if err != nil {
		h.failed(w, r, "export flow", err, "Failed to export flow")
		return
	}
	if f == nil {
		return
	}
	data, err := parseJSON(string(f.FlowJSON))
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, invalidJSON)
		return
	}
	if exportTooLarge(data) {
		kit.Fail(w, r, http.StatusBadRequest, flowTooLarge)
		return
	}
	user := kit.User(r)
	if user == nil {
		h.failed(w, r, "export flow", errors.New("the session has no user"), "Failed to export flow")
		return
	}
	file, err := indented(exported{Version: "2.0", Format: "bdflow", Name: f.Name, Description: f.Description, Flow: data,
		ExportedAt: httpx.ISOTime(h.now()), ExportedBy: jsjson.Quoted(user.Username)})
	if err != nil {
		h.failed(w, r, "export flow", err, "Failed to export flow")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName(string(f.Name))+`.bdflow"`)
	httpx.WriteBody(w, r, http.StatusOK, "application/json; charset=utf-8", file)
}

// fileName replaces every character of a flow's name that is not a
// letter, a digit, _ or - by _. A character outside the basic plane
// becomes two.
func fileName(name string) string {
	return strings.ReplaceAll(httpx.SafeFileName(name), ".", "_")
}

// importFlow answers POST /api/cdap-studio/flows/import with the body of
// a .bdflow file: {"name", "description", "flow"}. A file a version
// before 4.0.0 exported (exportedAt, or a flow with the old camelCase
// names) is refused. The flow has to be an
// object or a list; a file without a name becomes "Imported Flow".
func (h *handlers) importFlow(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	data := body.Get("flow")
	if kind := data.Kind(); kind != middleware.KindObject && kind != middleware.KindArray {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_bdflow_format", nil))
		return
	}
	text, problem := flowText(data)
	if problem != "" {
		kit.Fail(w, r, http.StatusBadRequest, problem)
		return
	}
	if body.Get("exportedAt").Kind() != middleware.KindUndefined || oldFlowName.MatchString(text) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.bdflow_before_400", nil))
		return
	}
	name, _ := trimmed(body.Get("name"))
	if name == "" {
		name = "Imported Flow"
	}
	if err := h.store(w, r, firstUnits(name, 100), description(body.Get("description")), text); err != nil {
		h.failed(w, r, "import flow", err, "Failed to import flow")
	}
}

// templates answers GET /api/cdap-studio/templates.
func (h *handlers) templates(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSONBytes(w, r, http.StatusOK, templates)
}

// oldFlowName is a member a flow had before NeoDesk 4.0.0 named it in
// snake_case: the wires' ports and the nodes' settings.
var oldFlowName = regexp.MustCompile(`"(fromPort|toPort|authToken|bodyTemplate|bufferSize|commandType|dataType|deviceId|fieldMapping|jmesPath|payloadTemplate|serialPort|slaveId|unitId|valueField|widgetId)"\s*:`)

// oldFlowRefusal is the refusal of a flow that names a wire's port or a
// node's setting as before 4.0.0 (renamed.StudioFlow), "" when it names
// none.
func oldFlowRefusal(text string) string {
	found := map[string]bool{}
	for _, m := range oldFlowName.FindAllStringSubmatch(text, -1) {
		found[m[1]] = true
	}
	return renamed.Refusal(renamed.StudioFlow, func(name string) bool { return found[name] })
}
