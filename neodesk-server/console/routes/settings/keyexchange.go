package settings

import (
	"math"
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
)

// Settings, Joining, "Oldest key exchange": the oldest key exchange
// version the server, the browser viewer and the NeoDesk apps accept for
// sessions and the signal channel. 0 accepts every app, as before; 1
// refuses apps that know only the original scheme, with one key for both
// directions. The page lists the devices that last ran an older version,
// so an admin sees who would be shut out before raising it.

// getKeyExchange answers GET /api/settings/key-exchange.
func (g *general) getKeyExchange(w http.ResponseWriter, r *http.Request) {
	kx, err := g.d.GoAPI.GetKeyExchange(r.Context())
	if err != nil {
		g.serverError(w, r, "Get key exchange error", err)
		return
	}
	kit.OK(w, r, kx)
}

// setKeyExchange answers PUT /api/settings/key-exchange with
// {min_version}, a whole number from 0 to the newest version the released
// apps have.
func (g *general) setKeyExchange(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if kit.RefuseNothingToSave(w, r, body, "min_version") {
		return
	}
	n, ok := jsreq.Prop(body, "min_version").(float64)
	if !ok || n != math.Trunc(n) || n < 0 || n > float64(crypto.KxNewestMinimum()) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.min_version_whole_number", i18n.V("max", int(crypto.KxNewestMinimum()))))
		return
	}
	kx, err := g.d.GoAPI.SetKeyExchange(r.Context(), int(n))
	if err != nil {
		g.serverError(w, r, "Set key exchange error", err)
		return
	}
	details := "Oldest key exchange set to version " + strconv.Itoa(int(n))
	if n == 0 {
		details += ": every app can connect"
	} else {
		details += ": apps that know only older versions are refused"
	}
	if err := g.d.LogAction(r, "key_exchange_minimum_changed", details); err != nil {
		g.serverError(w, r, "Set key exchange error", err)
		return
	}
	kit.OK(w, r, kx)
}
