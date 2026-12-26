package ndcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// buildRequest turns a command and its options into a request. stdin
// gives the values of --<secret>-stdin, one line each.
func buildRequest(cmd *Command, o *options, stdin io.Reader) (request, error) {
	req := request{method: cmd.Method(), query: url.Values{}}
	if req.method == "ALL" {
		req.method = "POST"
	}
	// Path arguments, in order
	params := pathParams(cmd.Path())
	if len(o.positional) < len(params) {
		var missing []string
		for _, a := range cmd.Args[len(o.positional):] {
			missing = append(missing, "<"+a.Name+">")
		}
		return req, usagef("%s needs %s; see: neodesk %s --help", cmd.Name, strings.Join(missing, " "), cmd.Name)
	}
	if len(o.positional) > len(params) {
		return req, usagef("%s takes %d argument(s), got %d: %s", cmd.Name, len(params), len(o.positional), strings.Join(o.positional, " "))
	}
	path := cmd.Path()
	for i, name := range params {
		value := o.positional[i]
		if value == "" {
			return req, usagef("<%s> is empty", name)
		}
		// A proxy that cleans paths would turn x/.. into another route
		for _, part := range strings.Split(value, "/") {
			if part == "." || part == ".." {
				return req, usagef("<%s> cannot be or hold %q", name, part)
			}
		}
		// Each filled parameter leaves the pattern: the next is the first
		param := paramRe.FindString(path)
		escaped := url.PathEscape(value)
		if strings.HasSuffix(param, "...}") {
			escaped = strings.ReplaceAll(escaped, "%2F", "/")
		}
		path = strings.Replace(path, param, escaped, 1)
	}
	req.path = path

	// Secrets from standard input, one line each, in the order given
	if len(o.fromStdin) > 0 {
		reader := pipedText(stdin)
		for _, name := range o.fromStdin {
			line, err := reader.ReadString('\n')
			line = strings.TrimRight(line, "\r\n")
			if line == "" && err != nil {
				return req, usagef("--%s-stdin: nothing on standard input", name)
			}
			o.flags[name] = append(o.flags[name], line)
		}
	}
	// Flags into the query or the body
	body := map[string]any{}
	if o.data != "" {
		raw, err := readData(o.data)
		if err != nil {
			return req, err
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return req, usagef("--data must be a JSON object: %v", err)
		}
	}
	for _, f := range cmd.Flags {
		values, given := o.flags[f.Name]
		if !given {
			if f.Required {
				return req, usagef("%s needs --%s; see: neodesk %s --help", cmd.Name, f.Name, cmd.Name)
			}
			continue
		}
		value := values[len(values)-1]
		if len(f.Enum) > 0 && !contains(f.Enum, value) {
			return req, usagef("--%s takes one of: %s", f.Name, strings.Join(f.Enum, ", "))
		}
		if f.In == "query" {
			for _, v := range values {
				req.query.Add(f.Key(), v)
			}
			continue
		}
		typed, err := typedValue(f, values)
		if err != nil {
			return req, err
		}
		body[f.Key()] = typed
	}
	for _, q := range o.queries {
		req.query.Add(q.key, q.value)
	}
	for _, f := range o.fields {
		body[f.key] = f.value
	}
	for _, f := range o.rawFields {
		var v any
		if err := json.Unmarshal([]byte(f.value), &v); err != nil {
			return req, usagef("-F %s: %q is not JSON (use -f for text)", f.key, f.value)
		}
		body[f.key] = v
	}
	switch {
	case cmd.Upload != "":
		if o.file == "" {
			return req, usagef("%s needs --file PATH", cmd.Name)
		}
		fields := map[string]string{}
		for k, v := range body {
			switch x := v.(type) {
			case string:
				fields[k] = x
			default:
				b, _ := json.Marshal(x)
				fields[k] = string(b)
			}
		}
		req.upload = &upload{field: cmd.Upload, path: o.file, fields: fields}
	case len(body) > 0:
		if req.method == "GET" {
			return req, usagef("%s reads only: give its options as flags or -q key=value, not as body fields", cmd.Name)
		}
		req.body = body
	case o.file != "":
		return req, usagef("%s takes no file", cmd.Name)
	}
	return req, nil
}

// pipedText reads what another program hands over on standard input, without
// the byte order mark Windows PowerShell puts in front when its console is
// in UTF-8.
func pipedText(r io.Reader) *bufio.Reader {
	reader := bufio.NewReader(r)
	if start, _ := reader.Peek(len(byteOrderMark)); string(start) == byteOrderMark {
		_, _ = reader.Discard(len(byteOrderMark))
	}
	return reader
}

const byteOrderMark = "\uFEFF"

func readData(data string) ([]byte, error) {
	switch {
	case data == "-":
		return nil, usagef("--data - is not supported; use --data @file.json")
	case strings.HasPrefix(data, "@"):
		b, err := os.ReadFile(data[1:])
		if err != nil {
			return nil, usagef("--data: %v", err)
		}
		return bytes.TrimPrefix(b, []byte(byteOrderMark)), nil
	}
	return []byte(data), nil
}

