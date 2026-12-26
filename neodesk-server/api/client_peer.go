package api

import (
	"context"
	"net/http"
)

type clientPortKey struct{}

// ClientPortHandler is ListenerHandler for the requests the console's client
// API port lets through, where GET /api/peers/{id} is the apps'
// (handleClientPeer).
func (s *Server) ClientPortHandler() http.Handler {
	next := s.ListenerHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientPortKey{}, true)))
	})
}

// atClientPort reports whether r came through ClientPortHandler.
func atClientPort(r *http.Request) bool {
	at, _ := r.Context().Value(clientPortKey{}).(bool)
	return at
}

// handleClientPeer answers an app that asks for one device: what the account's
// device list on the same port (GET /api/peers?accessible) says of it. A
// device the list doesn't have is 404, whether the server knows it or not. The
// list has the computer of a quick support session for its supporter, whom the
// session grants it; here it is only there while the session is open.
func (s *Server) handleClientPeer(w http.ResponseWriter, r *http.Request, id string) {
	found := s.rustDeskPeers(r, rustDeskPeerListParams{id: id})
	if len(found) == 1 {
		over, err := s.quickSupportOver(id)
		if err != nil {
			writeInternalError(w, err, "quick support session")
			return
		}
		if !over {
			writeJSON(w, http.StatusOK, found[0])
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "Peer not found"})
}

// quickSupportOver reports whether the device is the temporary one of a quick
// support session that has ended.
func (s *Server) quickSupportOver(id string) (bool, error) {
	device, err := s.db.GetPeer(id)
	if err != nil || device == nil || device.DeviceType != onboardDeviceType {
		return false, err
	}
	session, err := s.db.GetConfig(quickSupportDevicePrefix + id)
	return session == "", err
}
