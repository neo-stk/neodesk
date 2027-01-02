package wazuh

import (
	"errors"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

// scaPolicy answers the NeoDesk client's configuration-check policy of a
// connection for agents NeoDesk doesn't manage (contrib/wazuh/README.md):
// the file as YAML for one system and product, Windows and NeoDesk Desktop
// when the query names none. It has no unattended-access check, which
// needs a device's access policy, and doesn't need the connection's
// switch, which only decides what the agent job places.
func (h *handlers) scaPolicy(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	os, product := r.URL.Query().Get("os"), r.URL.Query().Get("product")
	if os == "" {
		os = "windows"
	}
	if product == "" {
		product = core.ProductDesktop
	}
	// format (deb or rpm) picks the package manager of a Linux version
	// check; without it a Linux policy has none
	p, err := s.HandPolicy(r.Context(), c, os, product, r.URL.Query().Get("format"))
	if errors.Is(err, core.ErrNoPolicyFor) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.wazuh_sca_policy_none", nil), "no_policy")
		return
	}
	if h.refused(w, r, err) {
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+p.Name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(p.Content))
}
