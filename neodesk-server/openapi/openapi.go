// Package openapi holds the OpenAPI 3.1 description of NeoDesk's HTTP API:
// the console's routes that an API token can call and the server API's
// /api routes. openapi.json is written and edited by hand; the console
// serves it at GET /api/openapi.json with info.version set to its build.
//
// The two servers: console paths are keyed by their whole path under the
// top-level server ({origin}, port 3375). Server API paths carry a
// path-level server, {scheme}://{host}:21114/api, and are keyed by the
// path after /api; where a console path has that key already, the path
// item uses {scheme}://{host}:21114 and the whole path.
//
// x-left-out lists the server API's /api routes the description leaves
// out, each with the reason. The console's routes it leaves out are the
// ones the command line leaves out (ndcli/commands.json "excluded"). The
// tests in console and api compare both against the live route tables.
package openapi

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

//go:embed openapi.json
var raw []byte

// Raw is openapi.json as it is in the repository.
func Raw() []byte { return raw }

// Server names which of the two servers an operation is on.
type Server string

const (
	// Console is the console, port 3375.
	Console Server = "console"
	// ServerAPI is the server API, port 21114.
	ServerAPI Server = "server"
)

// Operation is one method on one path.
type Operation struct {
	Server Server
	// Method is upper case: GET, POST.
	Method string
	// Path is the whole path on its server, /api included, with the
	// parameters as in the spec: /api/peers/{id}.
	Path string
	// Key is the path's key in the spec.
	Key         string
	OperationID string
	// Permission is x-permission, "" for none.
	Permission string
	// Command is x-command, the neodesk command for a console route.
	Command string
	// SessionOnly is an operation whose security names no API token: only
	// the console in a browser calls it (an account's own profile), so no
	// command has it.
	SessionOnly bool
	// Public is an operation anyone may call: its own security is empty
	// or has an empty requirement.
	Public bool
}

// LeftOut is a server API route the description leaves out.
type LeftOut struct {
	Route  string `json:"route"`
	Reason string `json:"reason"`
}

type serverJSON struct {
	URL string `json:"url"`
}

type operationJSON struct {
	OperationID string `json:"operationId"`
	Permission  string `json:"x-permission"`
	Command     string `json:"x-command"`
	// Security is the operation's own, nil when it takes the document's
	Security []map[string][]string `json:"security"`
}

type docJSON struct {
	Servers []serverJSON                          `json:"servers"`
	Paths   map[string]map[string]json.RawMessage `json:"paths"`
	LeftOut []LeftOut                             `json:"x-left-out"`
}

var methods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "patch": true, "head": true, "options": true, "trace": true}

// serverOf says which server a server URL is and the path its URL adds.
func serverOf(u string) (Server, string, error) {
	if u == "{origin}" {
		return Console, "", nil
	}
	parsed, err := url.Parse(strings.NewReplacer("{scheme}", "http", "{host}", "localhost").Replace(u))
	if err != nil {
		return "", "", err
	}
	if parsed.Port() == "21114" {
		return ServerAPI, strings.TrimSuffix(parsed.Path, "/"), nil
	}
	return "", "", fmt.Errorf("a server the package doesn't know: %s", u)
}

// sessionOnly says whether an operation's own security asks for a
// console session and takes no API token: a requirement names
// consoleSession, none names apiToken, and none is empty (an empty one
// lets anyone in).
func sessionOnly(security []map[string][]string) bool {
	session := false
	for _, req := range security {
		if len(req) == 0 {
			return false
		}
		if _, ok := req["apiToken"]; ok {
			return false
		}
		if _, ok := req["consoleSession"]; ok {
			session = true
		}
	}
	return session
}

// public says whether an operation's own security lets anyone in: it is
// empty (not left out), or one of its requirements is.
func public(security []map[string][]string) bool {
	if security != nil && len(security) == 0 {
		return true
	}
	for _, req := range security {
		if len(req) == 0 {
			return true
		}
	}
	return false
}

// Operations lists the operations of the description, sorted by server,
// path and method.
func Operations() ([]Operation, error) {
	var doc docJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []Operation
	for key, item := range doc.Paths {
		server, prefix := Console, ""
		if s, ok := item["servers"]; ok {
			var servers []serverJSON
			if err := json.Unmarshal(s, &servers); err != nil || len(servers) != 1 {
				return nil, fmt.Errorf("%s: servers must hold one server", key)
			}
			var err error
			if server, prefix, err = serverOf(servers[0].URL); err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
		for m, body := range item {
			if !methods[m] {
				continue
			}
			var op operationJSON
			if err := json.Unmarshal(body, &op); err != nil {
				return nil, fmt.Errorf("%s %s: %w", m, key, err)
			}
			out = append(out, Operation{
				Server: server, Method: strings.ToUpper(m), Path: prefix + key, Key: key,
				OperationID: op.OperationID, Permission: op.Permission, Command: op.Command,
				SessionOnly: sessionOnly(op.Security), Public: public(op.Security),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Method < b.Method
	})
	return out, nil
}

// LeftOutRoutes is x-left-out: the server API routes the description
// leaves out, as "METHOD /api/...", with the reasons.
func LeftOutRoutes() ([]LeftOut, error) {
	var doc docJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc.LeftOut, nil
}

var served struct {
	once sync.Once
	data []byte
	err  error
}

// JSON is the description as the console serves it: compact, with
// info.version set to version (left as it is for ""). The first call's
// version holds for the process.
func JSON(version string) ([]byte, error) {
	served.once.Do(func() {
		served.data, served.err = withVersion(raw, version)
	})
	return served.data, served.err
}

// order is the order of the top-level fields in the served document.
var order = []string{"openapi", "info", "jsonSchemaDialect", "externalDocs", "servers", "security", "tags", "paths", "webhooks", "components"}

func withVersion(data []byte, version string) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, err
	}
	if version != "" {
		var info map[string]json.RawMessage
		if err := json.Unmarshal(top["info"], &info); err != nil {
			return nil, fmt.Errorf("info: %w", err)
		}
		v, _ := json.Marshal(version)
		info["version"] = v
		top["info"], _ = json.Marshal(info)
	}
	var keys []string
	seen := map[string]bool{}
	for _, k := range order {
		if _, ok := top[k]; ok {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range top {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	keys = append(keys, rest...)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		name, _ := json.Marshal(k)
		buf.Write(name)
		buf.WriteByte(':')
		if err := json.Compact(&buf, top[k]); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
