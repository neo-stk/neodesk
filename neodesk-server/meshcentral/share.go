package meshcentral

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// MeshShareGrant is a signed link to a mesh agent's desktop. It ends by itself,
// at most a day after it was made. The share button makes guest links.
type MeshShareGrant struct {
	PeerID    string     `json:"peer_id"`
	CreatedBy string     `json:"created_by"`
	ExpiresAt httpx.Time `json:"expires_at"`
	ViewOnly  bool       `json:"view_only"`
	// CreatedByToken is the public id of the console API token the link
	// was made with, "" for none: the end of that token ends the link.
	CreatedByToken string `json:"created_by_token,omitempty"`
}

const meshShareConfigPrefix = "mesh_share_"

// ValidateShareGrant returns grant metadata when token is valid for peerID.
func (g *Gateway) ValidateShareGrant(token, peerID string) (*MeshShareGrant, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("missing share token")
	}
	raw, err := g.db.GetConfig(meshShareConfigPrefix + token)
	if err != nil || raw == "" {
		return nil, fmt.Errorf("invalid or expired share link")
	}
	var grant MeshShareGrant
	if err := json.Unmarshal([]byte(raw), &grant); err != nil {
		return nil, fmt.Errorf("invalid share grant")
	}
	if grant.PeerID != peerID {
		return nil, fmt.Errorf("share link does not match device")
	}
	if time.Now().After(grant.ExpiresAt.Time) {
		g.db.SetConfig(meshShareConfigPrefix+token, "")
		return nil, fmt.Errorf("share link expired")
	}
	return &grant, nil
}
