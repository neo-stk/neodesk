package contract

import (
	"encoding/json"
	"testing"
)

// A new or changed text touches no golden: neither where an answer names
// the revision of the strings, as JSON or in a script, nor where it holds
// the texts or counts them.
func TestTextsChangeNoGolden(t *testing.T) {
	n := NewNormalizer("http://nohost.invalid:5000", "")
	cases := []struct {
		name, mediaType string
		marks           []string
		before, after   string
	}{
		{"bootstrap", "application/json", nil,
			`{"lang":{"strings_url":"/api/console/strings/zh-TW?v=3e732d429204ac7f"}}`,
			`{"lang":{"strings_url":"/api/console/strings/zh-TW?v=aa70467bccbd410b"}}`},
		{"boot script", "application/javascript", nil,
			`({"strings_url":"/api/console/strings/en?v=3e732d429204ac7f"});`,
			`({"strings_url":"/api/console/strings/en?v=aa70467bccbd410b"});`},
		{"strings", "application/json", AllTexts, `{"nav":{"devices":"Devices"}}`, `{"nav":{"devices":"Computers","users":"Users"}}`},
		{"translations", "application/json", AllTextsInData, `{"success":true,"data":{"a":"A"}}`, `{"success":true,"data":{"a":"A","b":"B"}}`},
		{"overview", "application/json", LanguageOverview,
			`{"ref_key_count":10,"languages":[{"code":"de","total_keys":10,"untranslated_keys":0,"coverage_percent":100}]}`,
			`{"ref_key_count":11,"languages":[{"code":"de","total_keys":11,"untranslated_keys":1,"coverage_percent":90.9}]}`},
		{"missing", "application/json", LanguageMissing, `{"code":"de","missing":[],"total":10,"untranslated":[]}`, `{"code":"de","missing":[],"total":11,"untranslated":["a"]}`},
	}
	for _, c := range cases {
		golden := withHandMarks(GoldenAnswer{Status: 200, Body: newBody(c.mediaType, []byte(c.before), n)}, c.marks, nil)
		if diffs := CompareAnswers(golden, Answer{Status: 200, Body: newBody(c.mediaType, []byte(c.after), n)}); len(diffs) > 0 {
			t.Errorf("%s: %q", c.name, diffStrings(diffs))
		}
	}

	// What does not come from the texts still counts
	golden := withHandMarks(GoldenAnswer{Status: 200, Body: Body{Kind: BodyJSON, JSON: json.RawMessage(cases[4].before)}}, LanguageOverview, nil)
	other := Answer{Status: 200, Body: Body{Kind: BodyJSON, JSON: json.RawMessage(`{"ref_key_count":11,"languages":[{"code":"fr","total_keys":11,"untranslated_keys":1,"coverage_percent":90.9}]}`)}}
	if diffs := CompareAnswers(golden, other); len(diffs) != 1 || diffs[0].Where != "body languages[0].code" {
		t.Errorf("another language in the overview: diffs %q, want one at its code", diffStrings(diffs))
	}
}
