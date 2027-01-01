package jsreq

import (
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
)

// Query is a parameter of the query string as package qs reads it, in the
// types of a request body:
//
//	?a=1           "1"
//	?a=1&a=2       []any{"1", "2"}
//	?a[]=1         []any{"1"}
//	?a[x]=1        an object
//	(no a)         nil
//
// A handler that wants plain text has to say what it does with the other
// forms: String, ParseInt and goapi.Truthy read them the way JavaScript
// does.
func Query(r *http.Request, name string) any {
	return goapi.FromJS(qs.Of(r).Get(name))
}
