package system

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

const (
	// topCount is how many processes the list has.
	topCount = 15
	// clockTicks is USER_HZ, the unit of the times in /proc/<pid>/stat:
	// 100 a second wherever Go runs.
	clockTicks = 100
)

// readProcesses reads the processes from /proc, as ps does, which not
// every image has: the topCount with the largest share of one core since
// they started. uptime is the seconds since the machine started.
func readProcesses(proc fs.FS, uptime float64) ([]process, error) {
	entries, err := fs.ReadDir(proc, ".")
	if err != nil {
		return nil, err
	}
	type found struct {
		pid, comm   string
		cpu, memory float64
	}
	var all []found
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := fs.ReadFile(proc, e.Name()+"/stat")
		if err != nil {
			continue // it ended meanwhile
		}
		// pid (comm) state ...: comm may hold spaces and brackets
		text := string(raw)
		start, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
		if start < 0 || end < start {
			continue
		}
		stat := strings.Fields(text[end+1:])
		if len(stat) < 22 {
			continue
		}
		n := func(i int) float64 { return parseFloat(stat[i]) }
		p := found{pid: e.Name(), comm: text[start+1 : end], memory: n(21) * float64(os.Getpagesize())}
		if age := uptime - n(19)/clockTicks; age > 0 {
			p.cpu = math.Round((n(11)+n(12))/clockTicks/age*1000) / 10
		}
		all = append(all, p)
	}
	if len(all) == 0 {
		return nil, errors.New("no process in /proc")
	}
	slices.SortStableFunc(all, func(a, b found) int {
		switch {
		case a.cpu > b.cpu:
			return -1
		case a.cpu < b.cpu:
			return 1
		}
		return 0
	})
	out := []process{}
	for _, p := range all[:min(topCount, len(all))] {
		// a process of the kernel has no command line
		raw, _ := fs.ReadFile(proc, p.pid+"/cmdline")
		name := trim(httpx.DecodeUTF8([]byte(strings.ReplaceAll(string(raw), "\x00", " "))))
		if name == "" {
			name = "[" + httpx.DecodeUTF8([]byte(p.comm)) + "]"
		}
		cpu := p.cpu
		out = append(out, process{Name: jsText(substring(name, 64)), CPUPercent: &cpu, MemoryBytes: p.memory})
	}
	return out, nil
}
