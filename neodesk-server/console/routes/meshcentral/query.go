package meshcentral

import (
	"net/http"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
)

// only writes the parameters of the names, in the order of the query, as
// the text that goes to the API server. The others are left out. bad is the
// first of them whose value is no single text (given twice, a list or an
// object), and then text is "".
func only(query jsjson.Value, names ...string) (text, bad string) {
	for _, name := range query.Keys() {
		if !slices.Contains(names, name) {
			query = query.Without(name)
		} else if _, _, err := qs.Text(query, name); err != nil {
			return "", name
		}
	}
	text, _ = qs.Encode(query)
	return text, ""
}

// badParameter answers 400 for a parameter that is no single text.
func badParameter(w http.ResponseWriter, r *http.Request, name string) {
	kit.JSON(w, r, http.StatusBadRequest, apiFailure{Error: "Invalid query parameter: " + name})
}
