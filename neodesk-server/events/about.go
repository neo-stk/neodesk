package events

// Device is the device the event is about, "" for none or several: the
// one a session went to, not the one that called. The event's data names it
// under one of a few names; "id" is a device only in the peer events.
func (e Event) Device() string {
	switch e.Type {
	case EventFleetTaskStarted, EventWorkflowAlert, EventWorkflowMessage, EventServerStats, EventSettingsChanged,
		EventBlocklistAdd, EventBlocklistRemove, "chat_message":
		return ""
	}
	for _, name := range []string{"host_id", "target_id", "device_id", "new_id", "peer_id"} {
		if id := e.Data[name]; id != "" {
			return id
		}
	}
	switch e.Type {
	case EventPeerOnline, EventPeerDegraded, EventPeerCritical, EventPeerOffline, EventPeerBanned, EventPeerUnbanned,
		EventPeerDeleted, EventPeerRevoked, EventPeerRestored, EventPeerStarted, EventDeviceCredentialsEnded:
		return e.Data["id"]
	}
	return ""
}

// Account is the account whose session the event is about, "" for none.
func (e Event) Account() string {
	if e.Type == EventConnectionStarted {
		return e.Data["username"]
	}
	return ""
}
