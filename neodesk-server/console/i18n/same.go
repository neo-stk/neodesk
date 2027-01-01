package i18n

import (
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/sets"
)

// The translations page counts a text a language has word for word as in
// English (letter case aside) as not translated yet (#390), unless the
// language writes it the same: a text without a word of three letters or
// more, a word in capitals (CPU, JSON, SAML) or with a digit (x86,
// Base64), a product or protocol name, an email address, and the words of
// the lists below.

var (
	// placeholders are {name} and {{name}}.
	placeholders = regexp.MustCompile(`\{\{?\w+\}?\}`)
	// productNames are names that stay as they are in every language.
	productNames = regexp.MustCompile(`NeoDesk(?: (?:Companion|Desktop|Viewer|Server|Console|Agent))?|Companion|RustDesk|MeshCentral|Mesh ?Agent|MeshID|Google Fonts|Wake-on-LAN|Wazuh|NeoPBX|Zammad|Common Event Format|Assertion Consumer Service|Entity ID|NameID|Windows Server|Rocky Linux|SDK Studio|Print Screen`)
	// emailAddresses are example addresses such as operator@example.com.
	emailAddresses = regexp.MustCompile(`[\w.+-]+@[\w-]+(?:\.[\w-]+)+`)
	// textWords are the words of a text, digits ("Base64"), apostrophes
	// and hyphens included.
	textWords = regexp.MustCompile(`[\p{L}][\p{L}\p{N}'’-]*`)
)

// namesEverywhere are names and loanwords every language writes as English.
var namesEverywhere = wordSet(`windows macos linux android ios docker kubernetes slack discord telegram ntfy gotify
	pushover syslog webhook webhooks base64 starttls cron mesh powershell chromeos modbus iot debian ubuntu rhel
	fedora almalinux intel mbit facility bucket github`)

// latinLoanwords are the computing words the languages in Latin script
// take over from English as they are.
var latinLoanwords = wordSet(`chat ticket tickets token tokens host hostname port ports terminal script scripts
	hardware software logo ping proxy shell kernel hash online offline server browser e-mail email website
	codec firmware relay min emoji beta demo internet alias antivirus firewall touchpad payload zoom mirror`)

// latinScript are the languages written in Latin script.
var latinScript = map[string]bool{"cs": true, "da": true, "de": true, "es": true, "fi": true, "fr": true,
	"hu": true, "id": true, "it": true, "nb": true, "nl": true, "pl": true, "pt": true, "ro": true, "sv": true,
	"tr": true, "vi": true}

// sameInLanguage are further words a language writes as English does.
var sameInLanguage = map[string]map[string]bool{
	"de": wordSet(`adapter alias app auto branding bucket claims client code compliance computer container
		dashboards demo details display domain downloads emoji export facility format gateway
		header images import info intel internet layout link links live mail mails name normal
		operator optional organisation passkey passkeys pause payload person position region
		scopes status support system tag tags team teams test text tooltip touch touchpad
		transport updates version workflow workflows zoom mbit indigo cyan admin administrator cluster indexer
		agent audio backup bit bronze debug desktop filter heartbeat hotfixes information obsidian
		original remote scan sign-on signal single slug standard start`),
	"fr": wordSet(`actions action description version type message messages session sessions options
		conditions transport format formats source note notes total pages service minutes information
		code stable administration agent architecture architectures audio bronze client
		communication companions condition confirmation console conversations cyan danger date
		direct documentation image images indigo info invitation invitations local machine
		maintenance mobile mode normal notifications option organisation page pause pauses
		performance phase portable position production public question questions score services signal site
		sites sources standard table test violet workflow workflows`),
	"nl": wordSet(`status details type platform open tags processor product operator account accounts filter
		database transport camera code passkeys adapter agent amber app auto client companions monitoring
		compliance computer computers console container cluster dashboard dashboards debounce desktop
		direct downloads feedback gateway images indigo label link machine mailbox media metrics
		node passkey printer protocol scan score servers services hotfixes slug subnet tag team teams test titanium
		toolkit tooltip updates uptime violet workflow workflows`),
	"sv": wordSet(`status system version text type processor filter support info export format adapter
		agent app container cyan disk gateway indigo information live media obsidian operator
		organisation period person policy position prefix process program region standard start
		team test transport under`),
	"da": wordSet(`status system type version platform start note tags processor filter support info
		database details adapter administration administrator agent app bit branding bronze
		companions compliance computer container cyan dashboards debounce debug desktop disk for
		format gateway header images indigo invitation layout link links live log mine node
		normal obsidian organisation output pause person position printer program region scan
		score send signal slug standard stop subnet tag team teams test transport upload violet
		workflow workflows`),
	"nb": wordSet(`status system type start filter info database format adapter administrator agent app
		container cyan disk for full gateway gradient header indigo media mine node normal
		obsidian pause person policy program region send signal slug standard team test transport`),
	"pl": wordSet(`status system folder operator alert transport format administrator monitoring start auto
		link agent gradient program region separator tag test`),
	// cs: the Wazuh texts say "Wazuh manager" as Wazuh's own documentation does
	"cs": wordSet(`text server role monitoring interval agent bearer disk docker-compose export heartbeat
		import program test workflow yml manager`),
	"ro": wordSet(`status folder text system operator general transport format administrator agent audio
		client cluster computer container desktop direct experimental generic gradient indigo link local
		manual normal obsidian prefix program protocol separator standard test valid violet`),
	"id": wordSet(`status folder target system platform operator filter transport admin administrator audio
		bit data debounce debug disk display domain file format header info label log manual
		media mode monospace node normal obsidian passkey platinum printer program sans-serif
		serif slide subnet super tag titanium valid`),
	"it": wordSet(`password account backup database app audio client computer console container debug
		desktop directory file gateway header home layout link log media output passkey report reset
		slide standard system tag team tooltip workflow`),
	"es": wordSet(`general actor audio color companions error experimental local manual normal roles`),
	"tr": wordSet(`platform disk normal program test`),
	"hu": wordSet(`platform adapter program`),
	"ar": wordSet(`shell`),
	"fi": wordSet(`indigo media`),
	"hi": wordSet(`shell`),
	// The Wazuh texts say "Wazuh manager" as Wazuh's own documentation does
	"vi": wordSet(`manager`),
	"pt": wordSet(`app bronze companions debounce desktop experimental gateway link local manual normal`),
}

func wordSet(text string) map[string]bool {
	set := sets.Of(strings.Fields(text)...)
	return set
}

// englishCopy reports whether value, a text of language lang, is the
// English text english word for word and so not translated yet.
func englishCopy(lang, value, english string) bool {
	if lang == "en" || !strings.EqualFold(value, english) {
		return false
	}
	text := productNames.ReplaceAllString(placeholders.ReplaceAllString(emailAddresses.ReplaceAllString(value, ""), ""), "")
	own := sameInLanguage[lang]
	for _, w := range textWords.FindAllString(text, -1) {
		if len([]rune(w)) < 3 || strings.ToUpper(w) == w || strings.ContainsAny(w, "0123456789") {
			continue
		}
		lower := strings.ToLower(w)
		if namesEverywhere[lower] || own[lower] || (latinScript[lang] && latinLoanwords[lower]) {
			continue
		}
		return true
	}
	return false
}
