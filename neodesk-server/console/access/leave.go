package access

import (
	"context"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
)

// A device is in a tag group or a field group because of its tags or field
// values, so a write of those can take it out of the group and its access
// list, as a move takes it out of a folder (MayTakeOut). An account does that
// only for groups that are open to it.

// ClosedGroups are the device groups whose access list keeps the account
// out, without the ones that stand for a folder; none for an account that
// sees every device.
func (s *Service) ClosedGroups(ctx context.Context, user *ScopeUser) ([]DeviceGroup, error) {
	if user == nil || user.ID == 0 || scopeExempt(user.Role) {
		return nil, nil
	}
	accessUser, err := s.withUserGroups(ctx, user)
	if err != nil {
		return nil, err
	}
	groups, err := s.AllDeviceGroups(ctx)
	if err != nil {
		return nil, err
	}
	var closed []DeviceGroup
	for _, group := range groups {
		if _, folder := groupFolderID(group); !folder && !GroupAllowedForUser(group, accessUser) {
			closed = append(closed, group)
		}
	}
	return closed, nil
}

// TagsLeaveGroup reports whether the device would leave one of the groups
// with tags in place of the ones it has.
func (s *Service) TagsLeaveGroup(ctx context.Context, groups []DeviceGroup, device Device, tags []string) (bool, error) {
	// The server stores them joined with commas
	next := Device{ID: device.ID, Tags: NormalizeTags(strings.Split(strings.Join(tags, ","), ","))}
	for _, group := range groups {
		if group.SourceType != "tag" || !hasTag(device, group.TagFilter) || hasTag(next, group.TagFilter) {
			continue
		}
		if stays, err := s.storedMembers(ctx, group); err != nil || !stays[device.ID] {
			return err == nil, err
		}
	}
	return false, nil
}

// FieldsLeaveGroup reports whether one of the devices would leave one of
// the groups with the field values of sets.
func (s *Service) FieldsLeaveGroup(ctx context.Context, groups []DeviceGroup, sets []devicefields.Set) (bool, error) {
	var ids []string
	seen := map[string]bool{}
	for _, set := range sets {
		if !seen[set.DeviceID] {
			seen[set.DeviceID] = true
			ids = append(ids, set.DeviceID)
		}
	}
	for _, group := range groups {
		if group.SourceType != devicefields.GroupSource {
			continue
		}
		leaving, err := s.fields.LeavingMembers(ctx, group.TagFilter, ids, sets)
		if err != nil {
			return false, fmt.Errorf("match the fields of device group %s: %w", group.GUID, err)
		}
		if len(leaving) == 0 {
			continue
		}
		stays, err := s.storedMembers(ctx, group)
		if err != nil {
			return false, err
		}
		for _, id := range leaving {
			if !stays[id] {
				return true, nil
			}
		}
	}
	return false, nil
}

// storedMembers are the devices a group has whatever their tags and fields
// say.
func (s *Service) storedMembers(ctx context.Context, group DeviceGroup) (map[string]bool, error) {
	members, err := s.data.DeviceGroupMembers(ctx, group.GUID)
	if err != nil {
		return nil, fmt.Errorf("read the members of device group %s: %w", group.GUID, err)
	}
	ids := make(map[string]bool, len(members))
	for _, id := range members {
		ids[id] = true
	}
	return ids, nil
}
