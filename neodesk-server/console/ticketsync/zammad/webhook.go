package zammad

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// verifySignature verifies Zammad's HMAC signature over the exact raw wire
// body. X-Hub-Signature-256 (sha256=...) is preferred; X-Hub-Signature
// (sha1=...) is accepted as a fallback for older Zammad versions.
func verifySignature(secret string, headers http.Header, rawBody []byte) bool {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return false
	}
	if sig256 := strings.TrimSpace(headers.Get("X-Hub-Signature-256")); sig256 != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(rawBody)
		expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		return hmac.Equal([]byte(strings.ToLower(sig256)), []byte(expected))
	}
	if sig1 := strings.TrimSpace(headers.Get("X-Hub-Signature")); sig1 != "" {
		mac := hmac.New(sha1.New, []byte(secret))
		mac.Write(rawBody)
		expected := "sha1=" + hex.EncodeToString(mac.Sum(nil))
		return hmac.Equal([]byte(strings.ToLower(sig1)), []byte(expected))
	}
	return false
}

// ParseWebhook verifies the HMAC signature and extracts a RemoteChange from
// Zammad's default webhook JSON payload.
func (c *Connector) ParseWebhook(ctx context.Context, cc ticketsync.ClientContext, req ticketsync.WebhookRequest) ([]ticketsync.RemoteChange, error) {
	if !verifySignature(cc.Secrets[ticketsync.SecretWebhook], req.Headers, req.RawBody) {
		return nil, ticketsync.ErrWebhookUnauthorized
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(req.RawBody, &root); err != nil {
		return nil, ticketsync.Invalid("body", "invalid JSON webhook payload")
	}
	ticketRaw, ok := root["ticket"]
	if !ok || len(ticketRaw) == 0 || string(ticketRaw) == "null" {
		return nil, nil
	}
	var tk map[string]json.RawMessage
	if err := json.Unmarshal(ticketRaw, &tk); err != nil {
		return nil, ticketsync.Invalid("ticket", "invalid ticket object in webhook payload")
	}

	remoteID := jsonString(tk["id"])
	if remoteID == "" || remoteID == "0" {
		return nil, nil
	}

	ch := ticketsync.RemoteChange{
		RemoteID:     remoteID,
		RemoteNumber: jsonString(tk["number"]),
		RemoteURL:    c.TicketURL(cc.Connection, remoteID),
		Title:        jsonString(tk["title"]),
		UpdatedAt:    jsonString(tk["updated_at"]),
		HasTitle:     jsonString(tk["title"]) != "",
	}

	// Extract state, priority, group, owner and customer from either
	// nested objects, plain strings, or IDs (falling back to API lookup
	// only when names are absent).
	ch.State = firstNonEmpty(extractName(tk["state"]), extractName(root["state"]))
	ch.Priority = firstNonEmpty(extractName(tk["priority"]), extractName(root["priority"]))
	ch.Group = firstNonEmpty(extractName(tk["group"]), extractName(root["group"]))
	ch.Owner = firstNonEmpty(extractUserIdentifier(tk["owner"]), extractUserIdentifier(root["owner"]))
	ch.HasState = ch.State != ""
	ch.HasPriority = ch.Priority != ""

	ownerID := jsonInt64(tk["owner_id"])
	if ch.Owner != "" {
		ch.HasOwner = true
	} else if ownerID == unassignedUID || (hasKey(tk, "owner_id") && ownerID == 0) {
		ch.HasOwner = true
		ch.Owner = ""
	}

	if cu := firstUserObject(tk["customer"], root["customer"]); cu != nil {
		ch.CustomerName = cu.displayName()
		ch.CustomerEmail = cu.Email
	}

	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	needRefs := (!ch.HasState && jsonInt64(tk["state_id"]) > 0) ||
		(!ch.HasPriority && jsonInt64(tk["priority_id"]) > 0) ||
		(ch.Group == "" && jsonInt64(tk["group_id"]) > 0)
	if needRefs {
		if states, prios, groups, err := api.loadRefs(ctx); err == nil {
			if !ch.HasState {
				if name := states[jsonInt64(tk["state_id"])]; name != "" {
					ch.State = name
					ch.HasState = true
				}
			}
			if !ch.HasPriority {
				if name := prios[jsonInt64(tk["priority_id"])]; name != "" {
					ch.Priority = name
					ch.HasPriority = true
				}
			}
			if ch.Group == "" {
				ch.Group = groups[jsonInt64(tk["group_id"])]
			}
		}
	}
	if !ch.HasOwner && ownerID > unassignedUID {
		var u zUser
		if err := api.doJSON(ctx, http.MethodGet, "/api/v1/users/"+strconv.FormatInt(ownerID, 10), nil, &u); err == nil && u.ID > 0 {
			ch.Owner = u.identifier()
			ch.HasOwner = true
		}
	}

	// Articles may be nested under ticket.article or top-level article, as
	// an object or array.
	articles := parseArticles(tk["article"])
	if len(articles) == 0 {
		articles = parseArticles(root["article"])
	}
	for i, art := range articles {
		if art.ID == 0 {
			continue
		}
		body := articlePlainText(art)
		if i == 0 && ch.Description == "" {
			ch.Description = body
		}
		ch.Comments = append(ch.Comments, toCommentChange(art, body))
	}
	return []ticketsync.RemoteChange{ch}, nil
}

func parseArticles(raw json.RawMessage) []zArticle {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '[' {
		var list []zArticle
		if json.Unmarshal(raw, &list) == nil {
			return list
		}
		return nil
	}
	if raw[0] == '{' {
		var one zArticle
		if json.Unmarshal(raw, &one) == nil {
			return []zArticle{one}
		}
	}
	return nil
}

func extractName(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if raw[0] == '{' {
		var obj struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			return strings.TrimSpace(obj.Name)
		}
	}
	return ""
}

func extractUserIdentifier(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if raw[0] == '{' {
		var u zUser
		if json.Unmarshal(raw, &u) == nil {
			if u.ID == unassignedUID {
				return ""
			}
			return u.identifier()
		}
	}
	return ""
}

func firstUserObject(raws ...json.RawMessage) *zUser {
	for _, raw := range raws {
		raw = json.RawMessage(strings.TrimSpace(string(raw)))
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var u zUser
		if json.Unmarshal(raw, &u) == nil && (u.Email != "" || u.Firstname != "" || u.Lastname != "" || u.Login != "") {
			return &u
		}
	}
	return nil
}

func jsonString(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return fmt.Sprintf("%s", raw)
}

func jsonInt64(raw json.RawMessage) int64 {
	s := jsonString(raw)
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func hasKey(m map[string]json.RawMessage, k string) bool {
	v, ok := m[k]
	return ok && len(strings.TrimSpace(string(v))) > 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
