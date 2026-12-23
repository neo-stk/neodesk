package db

import "strings"

// A device can be in several organizations. Whoever decides something
// (access, a policy, an action) asks DeviceOrgIDs for all of them;
// GetDeviceOrgID is a label only, the first by id.

func firstOrg(orgs []string, err error) (string, error) {
	if err != nil || len(orgs) == 0 {
		return "", err
	}
	return orgs[0], nil
}

// orgList is a list of organization ids as help_requests.org_ids keeps
// it, ",a,b,", so a search for ",a," finds that id and no longer one; ""
// for none.
func orgList(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return "," + strings.Join(ids, ",") + ","
}

// orgsOfList reads orgList back.
func orgsOfList(text string) []string {
	if text = strings.Trim(text, ","); text == "" {
		return nil
	}
	return strings.Split(text, ",")
}

// SetDevice names the device a help request comes from, with the
// organizations it is in now: their members see the request, also after
// the device moved.
func (r *HelpRequest) SetDevice(database Database, deviceID string) error {
	orgs, err := database.DeviceOrgIDs(deviceID)
	r.DeviceID, r.OrgIDs = deviceID, orgs
	r.OrgID, _ = firstOrg(orgs, nil)
	return err
}

// InOrg reports whether the request came from a device of the
// organization.
func (r *HelpRequest) InOrg(orgID string) bool {
	if r.OrgID == orgID {
		return true
	}
	for _, id := range r.OrgIDs {
		if id == orgID {
			return true
		}
	}
	return false
}
