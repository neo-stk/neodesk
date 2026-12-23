package onboard

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/clientrelease"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
)

// joinPage answers GET /join/{code}, the invite page: the web app's page
// with, for a browser without JavaScript, the three steps and the
// downloads in a <noscript> block (onboard.NoScriptJoin). The block is
// made from the address's code and the client release alone, without
// looking the code up, so the page tells nobody whether a code works.
// Without a build of the web app, the web host answers as for any page.
func (h *handlers) joinPage(w http.ResponseWriter, r *http.Request) {
	code := onboard.Normalize(r.PathValue("code"))
	if h.d.WebUI == nil {
		http.NotFound(w, r)
		return
	}
	if !onboard.ValidFormat(code) || !h.d.WebUI.PageWith(w, r, h.noScriptJoin(r, code)) {
		if !h.d.WebUI.Handle(w, r) {
			h.d.WebUI.NotFound(w, r)
		}
	}
}

// noScriptJoin is the <noscript> block of the invite page for code.
func (h *handlers) noScriptJoin(r *http.Request, code string) string {
	app, ok := parseApp(r)
	if !ok {
		app = clientrelease.AppCompanion
	}
	scriptQuery := ""
	if app == clientrelease.AppDesktop {
		scriptQuery = "?app=desktop"
	}
	c := h.consoleOf(r)
	facts := onboard.NoScriptFacts{
		Server: h.serverName(), Address: c.Base(), DisplayCode: onboard.Display(code),
		UserAgent:      r.UserAgent(),
		InstallCommand: "curl -fsSL '" + c.Base() + "/join/" + code + "/install.sh" + scriptQuery + "' | sudo sh",
		DeepLink:       c.DeepLink(onboard.KindJoin, code),
		App:            app,
	}
	if offers, err := h.pageOffers(r.Context(), onboard.KindJoin, app); err == nil {
		for _, o := range offers {
			q := url.Values{"os": {o.OS}, "arch": {o.Arch}, "format": {o.Format}}
			if app == clientrelease.AppDesktop {
				q.Set("app", clientrelease.AppDesktop)
			}
			facts.Downloads = append(facts.Downloads, onboard.NoScriptDownload{
				App: o.App, OS: o.OS, Arch: o.Arch, Format: o.Format,
				URL:  "/api/onboard/public/" + code + "/download?" + q.Encode(),
				File: c.FileName(onboard.KindJoin, code, o.Ext()),
			})
		}
	}
	return onboard.NoScriptJoin(func(key string, vars map[string]any) string {
		return kit.T(r, key, kit.Vars(flatten(vars)...))
	}, facts)
}

// pageOfferWait is how long the invite page waits for the client release
// before it goes out without its download links. Without a release at
// hand the first page asks GitHub, which can take up to its 30 seconds
// (#518); the question goes on in the background, and the next page has
// the links. The web app asks for them itself.
var pageOfferWait = 3 * time.Second

// errReleaseSlow is a release that did not come within pageOfferWait.
var errReleaseSlow = errors.New("the client release did not come in time")

// pageOffers is releases.OffersForApp for a page, given up after pageOfferWait.
func (h *handlers) pageOffers(ctx context.Context, kind, app string) ([]clientrelease.Offer, error) {
	type result struct {
		offers []clientrelease.Offer
		err    error
	}
	done := make(chan result, 1)
	go func() {
		offers, err := h.releases.OffersForApp(context.WithoutCancel(ctx), kind, app)
		done <- result{offers, err}
	}()
	timer := time.NewTimer(pageOfferWait)
	defer timer.Stop()
	select {
	case got := <-done:
		return got.offers, got.err
	case <-timer.C:
		return nil, errReleaseSlow
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
