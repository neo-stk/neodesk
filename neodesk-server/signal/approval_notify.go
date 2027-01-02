package signal

import (
	"log"

	"github.com/neo-stk/neodesk/neodesk-server/events"
)

// startApprovalListener tells a waiting device that it was approved. While
// it is pending, RegisterPk answers NOT_DEPLOYED and the client asks again
// only after a while; the signal server keeps its transport, so on approval
// it asks the client for its key at once (RegisterPeerResponse with
// request_pk), and the client comes online without waiting for its retry.
func (s *Server) startApprovalListener() {
	if s.eventBus == nil {
		return
	}
	sub := s.eventBus.Subscribe(events.EventDeviceApproved)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.eventBus.Unsubscribe(sub)
		for {
			select {
			case <-s.ctx.Done():
				return
			case ev, ok := <-sub.Ch:
				if !ok {
					return
				}
				// Every pod sees the event; the pod that holds the
				// device's transport sends the request.
				s.notifyApproved(ev.Data["device_id"])
			}
		}
	}()
}

// notifyApproved asks the device for its key if this pod holds its
// transport, and reports whether it sent the request.
func (s *Server) notifyApproved(id string) bool {
	if id == "" || s.peers.GetLocal(id) == nil {
		return false
	}
	if !s.sendToLocalPeer(id, registerPeerResponse(true)) {
		return false
	}
	log.Printf("[signal] Asked approved peer %s for its key", id)
	return true
}
