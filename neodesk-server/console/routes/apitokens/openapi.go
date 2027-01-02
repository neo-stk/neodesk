package apitokens

import (
	"encoding/json"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/logging"
	"github.com/neo-stk/neodesk/neodesk-server/openapi"
)

// spec answers GET /api/openapi.json for anyone: the OpenAPI description
// of the console's routes for API tokens and of the server API, with
// info.version set to this build. It holds nothing the build doesn't:
// the same file is on the website, and the sign-in page names the version
// too.
func (h *handlers) spec(w http.ResponseWriter, r *http.Request) {
	data, err := openapi.JSON(h.d.Config.Version)
	if err != nil {
		logging.Logf("console", "ERROR: the OpenAPI description: %v", err)
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.api_description_could_not_read", nil))
		return
	}
	kit.JSON(w, r, http.StatusOK, json.RawMessage(data))
}
