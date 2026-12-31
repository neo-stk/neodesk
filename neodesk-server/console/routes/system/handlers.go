package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/servermgmt"
)

// The commands of the widgets, as the old routes ran them.
const (
	processCommand = `powershell -NoProfile -Command "Get-Process | Sort-Object CPU -Descending | Select-Object -First 15 | ForEach-Object { $_.ProcessName + '|' + $_.WorkingSet64 }"`
	dockerCommand  = `docker ps -a --format "{{.Names}}|{{.Image}}|{{.State}}|{{.Status}}|{{.Ports}}" 2>/dev/null`
)

const (
	shortTimeout = 5 * time.Second
	longTimeout  = 10 * time.Second
)

// plainError is the error answer of this group: {"error":"..."} without
// the "success" member the rest of the console sends.
type plainError struct {
	Error string `json:"error"`
}

// process is one process of the list. CPUPercent is its share of one
// core as ps reports it, null on Windows, whose Get-Process gives CPU
// seconds instead.
type process struct {
	Name        jsText   `json:"name"`
	CPUPercent  *float64 `json:"cpu_percent"`
	MemoryBytes float64  `json:"memory_bytes"`
}

type disk struct {
	Mount      jsText  `json:"mount"`
	Name       jsText  `json:"name,omitempty"`
	TotalBytes float64 `json:"total_bytes"`
	UsedBytes  float64 `json:"used_bytes"`
	FreeBytes  float64 `json:"free_bytes"`
}

// systemInfo is the answer of info. ProcessesError and DisksError say why
// a list could not be read.
type systemInfo struct {
	Processes      []process   `json:"processes"`
	ProcessesError string      `json:"processes_error,omitempty"`
	Disks          []disk      `json:"disks"`
	DisksError     string      `json:"disks_error,omitempty"`
	Node           ProcessInfo `json:"node"`
}

// info answers GET /api/system/info: the processes that use the most CPU,
// the disks, and the console's own process under the key "node". The
// processes, whose command lines show what other services run with, are
// for an account with server.config; the list is empty for the others.
func (h *handlers) info(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	result := systemInfo{Processes: []process{}, Disks: []disk{}}
	if h.linux || h.win {
		if kit.HasPermission(r, "server.config") {
			processes, err := h.processes(ctx)
			if err != nil {
				h.log.Error("read the processes:", err)
				result.ProcessesError = err.Error()
			} else {
				result.Processes = processes
			}
		}
		disks, err := h.o.Disks(ctx)
		if err != nil {
			h.log.Error("read the disks:", err)
			result.DisksError = err.Error()
		}
		result.Disks = h.shownDisks(disks)
	}
	result.Node = h.o.Process()
	kit.JSON(w, r, http.StatusOK, result)
}

// processes are the processes that use the most CPU.
func (h *handlers) processes(ctx context.Context) ([]process, error) {
	if h.linux {
		return h.o.Processes()
	}
	out, err := h.o.Run(ctx, processCommand, longTimeout)
	if err != nil {
		return nil, fmt.Errorf("powershell: %w", err)
	}
	return parseGetProcess(httpx.DecodeUTF8([]byte(out))), nil
}

// shownDisks leaves out the file systems of the kernel and ones under one
// megabyte.
func (h *handlers) shownDisks(all []servermgmt.Disk) []disk {
	out := []disk{}
	for _, d := range all {
		skip := d.Size < megabyte
		for _, folder := range []string{"/dev", "/sys", "/proc", "/run", "/snap"} {
			skip = skip || d.Mount == folder || strings.HasPrefix(d.Mount, folder+"/")
		}
		if skip {
			continue
		}
		shown := disk{Mount: jsText(d.Mount), TotalBytes: float64(d.Size), UsedBytes: float64(d.Used), FreeBytes: float64(d.Size - d.Used)}
		if h.win {
			shown.Name = shown.Mount
		}
		out = append(out, shown)
	}
	return out
}