func typedValue(f Flag, values []string) (any, error) {
	value := values[len(values)-1]
	switch f.Type {
	case "int":
		n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return nil, usagef("--%s takes a whole number, got %q", f.Name, value)
		}
		return n, nil
	case "bool":
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "1", "yes", "on":
			return true, nil
		case "false", "0", "no", "off":
			return false, nil
		}
		return nil, usagef("--%s takes true or false, got %q", f.Name, value)
	case "list":
		out := []string{}
		for _, v := range values {
			for _, part := range strings.Split(v, ",") {
				if p := strings.TrimSpace(part); p != "" {
					out = append(out, p)
				}
			}
		}
		return out, nil
	case "json":
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			return nil, usagef("--%s takes JSON, got %q", f.Name, value)
		}
		return v, nil
	}
	return value, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// callCommand runs a command of the table.
func callCommand(cmd *Command, o *options, env *Env) int {
	req, err := buildRequest(cmd, o, env.Stdin)
	if err != nil {
		var u *usageError
		if errors.As(err, &u) {
			fmt.Fprintln(env.Stderr, "neodesk:", u.msg)
			return ExitUsage
		}
		fmt.Fprintln(env.Stderr, "neodesk:", err)
		return ExitFailed
	}
	c, err := connect(o, env, true)
	if err != nil {
		return reportConnError(env, err)
	}
	if cmd.Destructive && !o.yes {
		if !confirm(env, cmd, o.positional) {
			return ExitUsage
		}
	}
	if failed, err := c.mergeCurrent(context.Background(), cmd, &req); err != nil {
		return reportConnError(env, err)
	} else if failed != nil {
		return show(env, cmd, o, failed)
	}
	res, err := c.do(context.Background(), req)
	if err != nil {
		return reportConnError(env, err)
	}
	if cmd.Follow != nil && res.status == http.StatusAccepted && res.ok() {
		return follow(env, cmd, o, c, res)
	}
	return show(env, cmd, o, res)
}

// followEvery is how often a followed command reads the work's state.
var followEvery = 2 * time.Second

// follow reads the state of the work the server started (Command.Follow)
// until that work, by the id the 202 named, ended or the wait is over,
// and shows the last answer. A result among the failures, work that
// stopped half way, and a wait that ran out end the command with a
// failure; the last says how to look again.
func follow(env *Env, cmd *Command, o *options, c *conn, started *response) int {
	f := cmd.Follow
	if f.Busy != "" {
		return followBusy(env, cmd, o, c, started)
	}
	var first any
	_ = json.Unmarshal(started.body, &first)
	id, _ := valueAt(first, f.ID).(string)
	if id == "" {
		return show(env, cmd, o, started)
	}
	_, tmpl, _ := strings.Cut(f.Route, " ")
	path := tmpl
	// Each filled parameter leaves the pattern: the next is the first
	for i := range pathParams(tmpl) {
		if i < len(o.positional) {
			path = strings.Replace(path, paramRe.FindString(path), url.PathEscape(o.positional[i]), 1)
		}
	}
	deadline := time.Now().Add(time.Duration(f.Seconds) * time.Second)
	last := started
	for {
		time.Sleep(followEvery)
		res, err := c.do(context.Background(), request{method: "GET", path: path, query: url.Values{}})
		if err != nil {
			return reportConnError(env, err)
		}
		if !res.ok() {
			return show(env, cmd, o, res)
		}
		last = res
		var answer any
		if json.Unmarshal(res.body, &answer) != nil {
			return show(env, cmd, o, res)
		}
		run, _ := valueAt(answer, f.Run).(map[string]any)
		if run != nil && run["id"] == id {
			stopped, _ := valueAt(answer, f.Interrupted).(bool)
			result, _ := run["result"].(string)
			switch {
			case stopped:
				show(env, cmd, o, res)
				fmt.Fprintf(env.Stderr, "neodesk: %s stopped half way; NeoDesk puts back the files of before (see neodesk %s)\n",
					cmd.Name, strings.Join(append([]string{followCommand(cmd)}, o.positional...), " "))
				return ExitFailed
			case run["state"] == "done" && slices.Contains(f.Failures, result):
				show(env, cmd, o, res)
				fmt.Fprintf(env.Stderr, "neodesk: %s ended %s\n", cmd.Name, result)
				return ExitFailed
			case run["state"] == "done":
				return show(env, cmd, o, res)
			}
		}
		if time.Now().After(deadline) {
			show(env, cmd, o, last)
			fmt.Fprintf(env.Stderr, "neodesk: %s is still working after %d s; it goes on in the server, follow it with: neodesk %s\n",
				cmd.Name, f.Seconds, strings.Join(append([]string{followCommand(cmd)}, o.positional...), " "))
			return ExitFailed
		}
	}
}

