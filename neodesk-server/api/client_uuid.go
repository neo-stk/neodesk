package api

import "github.com/neodeskapp/neodesk/neodesk-server/db"

// clientUUID is the uuid a client's audit record names its device by:
// host_uuid, else uuid.
func clientUUID(body map[string]any) string {
	if v := coerceStr(body["host_uuid"]); v != "" {
		return v
	}
	return coerceStr(body["uuid"])
}

// knownClientDevice reports whether hostID is a device the server has and
// the record carries the uuid it registered with.
func (s *Server) knownClientDevice(hostID string, body map[string]any) (bool, error) {
	if hostID == "" {
		return false, nil
	}
	p, err := s.db.GetPeer(hostID)
	if err != nil {
		return false, err
	}
	return p != nil && db.SameUUID(p.UUID, clientUUID(body)), nil
}