// parseGetProcess reads name|bytes lines: the working set of each.
func parseGetProcess(raw string) []process {
	out := []process{}
	for _, line := range strings.Split(raw, "\n") {
		parts := strings.Split(trim(line), "|")
		if len(parts) >= 2 {
			out = append(out, process{Name: jsText(parts[0]), MemoryBytes: parseFloat(parts[1])})
		}
	}
	return out
}

type logAnswer struct {
	Source any      `json:"source"`
	Lines  []jsText `json:"lines"`
}

// noJournal is what journalctl prints for a unit without entries.
const noJournal = "-- No entries --"

// logs answers GET /api/logs/recent?source=go|console&limit=50: the last
// lines of the server's or the console's log, at most 200, from the
// journal, on Windows from the service's log file, or else from what the
// process logged since its start. The server and the console are one
// process and share the last two. A limit below 1 is the default of 50.
// Any source but "go" is the console's log, and the source goes back as it
// came. A limit that cannot be read as text (limit[toString]=1) is
// answered with 500.
func (h *handlers) logs(w http.ResponseWriter, r *http.Request) {
	var source any = "console"
	if given := queryValue(r.URL.RawQuery, "source"); given != nil && given != "" {
		source = given
	}
	limitText, ok := queryText(r.URL.RawQuery, "limit")
	if !ok {
		kit.JSON(w, r, http.StatusInternalServerError, plainError{"Failed to read logs"})
		return
	}
	limit := logLimit(limitText)
	n := numberText(limit)
	server := source == "go"

	var lines []string
	if h.linux {
		command := "journalctl -u neodesk-console --no-pager -n " + n + " --output=short-iso 2>/dev/null"
		if server {
			command = "journalctl -u neodesk-server --no-pager -n " + n + " --output=short-iso 2>/dev/null || journalctl -u neodesk-go --no-pager -n " + n + " --output=short-iso 2>/dev/null"
		}
		if raw := h.run(r.Context(), command, shortTimeout); raw != "" && raw != noJournal {
			lines = strings.Split(raw, "\n")
		}
	}
	if len(lines) == 0 && h.o.LogFile != "" {
		tail, err := h.tail(h.o.LogFile, int(limit))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			kit.JSON(w, r, http.StatusInternalServerError, plainError{"Failed to read logs"})
			return
		}
		lines = lastLines(tail, limit)
	}
	if len(lines) == 0 {
		lines = h.o.RecentLog(int(limit))
	}
	answer := logAnswer{Source: source, Lines: []jsText{}}
	if text, ok := source.(string); ok {
		answer.Source = jsText(text)
	}
	for _, line := range lines {
		if trim(line) != "" {
			answer.Lines = append(answer.Lines, jsText(line))
		}
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// logLimit is the number of log lines a limit asks for: at most 200, and
// 50 for a limit below 1 or without digits.
func logLimit(text string) float64 {
	if limit := math.Min(parseIntOr(text, 50), 200); limit >= 1 {
		return limit
	}
	return 50
}

const (
	tailBlock = 64 << 10
	tailMax   = 8 << 20
)

// tail is the end of a log file split into lines: at least the last
// limit+1 lines (the first of them may be cut), read backwards in blocks
// of 64 KiB, at most 8 MiB. Where the read did not reach the start of the
// file, its first line, which may be cut, is left out.
func (h *handlers) tail(path string, limit int) ([]string, error) {
	f, err := h.o.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("find the end of %s: %w", path, err)
	}
	var buf []byte
	pos := size
	for pos > 0 && bytes.Count(buf, []byte{'\n'}) <= limit && len(buf) < tailMax {
		n := min(int64(tailBlock), pos)
		pos -= n
		block := make([]byte, n)
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek in %s: %w", path, err)
		}
		if _, err := io.ReadFull(f, block); err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		buf = append(block, buf...)
	}
	lines := strings.Split(httpx.DecodeUTF8(buf), "\n")
	if pos > 0 {
		lines = lines[1:]
	}
	return lines, nil
}

