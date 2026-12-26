package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/chatstore"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
)

// A chat file's links say who may download it: the account that uploaded
// it, and the conversations it was shared into. The upload names no
// conversation, and the API server keeps no trace of a shared file (a
// file_share frame is passed on, not stored), so the console notes both
// itself, in <files folder>/.links/<file id>, one JSON object a line:
// {"owner":<account id>} from the upload, {"conversation":"<id>"} for
// every share.
const linksFolder = ".links"

// link is one line of a file's links. Since A242 an upload also notes
// what the file is ({"meta":{...}}), and a device's upload its device
// ({"device":"<id>"}) in place of an owner account.
type link struct {
	Owner        int64     `json:"owner,omitempty"`
	Device       string    `json:"device,omitempty"`
	Conversation string    `json:"conversation,omitempty"`
	Meta         *fileMeta `json:"meta,omitempty"`
}

// fileMeta is what an upload notes of its file: the name it had, the
// type the console found in its bytes, its size and, for a picture, its
// size in pixels.
type fileMeta struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// fileLinks are the links of one file.
type fileLinks struct {
	owner         int64
	device        string
	conversations []string
	meta          fileMeta
}

// readLinks reads the links of file id; a file without links has none.
func readLinks(dir, id string) (fileLinks, error) {
	var out fileLinks
	f, err := os.Open(filepath.Join(dir, linksFolder, id))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("read the links of chat file %s: %w", id, err)
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var l link
		if json.Unmarshal(lines.Bytes(), &l) != nil {
			continue
		}
		if l.Owner != 0 && out.owner == 0 {
			out.owner = l.Owner
		}
		if l.Device != "" && out.device == "" {
			out.device = l.Device
		}
		if l.Meta != nil && out.meta.Name == "" {
			out.meta = *l.Meta
		}
		if l.Conversation != "" {
			out.conversations = append(out.conversations, l.Conversation)
		}
	}
	if err := lines.Err(); err != nil {
		return out, fmt.Errorf("read the links of chat file %s: %w", id, err)
	}
	return out, nil
}

// addLink appends a line to the links of file id.
func addLink(dir, id string, l link) error {
	line, err := json.Marshal(l)
	if err != nil {
		return err
	}
	folder := filepath.Join(dir, linksFolder)
	if err := os.MkdirAll(folder, 0o777); err != nil {
		return fmt.Errorf("make the links folder of the chat files: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(folder, id), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
	if err != nil {
		return fmt.Errorf("open the links of chat file %s: %w", id, err)
	}
	_, err = f.Write(append(line, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write the links of chat file %s: %w", id, err)
	}
	return nil
}

// findFile is the name of the stored file of id: the id itself or the id
// and an extension; "" when there is none.
func findFile(dir, id string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() == id || strings.HasPrefix(entry.Name(), id+".") {
			return entry.Name(), nil
		}
	}
	return "", nil
}

// mayDownload reports whether the account may download file id: it
// uploaded the file, it reads a conversation the file was shared into, as
// members says (Hub.MayRead), or it sees every device and the file went
// into no conversation members knows (the only way to a file without
// links, such as one uploaded before links were kept, or one shared under
// an id of version 1). Without members (a relay without the chat of
// version 2) the device scope decides, and every chat user reads a direct,
// group or team conversation, as before.
func mayDownload(ctx context.Context, dir string, scope Scope, user *session.User, id string, members func(ctx context.Context, user *session.User, conv string) bool) (bool, error) {
	if user == nil {
		return false, nil
	}
	links, err := readLinks(dir, id)
	if err != nil {
		return false, err
	}
	if links.owner != 0 && links.owner == user.ID {
		return true, nil
	}
	known := false
	for _, conversation := range links.conversations {
		kind := chatstore.KindOf(conversation)
		switch {
		case members != nil:
			known = known || kind != chatstore.ConvLegacy
			if members(ctx, user, conversation) {
				return true, nil
			}
		case kind == chatstore.ConvDirect || kind == chatstore.ConvGroup || kind == chatstore.ConvTeam:
			return true, nil
		default:
			if seen, _ := scope.sees(ctx, user, conversation); seen {
				return true, nil
			}
		}
	}
	return !known && scope.unlimited(ctx, user), nil
}

// shareFile notes that file id was shared into a conversation, when the
// account that shared it may download it (mayDownload, with the same
// members) and the file is there. A share of anything else changes nothing.
func shareFile(ctx context.Context, dir string, scope Scope, user *session.User, id, conversation string, members func(ctx context.Context, user *session.User, conv string) bool) error {
	if dir == "" || !isFileID(id) || conversation == "" {
		return nil
	}
	name, err := findFile(dir, id)
	if err != nil || name == "" {
		return err
	}
	allowed, err := mayDownload(ctx, dir, scope, user, id, members)
	if err != nil || !allowed {
		return err
	}
	links, err := readLinks(dir, id)
	if err != nil {
		return err
	}
	for _, known := range links.conversations {
		if known == conversation {
			return nil
		}
	}
	return addLink(dir, id, link{Conversation: conversation})
}
