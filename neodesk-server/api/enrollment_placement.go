package api

// Where a device that enrolls with an enrollment token goes. A token can
// name a folder (device group) and an organization, whose policies then
// apply to the device (GET /api/peers/{id}/policy finds them through the
// organization), and preset device field values, which the console keeps
// and writes (SetEnrollmentPresets). The registration may name a group of its own (the
// Companion MSI's GROUP property); it counts only next to a token that
// admitted the device, the token's own folder wins over it, and a folder with
// an access list counts only when it is open to the token's maker. The tags a
// device gives itself follow the same rule (enrollmentTags).

import (
	"fmt"
	"log"
	"net/http"
	"slices"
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

// enrollmentPlace is where a device goes that registers itself, and what of
// its own wishes did not count.
type enrollmentPlace struct {
	folder int64  // 0 for none
	tags   string // the tags it keeps
	// ignored names the group and the tags that did not count, for the
	// server event of the enrollment
	ignored map[string]string
}

// note adds what did not count to the details of the enrollment's event.
func (p enrollmentPlace) note(details map[string]string) map[string]string {
	for k, v := range p.ignored {
		details[k] = v
	}
	return details
}

// enrollmentPlaceOf decides where the device goes: into the folder of the
// token, else the one the registration's group names when it is open to the
// token's maker. tok is nil for a device without a token (open mode, a quick
// support admission).
func (s *Server) enrollmentPlaceOf(tok *db.DeviceToken, req *EnrollmentRequest) (enrollmentPlace, error) {
	place := enrollmentPlace{ignored: map[string]string{}}
	maker, err := s.tokenMaker(tok)
	if err != nil {
		return place, err
	}
	if tok != nil && tok.FolderID > 0 {
		place.folder = tok.FolderID
	} else if tok != nil {
		folder, err := s.folderNamed(req.Group)
		if err != nil {
			return place, err
		}
		if folder > 0 && s.panelStore != nil {
			users, groups, err := s.panelStore.FolderGroupAccess(folder)
			if err != nil {
				return place, err
			}
			if !maker(users, groups) {
				log.Printf("[API] %s asked for folder %d, which is not open to the maker of its enrollment token: it goes into none", req.DeviceID, folder)
				place.ignored["group_ignored"], folder = strings.TrimSpace(req.Group), 0
			}
		}
		place.folder = folder
	}
	var dropped []string
	if place.tags, dropped, err = s.enrollmentTags(tok, maker, req.Tags); err != nil {
		return place, err
	}
	if len(dropped) > 0 {
		log.Printf("[API] %s asked for the tags %s, which it may not give itself", req.DeviceID, strings.Join(dropped, ", "))
		place.ignored["tags_ignored"] = strings.Join(dropped, ",")
	}
	return place, nil
}

// tokenMaker answers for an access list whether it lets in the account that
// made the token. A list without entries lets everybody in; for a token no
// account made, such as an API key's, only such lists do.
func (s *Server) tokenMaker(tok *db.DeviceToken) (func(users, groups []string) bool, error) {
	if tok == nil || strings.TrimSpace(tok.CreatedBy) == "" {
		return func(users, groups []string) bool { return len(users) == 0 && len(groups) == 0 }, nil
	}
	user, err := s.db.GetUser(tok.CreatedBy)
	if err != nil {
		return nil, fmt.Errorf("read the maker of token %d: %w", tok.ID, err)
	}
	if user == nil {
		return s.tokenMaker(nil)
	}
	mine := s.consoleUserGroupGUIDs(user.ID)
	return func(users, groups []string) bool {
		return panelAccessAllowed(user, user.Role, mine, users, groups)
	}, nil
}

// appTags are the tags the NeoDesk apps describe themselves with. A device
// always keeps them.
var appTags = map[string]bool{
	"neodesk-desktop": true, "neodesk-support": true, "incoming-only": true,
	"support-agent": true, "support_agent": true, "companion": true, "neodesk-companion": true,
}

// enrollmentTags parts the tags a device gives itself into those it keeps
// and those it does not. A device without a token keeps appTags, one with a
// token all but those of a tag group closed to the token's maker.
func (s *Server) enrollmentTags(tok *db.DeviceToken, maker func(users, groups []string) bool, raw string) (kept string, dropped []string, err error) {
	var groups []db.PanelDeviceGroup
	if tok != nil && s.panelStore != nil && raw != "" {
		if groups, err = s.panelStore.ListPanelDeviceGroups(); err != nil {
			return "", nil, fmt.Errorf("read the device groups: %w", err)
		}
	}
	var keep []string
	for _, tag := range strings.Split(normalizeEnrollmentTags(raw), ",") {
		if tag = strings.TrimSpace(tag); tag == "" {
			continue
		}
		ok := appTags[strings.ToLower(tag)]
		if !ok && tok != nil {
			ok = !slices.ContainsFunc(groups, func(g db.PanelDeviceGroup) bool {
				return g.SourceType == "tag" && db.HasTag(tag, g.TagFilter) && !maker(g.AllowedUsers, g.AllowedGroupGUIDs)
			})
		}
		if ok {
			keep = append(keep, tag)
		} else {
			dropped = append(dropped, tag)
		}
	}
	return strings.Join(keep, ","), dropped, nil
}

// placeEnrolledDevice puts a device the token admitted into the folder
// (enrollmentPlaceOf) and into the token's organization. What fails is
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
