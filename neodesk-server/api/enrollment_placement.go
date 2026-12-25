package api

// Where a device that enrolls with an enrollment token goes. A token can
// name a folder (device group) and an organization, whose policies then
// apply to the device (GET /api/peers/{id}/policy finds them through the
// organization), and preset device field values, which the console keeps
// and writes (SetEnrollmentPresets). The registration may name a group of its own (the
// Companion MSI's GROUP property); it counts only next to a token that
// admitted the device, and the token's own folder wins over it.

import (
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// enrollmentGroupMax is the longest group a registration may name, in bytes.
const enrollmentGroupMax = 128

// folderNamed is the id of the folder group names: a folder id, or a
// folder's name in any case; 0 when no folder fits or the database keeps
// no folders. The error is folders that can't be read.
func (s *Server) folderNamed(group string) (int64, error) {
	group = strings.TrimSpace(group)
	if group == "" {
		return 0, nil
	}
	store, err := s.panelGroupStore()
	if err != nil {
		return 0, nil
	}
	folders, err := store.ListPanelFolders()
	if err != nil {
		return 0, err
	}
	if id, err := strconv.ParseInt(group, 10, 64); err == nil && id > 0 {
		for _, f := range folders {
			if f.ID == id {
				return id, nil
			}
		}
	}
	for _, f := range folders {
		if strings.EqualFold(strings.TrimSpace(f.Name), group) {
			return f.ID, nil
		}
	}
	return 0, nil
}

// enrollmentFolder is the folder a device the token admits goes into: the
// token's, else the one the registration's group names; 0 for none.
func (s *Server) enrollmentFolder(tok *db.DeviceToken, group string) (int64, error) {
	if tok.FolderID > 0 {
		return tok.FolderID, nil
	}
	return s.folderNamed(group)
}

// placeEnrolledDevice puts a device the token admitted into the folder
// (enrollmentFolder) and into the token's organization. What fails is
// logged; the device stays enrolled.
func (s *Server) placeEnrolledDevice(tok *db.DeviceToken, deviceID string, folder int64) {
	if tok == nil {
		return
	}
	if folder > 0 {
		if store, err := s.panelGroupStore(); err == nil {
			if err := store.SetDevicePanelFolder(deviceID, folder); err != nil {
				log.Printf("[API] Put %s into folder %d of its enrollment token: %v", deviceID, folder, err)
			}
		}
	}
	if tok.OrgID != "" {
		if err := s.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: tok.OrgID, DeviceID: deviceID}); err != nil {
			log.Printf("[API] Put %s into organization %s of its enrollment token: %v", deviceID, tok.OrgID, err)
		}
	}
	if fn := s.enrollmentPresets.Load(); fn != nil && tok.ID > 0 {
		(*fn)(EnrollmentPresets{TokenID: tok.ID, TokenName: tok.Name, DeviceID: deviceID, OrgID: tok.OrgID})
	}
}

// EnrollmentPresets names a device that joined with an enrollment token,
// for the token's device field presets: the token, the device, and the
// organization the token put it into ("" for none).
type EnrollmentPresets struct {
	TokenID   int64
	TokenName string
	DeviceID  string
	OrgID     string
}

// SetEnrollmentPresets names who gives a device that joined with a token
// the token's device field presets (the console, which keeps the fields);
// nil for nobody. It runs before the enrollment answers.
func (s *Server) SetEnrollmentPresets(fn func(EnrollmentPresets)) {
	if fn == nil {
		s.enrollmentPresets.Store(nil)
		return
	}
	s.enrollmentPresets.Store(&fn)
}

// tokenPlacementOK checks the folder and the organization a token is
// to name, before it is stored: a folder must exist and be open to the
// caller, an organization must exist. It answers the refusal itself and
// reports false; 0 and "" pass.
func (s *Server) tokenPlacementOK(w http.ResponseWriter, r *http.Request, folderID int64, orgID string) bool {
	if folderID < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "folder_id must be a folder's id, or 0 for none"})
		return false
	}
	if folderID > 0 {
		store, err := s.panelGroupStore()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return false
		}
		folders, err := store.ListPanelFolders()
		if err != nil {
			writeInternalError(w, err, "ListPanelFolders")
			return false
		}
		found := false
		for _, f := range folders {
			if f.ID == folderID {
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "folder not found"})
			return false
		}
		if !s.panelFolderOpenTo(w, r, folderID) {
			return false
		}
	}
	if orgID != "" {
		org, err := s.db.GetOrganization(orgID)
		if err != nil {
			writeInternalError(w, err, "GetOrganization")
			return false
		}
		if org == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "organization not found"})
			return false
		}
	}
	return true
}