// lastLines is the last limit lines, limit at least 1.
func lastLines(lines []string, limit float64) []string {
	if start := float64(len(lines)) - limit; start > 0 {
		return lines[int(start):]
	}
	return lines
}

type container struct {
	Name   jsText `json:"name"`
	Image  jsText `json:"image"`
	State  jsText `json:"state"`
	Status jsText `json:"status"`
	Ports  jsText `json:"ports"`
}

type containerList struct {
	Containers []container `json:"containers"`
	Available  bool        `json:"available"`
}

// containers answers GET /api/docker/containers: what docker ps -a lists.
// Without docker the list is empty and "available" is false.
func (h *handlers) containers(w http.ResponseWriter, r *http.Request) {
	raw := h.run(r.Context(), dockerCommand, longTimeout)
	answer := containerList{Containers: []container{}, Available: raw != ""}
	if raw != "" {
		for _, line := range strings.Split(raw, "\n") {
			if trim(line) == "" {
				continue
			}
			parts := append(strings.Split(line, "|"), "", "", "", "")
			answer.Containers = append(answer.Containers, container{jsText(parts[0]), jsText(parts[1]), jsText(parts[2]), jsText(parts[3]), jsText(parts[4])})
		}
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// allowedCommands are the commands the runner takes, word for word.
var allowedCommands = []string{
	"uptime", "date", "hostname", "whoami", "df -h", "free -m",
	"uname -a", "cat /etc/os-release", "systemctl status neodesk-server",
	"systemctl status neodesk-console", "docker ps", "docker stats --no-stream",
	"ip addr", "ss -tlnp", "netstat -tlnp", "top -bn1 | head -20",
}

type execAnswer struct {
	Output  jsText `json:"output"`
	Command string `json:"command"`
}

// exec answers POST /api/system/exec with the body {"command":"uptime"}:
// it runs one of the allowed commands and sends what it printed. A
// command that fails or prints nothing gives "(no output)".
func (h *handlers) exec(w http.ResponseWriter, r *http.Request) {
	command, ok := kit.Body(r).String("command")
	if !ok || command == "" {
		kit.JSON(w, r, http.StatusBadRequest, plainError{"Command is required"})
		return
	}
	trimmed := trim(command)
	allowed := false
	for _, candidate := range allowedCommands {
		allowed = allowed || candidate == trimmed
	}
	if !allowed {
		kit.JSON(w, r, http.StatusForbidden, plainError{"Command not in allowed list. Allowed: " + strings.Join(allowedCommands, ", ")})
		return
	}
	output := h.run(r.Context(), trimmed, longTimeout)
	if output == "" {
		output = "(no output)"
	}
	kit.JSON(w, r, http.StatusOK, execAnswer{Output: jsText(output), Command: trimmed})
}

const (
	speedTestDefault = 1_000_000
	speedTestMax     = 10_000_000
	speedTestChunk   = 65536
)

// speedTest answers GET /api/speed-test?size=1000000 with that many
// bytes "B", at most 10 MB, for the client to time the download. A size
// below 1 is the default of 1 MB.
func (h *handlers) speedTest(w http.ResponseWriter, r *http.Request) {
	sizeText, _ := queryText(r.URL.RawQuery, "size")
	size := int64(math.Min(parseIntOr(sizeText, speedTestDefault), speedTestMax))
	if size < 1 {
		size = speedTestDefault
	}
	header := w.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Length", strconv.FormatInt(size, 10))
	header.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	chunk := []byte(strings.Repeat("B", speedTestChunk))
	for remaining := size; remaining > 0; {
		n := min(remaining, speedTestChunk)
		if _, err := w.Write(chunk[:n]); err != nil {
			return
		}
		remaining -= n
	}
}
