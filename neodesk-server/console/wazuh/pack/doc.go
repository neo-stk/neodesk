// Package pack writes the content pack for Wazuh 4.x from the catalogue:
// the decoder and the rules for the events NeoDesk sends to Wazuh, the
// test vectors and a manifest. `neodesk-server wazuh pack export` writes
// it to a folder, contrib/wazuh/pack holds the default build, and the
// installer in NeoDesk (console/wazuh) uploads the same files through
// Wazuh's API.
//
// # Files
//
//	0011-neodesk_decoders.xml     -> /var/ossec/etc/decoders
//	0011-neodesk_rules.xml        -> /var/ossec/etc/rules
//	0012-neodesk_correlation.xml  -> /var/ossec/etc/rules
//	neodesk-* (five lists)        -> /var/ossec/etc/lists, declared in ossec.conf
//	neodesk_vectors.jsonl            one test event per line with the rule it must raise
//	neodesk_sequences.jsonl          one test of a correlation rule per line: events in order
//	manifest.json                    pack version, base, rule ids, files, lists and their hashes
//
// The 0011 makes Wazuh load the files right after its rule templates and
// before a site's own files (see DecodersFile). Every XML file starts with
// Marker, a line for people; the export uses it not to overwrite a file it
// didn't write. The installer trusts only its record of what it installed.
//
// JSON lines that a Wazuh agent reads from a file or that arrive through
// POST /events are decoded by Wazuh's own JSON decoder. The decoder file
// adds the syslog case: a line whose RFC 3164 header names the program
// neodesk, which the stock JSON decoder never takes.
//
// # Rules
//
// The rule tree is the catalogue's (catalogue.Root, catalogue.Categories,
// catalogue.Rows with their Parent and Match): every rule but the root
// has an if_sid on its parent and a field match per predicate. Rule ids
// are the pack's base (catalogue.DefaultBase unless the export is given
// another) plus the row's offset, and the 1000 ids from the base must lie
// in Wazuh's range for custom rules, 100000 to 120000. Rows without a
// parent make no rule.
//
// Field matches are PCRE2, case-sensitive and anchored at both ends with
// ^ and \z ($ would also take a value with a newline at its end). Letters,
// digits, _ and - stand for themselves, a regex character gets a
// backslash, and any other byte is written as \x{hh}: Wazuh's XML reader
// doesn't decode entities, so &amp; in a rule file would match the five
// characters, not &. For the same reason a description with <, >, & or
// $( (Wazuh fills in $(field) with the event's value) is refused instead
// of written.
//
// Groups: every rule is in neodesk (the file's group), and its own
// groups and compliance tags go into <group> as Wazuh 4.x wants them:
// neodesk_session, authentication_failed, pci_dss_10.2.4, gdpr_IV_32.2,
// hipaa_164.312.b, nist_800_53_AC.7, tsc_CC6.1. MITRE ids go into
// <mitre>. Descriptions are the catalogue's with "NeoDesk: " before them.
//
// # Version
//
// The pack's version is a number that goes up by one whenever the bytes
// of the pack built at the default base change. versions.tsv lists every
// version with the SHA-256 of the pack it stands for (the decoder, rules
// and vectors without their header lines); Generate refuses to build a
// pack the list doesn't name, and TestPackIsCheckedIn -update appends the
// next number. A pack exported with another base has the same version and
// says its base in the manifest and in each file's header.
//
// # Vectors
//
// One JSON object per line: the event line to send, the rule offset it
// must reach (-1 for none of the pack's rules), level, groups, compliance
// tags and MITRE ids. They are the catalogue's vectors (a row's sample,
// the audit.entry and signin.* rows with an action the pack has no rule
// for) and cases the generator adds: near misses of every key (one byte
// short, one byte more, the first letter's case flipped, a dot replaced),
// values with regex characters, an audit entry without an action, an
// event without a type (root rule only) and the same event from another
// integration (no rule of the pack).
//
// Every vector gets an acting account and address of its own, so the one
// logtest session they share never adds up to a correlation rule.
//
// # Correlation rules, lists and sequences
//
// The correlation rules of the catalogue (catalogue.Correlations)
// go into a file of their own, so a site can leave them all out with
// <rule_exclude>, and can replace one with overwrite="yes". Each hangs on
// the rules of the rows it looks at (if_sid), counts by frequency and
// timeframe with if_matched_sid (Wazuh takes one id) or if_matched_group,
// compares fields with same_field and different_field, looks up lists by
// their path in etc/lists and checks the manager's clock with time and
// weekday.
//
// The lists (catalogue.Lists) ship with a header and no entries. A CDB
// list has no comments; Wazuh skips a line without a colon, so no header
// line has one. The manifest describes each list: its path for ossec.conf,
// what a key and a value hold and the patterns NeoDesk writes them by, and
// the rules that look it up.
//
// The sequences file has one line per test of a correlation rule: the
// steps with the rule each must raise (a vector's expectation), the
// lists the test needs, and for a rule on the clock the rule for each
// condition of the manager's clock.
//
// The manifest keeps every key of version 4 with its meaning (rules counts
// the rules of RulesFile) and adds correlation_rules, sequences and lists;
// files lists the new files with the kinds correlation, list and
// sequences.
package pack
