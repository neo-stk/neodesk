package meshcentral

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

var macAddrRe = regexp.MustCompile(`(?i)(?:[0-9a-f]{2}[:-]){5}[0-9a-f]{2}`)

// wakeMACs lists the hardware addresses of an agent's netinfo message, the
// one to wake the device by first: the network with a default gateway goes
// before one without, such as Docker's bridges, and a cable before Wi-Fi.
func wakeMACs(data []byte) []string {
	var msg struct {
		Netif2 map[string][]struct {
			MAC     string `json:"mac"`
			Type    string `json:"type"`
			Gateway string `json:"gateway"`
		} `json:"netif2"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return nil
	}
	ranks := map[string]int{}
	for _, addresses := range msg.Netif2 {
		for _, a := range addresses {
			mac := normalizeMAC(a.MAC)
			if macAddrRe.FindString(mac) != mac || mac == "" || mac == "00:00:00:00:00:00" {
				continue
			}
			rank := 1
			if a.Gateway != "" {
				rank += 2
			}
			if a.Type != "wireless" {
				rank++
			}
			ranks[mac] = max(ranks[mac], rank)
		}
	}
	macs := slices.Collect(maps.Keys(ranks))
	slices.SortFunc(macs, func(a, b string) int {
		return cmp.Or(cmp.Compare(ranks[b], ranks[a]), cmp.Compare(a, b))
	})
	return macs
}

// MeshMACFromPeerConfig extracts the first MAC from stored mesh agent telemetry.
func MeshMACFromPeerConfig(database db.Database, peerID string) string {
	for _, key := range []string{"mesh_netinfo_" + peerID, "mesh_last_msg_" + peerID, "mesh_coreinfo_" + peerID} {
		raw, _ := database.GetConfig(key)
		if raw == "" {
			continue
		}
		if mac := macFromMeshJSON(raw); mac != "" {
			return mac
		}
	}
	return ""
}

func macFromMeshJSON(raw string) string {
	if m := macAddrRe.FindString(raw); m != "" {
		return normalizeMAC(m)
	}
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return ""
	}
	return findMacValue(obj)
}

func findMacValue(v interface{}) string {
	switch t := v.(type) {
	case string:
		if m := macAddrRe.FindString(t); m != "" {
			return normalizeMAC(m)
		}
	case map[string]interface{}:
		for _, key := range []string{"mac", "macs", "macaddress", "hwaddr"} {
			if val, ok := t[key]; ok {
				if mac := findMacValue(val); mac != "" {
					return mac
				}
			}
		}
		for _, val := range t {
			if mac := findMacValue(val); mac != "" {
				return mac
			}
		}
	case []interface{}:
		for _, item := range t {
			if mac := findMacValue(item); mac != "" {
				return mac
			}
		}
	}
	return ""
}

func normalizeMAC(mac string) string {
	mac = strings.TrimSpace(mac)
	mac = strings.ReplaceAll(mac, "-", ":")
	return strings.ToLower(mac)
}

// PeersWithMAC lists the mesh devices whose last agent messages name the
// hardware address (any spelling), by device id.
func PeersWithMAC(database db.Database, mac string) []string {
	want := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(mac)))
	if want == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, prefix := range []string{"mesh_netinfo_", "mesh_last_msg_", "mesh_coreinfo_"} {
		rows, err := database.ListConfigByPrefix(prefix)
		if err != nil {
			continue
		}
		for _, row := range rows {
			id := strings.TrimPrefix(row.Key, prefix)
			if id == "" || seen[id] {
				continue
			}
			for _, mac := range macAddrRe.FindAllString(row.Value, -1) {
				if strings.ReplaceAll(normalizeMAC(mac), ":", "") == want {
					seen[id] = true
					out = append(out, id)
					break
				}
			}
		}
	}
	return out
}
