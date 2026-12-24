package contract

// The marks of answers that hold the console's texts or count them. They
// change with every new or changed text, so a golden keeps none of it: two
// changes that each add a text touch no golden. What the texts and the
// counts must be is tested in console/i18n, on the language files.
var (
	// LanguageOverview marks GET /api/panel/languages.
	LanguageOverview = []string{
		"ref_key_count", "languages[*].total_keys", "languages[*].untranslated_keys", "~languages[*].coverage_percent",
	}
	// LanguageMissing marks GET /api/panel/languages/:code/missing.
	LanguageMissing = []string{"total", "untranslated[#]"}
	// AllTexts marks an answer that is a language's texts.
	AllTexts = []string{FreeForm + rootPath}
	// AllTextsInData marks an answer with a language's texts in data.
	AllTextsInData = []string{FreeForm + "data"}
	// DatabaseStats marks GET /api/database/stats: the tables, which every
	// new table changes, their rows and the size of the database.
	DatabaseStats = []string{"tables[#]", "tables[*].count", FreeForm + "tables[*].name", FreeForm + "size_bytes"}
)