// followBusy reads the state of work the server runs one at a time
// (Follow.Busy) until it no longer runs or the wait is over, and shows
// that last answer. A result among the failures and a wait that ran out
// end the command with a failure; the last says how to look again.
func followBusy(env *Env, cmd *Command, o *options, c *conn, started *response) int {
	f := cmd.Follow
	_, path, _ := strings.Cut(f.Route, " ")
	deadline := time.Now().Add(time.Duration(f.Seconds) * time.Second)
	last := started
	for {
		time.Sleep(followEvery)
		res, err := c.do(context.Background(), request{method: "GET", path: path, query: url.Values{}})
		if err != nil {
			return reportConnError(env, err)
		}
		if !res.ok() {
			return show(env, cmd, o, res)
		}
		last = res
		var answer any
		if json.Unmarshal(res.body, &answer) != nil {
			return show(env, cmd, o, res)
		}
		if busy, _ := valueAt(answer, f.Busy).(bool); !busy {
			result, _ := valueAt(answer, f.Result).(string)
			if slices.Contains(f.Failures, result) {
				show(env, cmd, o, res)
				fmt.Fprintf(env.Stderr, "neodesk: %s ended %s\n", cmd.Name, result)
				return ExitFailed
			}
			return show(env, cmd, o, res)
		}
		if time.Now().After(deadline) {
			show(env, cmd, o, last)
			fmt.Fprintf(env.Stderr, "neodesk: %s is still working after %d s; it goes on in the server, follow it with: neodesk %s\n",
				cmd.Name, f.Seconds, followCommand(cmd))
			return ExitFailed
		}
	}
}

// valueAt is the value at a dotted path of a JSON answer, nil when there is
// none.
func valueAt(v any, path string) any {
	for _, key := range strings.Split(path, ".") {
		obj, _ := v.(map[string]any)
		v = obj[key]
	}
	return v
}

// followCommand names the command that reads a followed command's state.
func followCommand(cmd *Command) string {
	if t, err := Load(); err == nil {
		for _, other := range t.Commands {
			if other.Route == cmd.Follow.Route {
				return other.Name
			}
		}
	}
	return cmd.Name
}

// mergeCurrent fills the body of a command that merges (Command.Merge)
// with the current value of each of its body flags that was not given,
// read with GET on the same path. A request with no body is left as it
// is, so the console still refuses a change of nothing. When the read
// fails, its answer comes back and nothing is changed.
func (c *conn) mergeCurrent(ctx context.Context, cmd *Command, req *request) (*response, error) {
	body, ok := req.body.(map[string]any)
	if cmd.Merge == "" || !ok || len(body) == 0 {
		return nil, nil
	}
	res, err := c.do(ctx, request{method: "GET", path: req.path, query: url.Values{}})
	if err != nil {
		return nil, err
	}
	if !res.ok() {
		return res, nil
	}
	var answer any
	if err := json.Unmarshal(res.body, &answer); err != nil {
		return nil, fmt.Errorf("reading the current settings of %s: %w", cmd.Name, err)
	}
	for _, key := range strings.Split(cmd.Merge, ".") {
		obj, _ := answer.(map[string]any)
		answer = obj[key]
	}
	current, ok := answer.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("reading the current settings of %s: the answer has no %s", cmd.Name, cmd.Merge)
	}
	for _, f := range cmd.Flags {
		if f.In != "body" {
			continue
		}
		if _, given := body[f.Key()]; given {
			continue
		}
		if v, has := current[f.Key()]; has {
			body[f.Key()] = v
		}
	}
	return nil, nil
}

// confirm asks before a destructive command: on a terminal it asks for
// "yes", elsewhere it needs --yes.
func confirm(env *Env, cmd *Command, args []string) bool {
	what := cmd.Name
	if len(args) > 0 {
		what += " " + strings.Join(args, " ")
	}
	if env.Terminal == nil || !env.Terminal(env.Stdin) {
		fmt.Fprintf(env.Stderr, "neodesk: %s %s. Add --yes to go ahead.\n", what, destroyWords)
		return false
	}
	fmt.Fprintf(env.Stderr, "%s %s. Type yes to go ahead: ", what, destroyWords)
	line, _ := bufio.NewReader(env.Stdin).ReadString('\n')
	if strings.TrimSpace(strings.ToLower(line)) != "yes" {
		fmt.Fprintln(env.Stderr, "Nothing was changed.")
		return false
	}
	return true
}

const destroyWords = "deletes or ends something for good"

func reportConnError(env *Env, err error) int {
	var ce *connError
	if errors.As(err, &ce) {
		fmt.Fprintln(env.Stderr, "neodesk:", ce.msg)
		return ce.code
	}
	var u *usageError
	if errors.As(err, &u) {
		fmt.Fprintln(env.Stderr, "neodesk:", u.msg)
		return ExitUsage
	}
	fmt.Fprintln(env.Stderr, "neodesk:", err)
	return ExitFailed
}
