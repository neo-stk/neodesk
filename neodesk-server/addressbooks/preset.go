package addressbooks

import (
	"errors"
	"hash/fnv"
	"slices"
	"strings"
)

// RustDesk's preset address book options (preset-address-book-name, -tag,
// -alias, -password, -note) make an installed device add itself to a
// shared book: it sends them with its system information. A book takes
// such devices only while its owner lets it (SelfJoin, off by default),
// since any device could name any book.

// Preset is what a device sends from the preset address book options.
type Preset struct {
	Book, Tag, Alias, Password, Note string
}

// ErrSelfJoinOff is a preset that names a book that does not take
// devices adding themselves, or no book at all.
var ErrSelfJoinOff = errors.New("no address book of this name takes devices that add themselves")

var errUnchanged = errors.New("unchanged")

// tagColor is a colour for a tag a device brings, from its name: opaque,
// the same for the same name.
func tagColor(name string) int64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return 0xFF000000 | int64(h.Sum32()&0xFFFFFF)
}

// JoinPreset puts the device into the book its preset names, with the
// preset's tag, alias, note and password, when that book lets devices
// add themselves. An entry that is there already gets the preset's
// fields; nothing is written when they are there already. It returns the
// book's name and whether it wrote; ErrSelfJoinOff for a book that does
// not take the device.
func (s *Service) JoinPreset(deviceID string, p Preset) (book string, changed bool, err error) {
	name := strings.TrimSpace(p.Book)
	if name == "" || strings.TrimSpace(deviceID) == "" {
		return "", false, ErrSelfJoinOff
	}
	b, err := s.db.GetSharedAddressBookByName(name)
	if err != nil {
		return "", false, err
	}
	if b == nil || !b.SelfJoin {
		return name, false, ErrSelfJoinOff
	}
	tag := strings.TrimSpace(p.Tag)
	err = s.Change(b.GUID, func(d *Doc) error {
		before, _ := d.String()
		entry := map[string]any{"id": deviceID}
		if a := strings.TrimSpace(p.Alias); a != "" {
			entry["alias"] = a
		}
		if n := strings.TrimSpace(p.Note); n != "" {
			entry["note"] = n
		}
		var existing map[string]any
		for _, q := range d.Peers() {
			if PeerID(q) == deviceID {
				existing = q
			}
		}
		if tag != "" {
			if !slices.Contains(d.tagNames(), tag) {
				if err := d.AddTag(tag, tagColor(tag)); err != nil {
					return err
				}
			}
			tags := []any{}
			if existing != nil {
				tags, _ = existing["tags"].([]any)
			}
			has := false
			for _, t := range tags {
				has = has || t == tag
			}
			if !has {
				tags = append(append([]any{}, tags...), tag)
			}
			entry["tags"] = tags
		}
		if p.Password != "" {
			same := false
			if existing != nil {
				if sealed, ok := existing[SealedKey].(map[string]any); ok {
					plain, err := s.OpenEntryPassword(b.GUID, deviceID, sealed)
					same = err == nil && plain == p.Password
				}
			}
			if !same {
				entry["password"] = p.Password
				// Without the key file the device still joins, without
				// its password
				if err := s.SealEntryPassword(b.GUID, entry); errors.Is(err, ErrNoVault) {
					delete(entry, "password")
					delete(entry, SealedKey)
				} else if err != nil {
					return err
				}
			}
		}
		var err error
		if existing == nil {
			err = d.AddPeer(entry)
		} else {
			err = d.UpdatePeer(entry)
		}
		if err != nil {
			return err
		}
		if after, _ := d.String(); after == before {
			return errUnchanged
		}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return b.Name, false, nil
	}
	if err != nil {
		return b.Name, false, err
	}
	return b.Name, true, nil
}

// The names of the preset options in a system information upload.
const (
	PresetBookKey     = "preset-address-book-name"
	PresetTagKey      = "preset-address-book-tag"
	PresetAliasKey    = "preset-address-book-alias"
	PresetPasswordKey = "preset-address-book-password"
	PresetNoteKey     = "preset-address-book-note"
)

// PresetFrom reads the preset options of an upload; get returns the text
// of a member, "" for none.
func PresetFrom(get func(key string) string) Preset {
	return Preset{Book: get(PresetBookKey), Tag: get(PresetTagKey), Alias: get(PresetAliasKey),
		Password: get(PresetPasswordKey), Note: get(PresetNoteKey)}
}

// JoinPresetLogged is JoinPreset for an upload: nothing for an upload
// without a preset book, and one log line for what happened. A book that
// does not take the device is logged and otherwise ignored.
func (s *Service) JoinPresetLogged(deviceID string, p Preset, logf func(format string, args ...any)) {
	if s == nil || strings.TrimSpace(p.Book) == "" {
		return
	}
	name, changed, err := s.JoinPreset(deviceID, p)
	switch {
	case errors.Is(err, ErrSelfJoinOff):
		logf("Device %s named the address book %q, which does not take devices that add themselves: ignored", deviceID, strings.TrimSpace(p.Book))
	case err != nil:
		logf("Device %s could not join the address book %q: %v", deviceID, name, err)
	case changed:
		logf("Device %s added itself to the address book %q", deviceID, name)
	}
}
