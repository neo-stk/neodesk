package peerrow

import (
	"database/sql"
	"testing"
)

func TestParsedInfo(t *testing.T) {
	text := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
	for _, tt := range []struct {
		name     string
		row      Row
		hostname string // the JSON of info.hostname, "" for none
		fails    bool
	}{
		{name: "text: none", row: Row{}},
		{name: "text: empty", row: Row{Info: text("")}},
		{name: "text: object", row: Row{Info: text(`{"hostname":"a"}`)}, hostname: `"a"`},
		{name: "text: number in it", row: Row{Info: text(`{"hostname":5}`)}, hostname: `5`},
		{name: "text: list", row: Row{Info: text(`[{"hostname":"a"}]`)}},
		{name: "text: number", row: Row{Info: text(`5`)}},
		{name: "text: text", row: Row{Info: text(`"{\"hostname\":\"a\"}"`)}},
		{name: "text: null", row: Row{Info: text(`null`)}, fails: true},
		{name: "text: no JSON", row: Row{Info: text(`{hostname}`)}, fails: true},
		{name: "document: NULL", row: Row{Document: true}},
		{name: "document: null", row: Row{Document: true, Info: text(`null`)}},
		{name: "document: object", row: Row{Document: true, Info: text(`{"hostname": "a"}`)}, hostname: `"a"`},
		{name: "document: list", row: Row{Document: true, Info: text(`[1]`)}},
		{name: "document: number", row: Row{Document: true, Info: text(`5`)}},
		{name: "document: flag", row: Row{Document: true, Info: text(`true`)}},
		{name: "document: empty text", row: Row{Document: true, Info: text(`""`)}},
		{name: "document: JSON in a text", row: Row{Document: true, Info: text(`"{\"hostname\":[1]}"`)}, hostname: `[1]`},
		{name: "document: null in a text", row: Row{Document: true, Info: text(`"null"`)}, fails: true},
		{name: "document: no JSON in a text", row: Row{Document: true, Info: text(`"x"`)}, fails: true},
	} {
		info, err := tt.row.ParsedInfo()
		if (err != nil) != tt.fails {
			t.Errorf("%s: error %v, want one: %v", tt.name, err, tt.fails)
			continue
		}
		hostname := ""
		if name := info.Get("hostname"); name.Truthy() {
			out, _ := name.MarshalJSON()
			hostname = string(out)
		}
		if hostname != tt.hostname {
			t.Errorf("%s: hostname %s, want %s", tt.name, hostname, tt.hostname)
		}
	}
}
