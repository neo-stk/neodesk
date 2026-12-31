package settings

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/restart"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

// The connection mode (P2P first or relay only, and its switches) and the
// public addresses RustDesk clients are given (package
// console/serverinfo).

type connectionData struct {
	serverinfo.ConnectionSettings
	Deployment string `json:"deployment"`
	Runtime    any    `json:"runtime"`
}

// getConnectionMode answers GET /api/settings/connection-mode: the saved
// settings, where they live, and what the running server reports.
func (g *general) getConnectionMode(w http.ResponseWriter, r *http.Request) {
	saved, err := g.d.ServerInfo.GetConnectionMode(r.Context())
	if err != nil {
		g.log.Error("Get connection mode error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, messageOr(err, kit.T(r, "errors.server_error", nil)))
		return
	}
	// the running settings are on /api/health/detail; /api/health
	// answers status and version only
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var runtime any
	if connection := g.d.GoAPI.GetHealth(ctx).Get("connection"); goapi.Truthy(connection) {
		runtime = connection
	}
	kit.OK(w, r, connectionData{ConnectionSettings: saved, Deployment: g.d.ServerInfo.DetectDeploymentSource(), Runtime: runtime})
}

// setConnectionMode answers PUT /api/settings/connection-mode. Where the
// server takes the settings at once (serverinfo SavesThroughServer: in a
// container, or without a unit or compose file) they go to it. Otherwise
// the change goes into the caller's restart transaction with the settings
// before it as the way back, and the compose file or the systemd unit is
// written only once the transaction takes the change: while another
// operator's change waits the answer is 409 and nothing is written. A field
// the body leaves out stays as it is; a mode there is none of and a switch
// that is no boolean are refused.
func (g *general) setConnectionMode(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if !serverinfo.FallbackGiven(serverinfo.Field(body, "p2p_fallback_ms")) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.general.conn_fallback_error", nil))
		return
	}
	input := serverinfo.ConnectionInput{
		Mode:                    serverinfo.Field(body, "mode"),
		P2PFallbackMs:           serverinfo.Field(body, "p2p_fallback_ms"),
		SameNATRelay:            serverinfo.Field(body, "same_nat_relay"),
		AllowSharedNATInitiator: serverinfo.Field(body, "allow_shared_nat_initiator"),
		LoggedInOnlyInitiator:   serverinfo.Field(body, "logged_in_only_initiator"),
		OperatorOnlyOutbound:    serverinfo.Field(body, "operator_only_outbound"),
	}
	if field := input.WrongField(); field != "" {
		refuseValue(w, r, field)
		return
	}
	var write *serverinfo.ConnectionWrite
	var pending *restart.Public
	previous, err := g.d.ServerInfo.GetConnectionMode(r.Context())
	var settings any
	if err == nil {
		input = input.Over(previous.ConnectionMode)
		settings, err = goapi.FromGo(previous.ConnectionMode)
	}
	switch {
	case err != nil:
	case g.d.ServerInfo.SavesThroughServer():
		write, err = g.d.ServerInfo.SetConnectionMode(r.Context(), input)
	default:
		pending, err = g.d.Restart.RegisterChangeAfter(kit.UserID(r), "connection-mode", func() (restart.Change, error) {
			var writeErr error
			if write, writeErr = g.d.ServerInfo.SetConnectionMode(r.Context(), input); writeErr != nil {
				return restart.Change{}, writeErr
			}
			return restart.Change{
				Key:      "connection-mode",
				Label:    kit.T(r, "settings.connection_mode_title", nil),
				Rollback: goapi.NewObject("type", "connection-mode", "settings", settings),
			}, nil
		})
	}
	if err == nil {
		s := write.Settings
		details := "Connection mode set to " + s.Mode + ", logged_in_only_initiator=" + yn(s.LoggedInOnlyInitiator) +
			", operator_only_outbound=" + yn(s.OperatorOnlyOutbound) + " (" + write.Source + ")"
		err = g.d.LogAction(r, "connection_mode_changed", details)
	}
	var transaction *restart.Error
	switch {
	case err == nil:
		kit.JSON(w, r, http.StatusOK, answerMessage{
			Success: true,
			Data:    write.Object().Set("restart_required", pending),
			Message: kit.T(r, "settings.connection_mode_saved", nil),
		})
	case errors.Is(err, serverinfo.ErrNotConfigurable):
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.connection_mode_not_configurable", nil))
	case errors.Is(err, serverinfo.ErrComposeServerNotFound):
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.connection_mode_compose_error", nil))
	case errors.As(err, &transaction) && transaction.StatusCode() != http.StatusInternalServerError:
		kit.Fail(w, r, transaction.StatusCode(), err.Error())
	default:
		g.log.Error("Set connection mode error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, messageOr(err, kit.T(r, "errors.server_error", nil)))
	}
}

func yn(value bool) string {
	if value {
		return "Y"
	}
	return "N"
}

type publicEndpointsData struct {
	serverinfo.PublicEndpoints
	EnvOverrideActive bool `json:"env_override_active"`
	// EnvLocked names the addresses the server's environment sets at every
	// start (BUGS L386)
	EnvLocked []string `json:"env_locked"`
}

// getPublicEndpoints answers GET /api/settings/public-endpoints: the ID
// server, relay and API address clients are given, where set.
func (g *general) getPublicEndpoints(w http.ResponseWriter, r *http.Request) {
	settings := g.d.ServerInfo.GetPublicEndpointSettings()
	kit.OK(w, r, publicEndpointsData{PublicEndpoints: settings, EnvOverrideActive: serverinfo.IsEnvOverrideActive(settings),
		EnvLocked: g.d.ServerInfo.EnvLockedEndpoints()})
}

// setPublicEndpoints answers PUT /api/settings/public-endpoints with
// {public_server_id, public_relay_server, public_api_url}: saved in the
// data folder and in the console's .env. A body with none of them is
// refused.
func (g *general) setPublicEndpoints(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if refuseNothingToSave(w, r, body, "public_server_id", "public_relay_server", "public_api_url") {
		return
	}
	for _, field := range []string{"public_server_id", "public_relay_server"} {
		if problem := serverinfo.PublicHostProblem(serverinfo.Field(body, field)); problem != "" {
			kit.JSON(w, r, http.StatusBadRequest, fieldFailure{Error: kit.T(r, "settings.public_endpoints_host_"+problem, nil), Field: field})
			return
		}
	}
	saved, err := g.d.ServerInfo.SavePublicEndpointSettings(serverinfo.PublicEndpointsInput{
		PublicServerID:    serverinfo.Field(body, "public_server_id"),
		PublicRelayServer: serverinfo.Field(body, "public_relay_server"),
		PublicAPIURL:      serverinfo.Field(body, "public_api_url"),
	})
	if err == nil {
		details := "RustDesk public endpoints updated (ID=" + orDash(saved.PublicServerID) + ", relay=" +
			orDash(saved.PublicRelayServer) + ", api=" + orDash(saved.PublicAPIURL) + ")"
		err = g.d.LogAction(r, "public_endpoints_changed", details)
	}
	invalid := func(err error) string {
		if errors.Is(err, serverinfo.ErrInvalidPublicAPIURL) {
			return kit.T(r, "settings.public_endpoints_invalid_api_url", nil)
		}
		return kit.T(r, "settings.public_endpoints_invalid_host", nil)
	}
	var inEnv *serverinfo.EndpointEnvError
	switch {
	case err == nil:
		kit.JSON(w, r, http.StatusOK, answerMessage{
			Success: true,
			Data: publicEndpointsData{PublicEndpoints: saved, EnvOverrideActive: serverinfo.IsEnvOverrideActive(saved),
				EnvLocked: g.d.ServerInfo.EnvLockedEndpoints()},
			Message: kit.T(r, "settings.public_endpoints_saved", nil),
		})
	case errors.Is(err, serverinfo.ErrEndpointEnvLocked):
		kit.Fail(w, r, http.StatusConflict, kit.T(r, "settings.public_endpoints_env_locked", nil))
	case errors.As(err, &inEnv):
		kit.Fail(w, r, http.StatusConflict, inEnv.Var+": "+invalid(inEnv.Err))
	case errors.Is(err, serverinfo.ErrInvalidPublicHost), errors.Is(err, serverinfo.ErrInvalidPublicAPIURL):
		kit.Fail(w, r, http.StatusBadRequest, invalid(err))
	default:
		g.log.Error("Save public endpoints error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, messageOr(err, kit.T(r, "errors.server_error", nil)))
	}
}

// fieldFailure is a refusal that names the field it is about.
type fieldFailure struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Field   string `json:"field"`
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
