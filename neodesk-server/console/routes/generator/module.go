package generator

import (
	"context"
	"errors"
	"net/http"
	"time"

	gen "github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// The JavaScript helpers of package generator, by their short names.
var (
	prop     = gen.Prop
	or       = gen.Or
	jsString = goapi.String
	jsTrim   = gen.Trim
	jsSlice  = gen.Slice
)

// errorsAs is errors.As.
func errorsAs(err error, target any) bool { return errors.As(err, target) }

// requestBody is req.body as JSON.parse made it.
func requestBody(r *http.Request) any {
	v, err := gen.Parse(string(middleware.BodyValue(r).Raw()))
	if err != nil {
		return goapi.NewObject()
	}
	return v
}

// embeddedRequired answers a build or module request without embedded
// mode: 409 with the code embedded_builds_required and a text that points
// to embedded mode and the NeoDesk Companion.
func (h *handlers) embeddedRequired(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, r, http.StatusConflict, codedFailure{Error: gen.EmbeddedBuildsRequiredMessage, Code: gen.EmbeddedBuildsRequired})
}

// moduleStatus answers GET /api/generator/module/status: the client
// builder's state in embedded mode; without it, that nothing can be built.
func (h *handlers) moduleStatus(w http.ResponseWriter, r *http.Request) {
	if !h.gen.Embedded() {
		ok(w, r, gen.UnavailableStatus())
		return
	}
	status, err := h.gen.BuilderStatus(r.Context())
	if err != nil {
		h.serverError(w, r, "module status", err)
		return
	}
	ok(w, r, status)
}

// acceptTerms answers POST /api/generator/module/accept-terms.
func (h *handlers) acceptTerms(w http.ResponseWriter, r *http.Request) {
	if !h.gen.Embedded() {
		h.embeddedRequired(w, r)
		return
	}
	state, err := h.gen.AcceptBuilderTerms()
	if err != nil {
		h.serverError(w, r, "accept-terms", err)
		return
	}
	ok(w, r, state)
}

// codedFailure is an error answer with the error's code.
type codedFailure struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code"`
}

// installDeadline bounds a source sync.
const installDeadline = 30 * time.Minute

// installContext is the context of a source sync: the work goes on when
// the browser or a proxy gives up on the request, and the page sees the
// result at its next status poll.
func installContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), installDeadline)
}

// install answers POST /api/generator/module/install: in embedded mode it
// syncs the client source after making sure a signing key exists. Which
// repository and ref that is, is set on the server's host, so a body that
// names one is refused.
func (h *handlers) install(w http.ResponseWriter, r *http.Request) {
	if !h.gen.Embedded() {
		h.embeddedRequired(w, r)
		return
	}
	body := requestBody(r)
	for _, named := range [][2]string{{"repo", "NEODESK_CLIENT_REPO"}, {"ref", "NEODESK_CLIENT_REF"}, {"tag", "NEODESK_CLIENT_REF"}} {
		if or(prop(body, named[0]), nil) != nil {
			kit.JSON(w, r, http.StatusBadRequest, codedFailure{
				Error: named[1] + " is set on the server's host only, not in the console", Code: "host_only_key"})
			return
		}
	}
	ctx, cancel := installContext(r)
	defer cancel()
	var data any
	_, err := h.gen.EnsureSigningKey()
	if err == nil {
		if !h.gen.SigningSeedValid() {
			kit.JSON(w, r, http.StatusBadRequest, failure{Error: "custom_client_signing_seed_required"})
			return
		}
		var result gen.SyncResult
		if result, err = h.gen.InstallSource(ctx); err == nil {
			data = result.Object()
		}
	}
	if err == nil {
		ok(w, r, data)
		return
	}
	code := gen.ErrorCode(err)
	h.log.Error("[generator] module install error:", err.Error())
	status := http.StatusInternalServerError
	if gen.StatusCodeOf(err) == http.StatusForbidden {
		status = http.StatusBadGateway
	}
	message := err.Error()
	if message == "" {
		message = kit.T(r, "errors.server_error", nil)
	}
	if code == "" {
		code = "install_failed"
	}
	kit.JSON(w, r, status, codedFailure{Error: message, Code: code})
}

// installLocal answers POST /api/generator/module/install-local, which
// took an uploaded template archive. Nothing installs one any more: the
// embedded builder syncs the client source instead, and without embedded
// mode nothing is built. The upload is not read.
func (h *handlers) installLocal(w http.ResponseWriter, r *http.Request) {
	if !h.gen.Embedded() {
		h.embeddedRequired(w, r)
		return
	}
	kit.JSON(w, r, http.StatusBadRequest, failure{Error: "embedded_builder_requires_client_source_sync"})
}
