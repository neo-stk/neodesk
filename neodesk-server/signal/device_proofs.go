package signal

import "log"

// DeviceProofs answers for the devices' security-chip proofs (#1465,
// api.DeviceProofs).
type DeviceProofs interface {
	// RefusesSession reports whether an organization of the device refuses
	// sessions to unverified devices and this one is unverified.
	RefusesSession(deviceID string) (bool, error)
	// RequireFreshProof makes the device prove its chip again before it
	// counts as verified.
	RequireFreshProof(deviceID string) error
}

// SetDeviceProofs names who answers for the devices' security-chip proofs.
// Set it before Start, so that no registration is missed.
func (s *Server) SetDeviceProofs(p DeviceProofs) { s.proofs = p }

// refusesUnverified reports whether the device takes no session until it
// proved its security chip. A state that can't be read refuses, as
// sessionsBlocked does.
func (s *Server) refusesUnverified(targetID string) bool {
	if s.proofs == nil || targetID == "" {
		return false
	}
	refused, err := s.proofs.RefusesSession(targetID)
	if err != nil {
		log.Printf("[signal] Session to %s refused: its verification can't be read: %v", targetID, err)
		return true
	}
	if refused {
		log.Printf("[signal] Session to %s refused: the device is not verified", targetID)
	}
	return refused
}

// newRegistration asks a device for a fresh proof of its chip before a
// registration of it counts: it was not live here, or it comes from another
// IP address. A new port alone is none, since a NAT may give one with every
// heartbeat. false means that could not be stored: the device then keeps
// its old proof, so the registration must not go on, and the device tries
// again.
func (s *Server) newRegistration(id string) bool {
	if s.proofs == nil {
		return true
	}
	if err := s.proofs.RequireFreshProof(id); err != nil {
		log.Printf("[signal] Registration of %s put off: a fresh proof of its chip can't be asked for: %v", id, err)
		return false
	}
	return true
}
