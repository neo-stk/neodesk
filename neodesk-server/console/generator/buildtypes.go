package generator

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
)

// ProductCompanion is the one product the generator builds: NeoDesk
// Companion. Its value is the product name rows, profiles and the signed
// configuration have carried since before the rename, which templates
// built before it read; it stays. Rows of the old Go Support Agent
// ("agent", "support-agent", ...) and of the RdClient desktop product,
// which is gone, count as this product, and so does the new name
// neodesk-companion.
const ProductCompanion = "neodesk-support"

// ProductCompanionName is the Companion's product name since the rename,
// read as ProductCompanion.
const ProductCompanionName = "neodesk-companion"

// IsCompanionBundle reports whether a bundle row's profile was made by the
// template generator (version 2): its sku or generator_kind is
// neodesk-support (or neodesk-companion) or its generator_version is 2 or more. Rows left from
// before have none of these. raw is the branding column: text or a parsed
// object.
func IsCompanionBundle(raw any) bool {
	branding := parseBundleBranding(raw)
	if sku, kind := prop(branding, "sku"), prop(branding, "generator_kind"); sku == ProductCompanion || kind == ProductCompanion || sku == ProductCompanionName || kind == ProductCompanionName {
		return true
	}
	return jsNumber(prop(branding, "generator_version")) >= 2
}

// parseBundleBranding is the branding column as an object: {} for an
// empty column, text that does not parse, or JSON that is no object.
func parseBundleBranding(raw any) any {
	if !truthy(raw) {
		return nil
	}
	text, isText := raw.(string)
	if !isText {
		return raw
	}
	v, err := parseJSON(text)
	if err != nil || !isObject(v) {
		return nil
	}
	return v
}

// isQueuedBuildStatus reports "queued" and the older "pending", in any
// letter case and with space around.
func isQueuedBuildStatus(status string) bool {
	switch jsbind.ToLower(httpx.TrimJS(status)) {
	case "queued", "pending":
		return true
	}
	return false
}

// normalizeBuildStatus is the status a build row is stored with: "queued"
// for both queue names, the status in lower case otherwise, and "queued"
// for an empty one.
func normalizeBuildStatus(status string) string {
	value := jsbind.ToLower(httpx.TrimJS(status))
	if isQueuedBuildStatus(value) {
		return "queued"
	}
	if value == "" {
		return "queued"
	}
	return value
}
