package humanize

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// cldr.json and locales.json are written by gen/gen.ts from the CLDR
// version pinned in gen/package.json. Don't edit them by hand.
var (
	//go:embed cldr.json
	cldrJSON []byte
	//go:embed locales.json
	localesJSON []byte
)

type localeData struct {
	CLDR     string `json:"cldr"`
	Calendar string `json:"calendar"`
	Patterns struct {
		Date     string            `json:"date"`
		LongDate string            `json:"longDate"`
		DateTime map[string]string `json:"dateTime"`
	} `json:"patterns"`
	Months   map[string][]string `json:"months"`
	AM       string              `json:"am"`
	PM       string              `json:"pm"`
	Eras     []string            `json:"eras"`
	Flexible *struct {
		Hours []string `json:"hours"`
		Noon  string   `json:"noon"`
	} `json:"flexible"`
	Number struct {
		Digits          string `json:"digits"`
		Decimal         string `json:"decimal"`
		Group           string `json:"group"`
		CurrencyDecimal string `json:"currencyDecimal"`
		CurrencyGroup   string `json:"currencyGroup"`
		Minus           string `json:"minus"`
		PercentSign     string `json:"percentSign"`
		MinGrouping     int    `json:"minGrouping"`
		Pattern         string `json:"pattern"`
		Percent         string `json:"percent"`
		Currency        string `json:"currency"`
	} `json:"number"`
	Symbols         map[string]string `json:"symbols"`
	CurrencyFormats map[string]struct {
		Pattern string `json:"pattern"`
		Decimal string `json:"decimal"`
		Group   string `json:"group"`
	} `json:"currencyFormats"`
	Units  map[string]map[string]string `json:"units"`
	Plural string                       `json:"plural"`

	tag     string
	lang    string
	region  string
	digits  []string
	plurals pluralRules
	decimal numberPattern
	percent numberPattern
	money   numberPattern
}

type localeList struct {
	CLDR      string            `json:"cldr"`
	Languages map[string]string `json:"languages"`
	Aliases   map[string]string `json:"aliases"`
	Locales   []LocaleInfo      `json:"locales"`
}

// LocaleInfo is one Formats locale the console offers: its BCP 47 tag and
// the English names of its language and region.
type LocaleInfo struct {
	Tag      string `json:"tag"`
	Language string `json:"language"`
	Region   string `json:"region"`
}

var (
	cldrVersion string
	locales     map[string]*localeData
	list        localeList
)

func init() {
	if err := load(cldrJSON, localesJSON); err != nil {
		panic("humanize: " + err.Error())
	}
}

func load(data, listData []byte) error {
	var raw struct {
		CLDR    string                       `json:"cldr"`
		Plurals map[string]map[string]string `json:"plurals"`
		Locales map[string]*localeData       `json:"locales"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("cldr.json: %w", err)
	}
	var l localeList
	if err := json.Unmarshal(listData, &l); err != nil {
		return fmt.Errorf("locales.json: %w", err)
	}
	if l.CLDR != raw.CLDR {
		return fmt.Errorf("locales.json is from CLDR %s, cldr.json from %s", l.CLDR, raw.CLDR)
	}
	plurals := map[string]pluralRules{}
	for key, rules := range raw.Plurals {
		p, err := parsePluralRules(rules)
		if err != nil {
			return fmt.Errorf("plural rules %s: %w", key, err)
		}
		plurals[key] = p
	}
	for tag, d := range raw.Locales {
		d.tag = tag
		d.lang, d.region, _ = strings.Cut(tag, "-")
		for _, r := range d.Number.Digits {
			d.digits = append(d.digits, string(r))
		}
		if len(d.digits) != 10 {
			return fmt.Errorf("%s: %d digits", tag, len(d.digits))
		}
		var ok bool
		if d.plurals, ok = plurals[d.Plural]; !ok {
			return fmt.Errorf("%s: no plural rules %q", tag, d.Plural)
		}
		var err error
		if d.decimal, err = parseNumberPattern(d.Number.Pattern); err != nil {
			return fmt.Errorf("%s: %w", tag, err)
		}
		if d.percent, err = parseNumberPattern(d.Number.Percent); err != nil {
			return fmt.Errorf("%s: %w", tag, err)
		}
		if d.money, err = parseNumberPattern(d.Number.Currency); err != nil {
			return fmt.Errorf("%s: %w", tag, err)
		}
		for _, cycle := range []string{"auto", "h12", "h23"} {
			if d.Patterns.DateTime[cycle] == "" {
				return fmt.Errorf("%s: no %s pattern", tag, cycle)
			}
		}
	}
	for _, info := range l.Locales {
		if raw.Locales[info.Tag] == nil {
			return fmt.Errorf("locales.json lists %s, cldr.json has no data for it", info.Tag)
		}
	}
	for lang, tag := range l.Languages {
		if raw.Locales[tag] == nil {
			return fmt.Errorf("default %s of %s has no data", tag, lang)
		}
	}
	for alias, tag := range l.Aliases {
		if raw.Locales[tag] == nil {
			return fmt.Errorf("alias %s points to %s, which has no data", alias, tag)
		}
	}
	cldrVersion, locales, list = raw.CLDR, raw.Locales, l
	return nil
}

// Locales lists the Formats locales the console offers, in the order of
// locales.json.
func Locales() []LocaleInfo {
	return append([]LocaleInfo(nil), list.Locales...)
}
