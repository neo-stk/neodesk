package api

import (
	"log"
	"net/http"
	"slices"
	"strconv"
)

// CapSealedRecordings is the capability of an app that uploads its recordings
// in envelopes (docs/hybrid-encryption.md, Recordings).
const CapSealedRecordings = "sealed_recordings_v1"

const (
	// recordingSealConfigPrefix keeps, per device, what its sealed heartbeats
	// said last: sealsRecordings, or the number of its last sealed upload when
	// a heartbeat came without the capability after one with it.
	recordingSealConfigPrefix = "recording_seal_"
	sealsRecordings           = "app"
)

// noteSealedRecordings notes from a sealed heartbeat whether the device's app
// seals its recordings. An app that no longer does, because an older one was
// installed, ends what TakesRecordingUpload asks of the device. The heartbeats
// count upwards, so one from before the app sealed comes too late for that: it
// has to follow one with the capability.
func (s *Server) noteSealedRecordings(deviceID string, capabilities []string) {
	key := recordingSealConfigPrefix + deviceID
	noted, err := s.db.GetConfig(key)
	seals := slices.Contains(capabilities, CapSealedRecordings)
	if err != nil || seals == (noted == sealsRecordings) {
		return // a later heartbeat says it again
	}
	note := sealsRecordings
	if !seals {
		if note, err = s.db.GetConfig(recordingSequenceConfigPrefix + deviceID); err != nil {
			return
		}
		if note == "" {
			note = "0"
		}
	}
	if err := s.db.SetConfig(key, note); err != nil {
		log.Printf("[api] whether %s seals its recordings was not noted: %v", deviceID, err)
	}
}

// TakesRecordingUpload reports whether r, an upload with the token of the
// device, may add to its recordings. The token is readable on the way, so once
// the device has sealed an upload with its key, one that it didn't seal is
// refused. That ends with its app (noteSealedRecordings), with a new key
// (resetSecureDeviceState) and while this server can't open anything sealed.
func (s *Server) TakesRecordingUpload(r *http.Request, deviceID string) (bool, error) {
	if sealedBy(r, deviceID) || !s.SealsRuleReads() {
		return true, nil
	}
	last, err := s.db.GetConfig(recordingSequenceConfigPrefix + deviceID)
	if err != nil || last == "" {
		return err == nil, err
	}
	noted, err := s.db.GetConfig(recordingSealConfigPrefix + deviceID)
	if err != nil {
		return false, err
	}
	upTo, err := strconv.ParseUint(noted, 10, 64)
	if err != nil {
		return false, nil // its app seals, or no heartbeat has said so yet
	}
	number, err := strconv.ParseUint(last, 10, 64)
	return err == nil && number <= upTo, nil
}
