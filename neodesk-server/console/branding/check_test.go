package branding

import (
	"strings"
	"testing"
)

func problemText(problems []Problem) string {
	var parts []string
	for _, p := range problems {
		text := p.Field + ":" + p.Reason
		if parts := p.Params["parts"]; parts != "" {
			text += "(" + parts + ")"
		}
		if max := p.Params["max"]; max != "" {
			text += "(" + max + ")"
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " ")
}

// CheckSettings names every value SaveBranding would store otherwise than
// given (BUGS L366, L367, L368), and nothing else.
func TestCheckSettings(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"bg_color":"red;}","login_bg_color":"#12345g","agent_bg_color":"rgb(1, 2, 3)","rdclient_bg_color":"teal","glass_color":""}`,
			"bg_color:color login_bg_color:color"},
		{`{"colors":{"accent_blue":"expression(alert(1))","bg_primary":"#0a0a0a","text_primary":"#fff","unknown":"x"}}`, "colors.accent_blue:color"},
		{`{"colors":"red"}`, "colors:color"},
		{`{"bg_gradient":"red","login_bg_gradient":"linear-gradient(red, blue);x","agent_bg_gradient":"radial-gradient(circle, #fff 0%, #000 100%)"}`,
			"bg_gradient:gradient login_bg_gradient:gradient"},
		{`{"bg_gradient":"linear-gradient(` + strings.Repeat("#111111 ", 60) + `)"}`, "bg_gradient:gradient"},
		{`{"logo_url":"javascript:alert(1)","bg_image_url":"//host/a.png","login_bg_image_url":"/../etc","agent_bg_image_url":"https://example.com/a.png","rdclient_bg_image_url":"/uploads/a.png"}`,
			"logo_url:address bg_image_url:address login_bg_image_url:address agent_bg_image_url:outside_address"},
		{`{"logo_svg":"<svg onload=\"x()\"><script>x()</script><rect/><image href=\"a.png\"/></svg>"}`, "logo_svg:svg_parts(onload, <script>, <image>)"},
		{`{"favicon_svg":"<svg><style>rect{fill:url(http://x/a)}</style><rect/></svg>"}`, "favicon_svg:svg_parts(<style>)"},
		{`{"logo_svg":"<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns:sodipodi=\"x\" sodipodi:docname=\"a.svg\"><sodipodi:namedview/><metadata>m</metadata><!-- c --><rect/></svg>"}`, ""},
		{`{"logo_svg":"<div/>","favicon_svg":""}`, "logo_svg:svg"},
		{`{"custom_css":".a { color: red }"}`, ""},
		{`{"custom_css":"<style>.a{}</style>"}`, "custom_css:custom_css"},
		{`{"custom_css":"` + strings.Repeat("a", 20001) + `"}`, "custom_css:custom_css_long(20000)"},
		{`{"theme_mode":"auto","login_promo_mode":"Slides","bg_size":"huge","rdclient_bg_size":"contain"}`, "bg_size:choice login_promo_mode:choice theme_mode:choice"},
		{`{"appearance":{"rdclient":{"rdclient_bg_size":"big"}}}`, "rdclient_bg_size:choice"},
		{`{"bg_size":{"toString":1}}`, "bg_size:choice"},
		{`{"appearance":{"rdclient":{"rdclient_bg_size":{"toString":1}}}}`, "rdclient_bg_size:choice"},
		{`{"theme_mode":"custom","login_promo_mode":"single","bg_size":""}`, ""},
		{`{"login_slides":"not a list"}`, "login_slides:slides"},
		{`{"login_slides":[null,{"image_url":"javascript:x"},{"title":"` + strings.Repeat("t", 121) + `","body":"b"}]}`,
			"login_slides.0:slides login_slides.1.image_url:address login_slides.2.title:too_long(120)"},
		{`{"login_slides":[{},{},{},{},{},{},{},{},{},{},{}]}`, "login_slides:slides"},
		{`{"appearance":{"console":{"bg_color":"x;y"}}}`, "bg_color:color"},
		{`{"app_name":"any text <b>","footer_text":"x","not_a_setting":"javascript:x"}`, ""},
		// the form's maxlength, counted as the browser counts it (an emoji is two)
		{`{"app_name":"` + strings.Repeat("n", 51) + `","app_description":"` + strings.Repeat("d", 120) + `","logo_text":"` + strings.Repeat("🚀", 16) + `"}`,
			"app_name:too_long(50) logo_text:too_long(30)"},
		{`{"appearance":{"login":{"login_title":"` + strings.Repeat("t", 81) + `","login_subtitle":"` + strings.Repeat("s", 160) + `"}},"footer_text":"` + strings.Repeat("f", 201) + `","logo_text_accent":"` + strings.Repeat("a", 31) + `"}`,
			"login_title:too_long(80) logo_text_accent:too_long(30) footer_text:too_long(200)"},
	} {
		body, err := ParseJSON([]byte(c.body))
		if err != nil {
			t.Fatal(err)
		}
		if got := problemText(CheckSettings(body, nil)); got != c.want {
			t.Errorf("%.120s\n got  %s\n want %s", c.body, got, c.want)
		}
	}
}

// A value that is stored already is not refused: the form sends hidden
// settings back as they are.
func TestCheckSettingsLeavesStoredValues(t *testing.T) {
	current := object("bg_gradient", "javascriptalert(1))", "bg_color", "#102030", "colors", object("accent_blue", "nope"))
	body, _ := ParseJSON([]byte(`{"bg_gradient":"javascriptalert(1))","bg_color":"red;}","colors":{"accent_blue":"nope","bg_primary":"nope"}}`))
	if got, want := problemText(CheckSettings(body, current)), "bg_color:color colors.bg_primary:color"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// What CheckSettings lets through, SaveBranding stores as it was given.
func TestCheckedValuesAreStoredAsGiven(t *testing.T) {
	for _, value := range []string{"#102030", "rgb(10, 20, 30)", "teal", "linear-gradient(135deg, #1e293b 0%, #0f172a 100%)"} {
		if got := sanitizeCSSColorValue(value); got != value {
			t.Errorf("%q is stored as %q", value, got)
		}
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 4"><a href="#x"><rect width="4" height="4" fill="#123456"/></a></svg>`
	if removed, ok := SVGRemovals(svg); !ok || len(removed) != 0 {
		t.Errorf("a clean SVG: %v %v", removed, ok)
	}
}
