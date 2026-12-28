package mailintake

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"path"
	"regexp"
	"strings"

	"golang.org/x/text/encoding/htmlindex"
)

// The limits of what is read out of one mail.
const (
	// MaxFiles is the most files a mail brings into a ticket, as many as
	// the app on a computer sends with one.
	MaxFiles = 10
	// MaxFileSize is the largest file a ticket takes: 25 MB.
	MaxFileSize = 25_000_000
	// MaxText is the longest text of a ticket's description or a comment
	// made from a mail, in characters; the rest is cut.
	MaxText = 20000
	// MaxTitle is the longest ticket title made from a subject.
	MaxTitle = 200
	// maxDepth and maxParts bound a mail's nesting and its number of
	// parts, so a crafted mail can't keep the reader busy.
	maxDepth = 8
	maxParts = 200
)

// File is a file a mail carried.
type File struct {
	Name string
	Type string
	Data []byte
}

// Parsed is what the intake reads out of a mail.
type Parsed struct {
	// MessageID is the mail's Message-ID in angle brackets. A mail
	// without one gets one made from its bytes, so the same mail is known
	// when it is fetched twice.
	MessageID string
	// InReplyTo and References are the Message-IDs the mail answers,
	// each in angle brackets.
	InReplyTo  []string
	References []string
	// FromAddr is the sender's address in lower case, "" when the mail
	// names none; FromName the name beside it.
	FromAddr string
	FromName string
	Subject  string
	// Text is the mail's text: its plain text part, else its HTML part as
	// text.
	Text  string
	Files []File
	// Dropped names the files that were not kept: too large, or more
	// than MaxFiles.
	Dropped []string
	Header  mail.Header
	// Report says the mail is a delivery report (multipart/report).
	Report bool
}

var errNoHeader = errors.New("the mail has no readable header")

// words decodes the encoded words of a header (=?charset?b?...?=).
var words = &mime.WordDecoder{CharsetReader: charsetReader}

// charsetReader reads text of a charset as UTF-8. An unknown charset is
// read as it is; clean then drops what is no UTF-8.
func charsetReader(label string, r io.Reader) (io.Reader, error) {
	label = strings.ToLower(strings.TrimSpace(label))
	switch label {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		return r, nil
	}
	enc, err := htmlindex.Get(label)
	if err != nil {
		return r, nil
	}
	return enc.NewDecoder().Reader(r), nil
}

// clean makes stored text of what a mail held: valid UTF-8, line feeds
// for line ends, and no NUL, which PostgreSQL refuses in a text.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\x00", "")
}

// oneLine is clean text without line breaks and control characters, for a
// subject, a name or a file name.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, clean(s))
	return strings.Join(strings.Fields(s), " ")
}

func decodeHeader(v string) string {
	if d, err := words.DecodeHeader(v); err == nil {
		return oneLine(d)
	}
	return oneLine(v)
}

var messageID = regexp.MustCompile(`<[^<>\s]{1,300}>`)

// ids are the Message-IDs a header names, each once and in order.
func ids(values ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		for _, id := range messageID.FindAllString(v, 50) {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

var bareAddress = regexp.MustCompile(`[^\s<>"(),;:]+@[^\s<>"(),;:]+`)

// sender reads the From header: the first address and its name.
func sender(from string) (addr, name string) {
	p := mail.AddressParser{WordDecoder: words}
	if list, err := p.ParseList(from); err == nil && len(list) > 0 {
		return strings.ToLower(strings.TrimSpace(list[0].Address)), oneLine(list[0].Name)
	}
	// A From that is no address list: take what looks like an address
	if m := bareAddress.FindString(from); m != "" {
		return strings.ToLower(m), ""
	}
	return "", ""
}

// Parse reads a mail as it came from the mailbox.
func Parse(raw []byte) (*Parsed, error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, errNoHeader
	}
	p := &Parsed{Header: m.Header}
	if found := ids(m.Header.Get("Message-ID")); len(found) > 0 {
		p.MessageID = found[0]
	} else {
		sum := sha256.Sum256(raw)
		p.MessageID = "<" + hex.EncodeToString(sum[:16]) + "@no-message-id>"
	}
	p.InReplyTo = ids(m.Header.Get("In-Reply-To"))
	p.References = ids(m.Header.Get("References"))
	p.FromAddr, p.FromName = sender(m.Header.Get("From"))
	p.Subject = decodeHeader(m.Header.Get("Subject"))

	w := &walker{p: p}
	mediatype, _, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	p.Report = strings.EqualFold(mediatype, "multipart/report")
	text := w.part(partHeader(m.Header), m.Body, 0)
	p.Text = strings.TrimSpace(clean(text))
	p.Text = CutText(p.Text)
	return p, nil
}

// CutText keeps a text another system sent within MaxText; a longer one
// ends in "[…]".
func CutText(s string) string {
	if len(s) <= MaxText {
		return s
	}
	if n := []rune(s); len(n) > MaxText {
		return strings.TrimSpace(string(n[:MaxText])) + "\n[…]"
	}
	return s
}

// partHeader gives a header's values by name, for the message and for a
// part of it alike.
type partHeader interface{ Get(string) string }

type walker struct {
	p     *Parsed
	parts int
}

// part reads one part of the mail and answers the text it shows. Files
// go to the walker's mail.
func (w *walker) part(h partHeader, body io.Reader, depth int) string {
	w.parts++
	if depth > maxDepth || w.parts > maxParts {
		return ""
	}
	mediatype, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mediatype == "" {
		mediatype, params = "text/plain", map[string]string{"charset": params["charset"]}
	}
	mediatype = strings.ToLower(mediatype)
	disposition, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	filename := dparams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	filename = fileName(decodeHeader(filename))

	if strings.HasPrefix(mediatype, "multipart/") && params["boundary"] != "" {
		return w.multipart(mediatype, multipart.NewReader(body, params["boundary"]), depth)
	}
	decoded := decodeTransfer(h.Get("Content-Transfer-Encoding"), body)
	isText := mediatype == "text/plain" || mediatype == "text/html"
	if strings.EqualFold(disposition, "attachment") || filename != "" || !isText {
		w.file(filename, mediatype, decoded)
		return ""
	}
	// A text of the mail itself: at most what a ticket keeps, in bytes
	// of any charset
	data, _ := io.ReadAll(io.LimitReader(decoded, 8*MaxText))
	if r, err := charsetReader(params["charset"], bytes.NewReader(data)); err == nil {
		if converted, err := io.ReadAll(r); err == nil {
			data = converted
		}
	}
	if mediatype == "text/html" {
		return htmlText(string(data))
	}
	return string(data)
}

// multipart reads the parts of a multipart body. Of an alternative it
// answers the plain text, else the HTML as text; of anything else the
// texts of its parts one after the other.
func (w *walker) multipart(mediatype string, r *multipart.Reader, depth int) string {
	var texts []string
	var kinds []string
	for {
		part, err := r.NextRawPart()
		if err != nil {
			break
		}
		kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		text := w.part(part.Header, part, depth+1)
		_ = part.Close()
		if strings.TrimSpace(text) != "" {
			texts = append(texts, text)
			kinds = append(kinds, strings.ToLower(kind))
		}
		if w.parts > maxParts {
			break
		}
	}
	if len(texts) == 0 {
		return ""
	}
	if mediatype == "multipart/alternative" {
		for i, kind := range kinds {
			if kind != "text/html" {
				return texts[i]
			}
		}
		return texts[0]
	}
	return strings.Join(texts, "\n\n")
}

// file keeps a part as a file of the ticket, or notes that it was not
// kept. A part without a name gets one from its type.
func (w *walker) file(name, mediatype string, body io.Reader) {
	if name == "" {
		name = "attachment"
		if exts, _ := mime.ExtensionsByType(mediatype); len(exts) > 0 {
			name += exts[0]
		}
		if mediatype == "message/rfc822" {
			name = "message.eml"
		}
	}
	data, err := io.ReadAll(io.LimitReader(body, MaxFileSize+1))
	if err != nil && len(data) == 0 {
		return
	}
	if len(data) == 0 {
		return
	}
	if len(data) > MaxFileSize || len(w.p.Files) >= MaxFiles {
		w.p.Dropped = append(w.p.Dropped, name)
		return
	}
	w.p.Files = append(w.p.Files, File{Name: name, Type: mediatype, Data: data})
}

// fileName is the last element of a name a mail gave a file, without
// the folders some mail programs put before it.
func fileName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	name = path.Base(name)
	if name == "." || name == "/" {
		return ""
	}
	if r := []rune(name); len(r) > 200 {
		name = string(r[len(r)-200:])
	}
	return name
}

// decodeTransfer undoes a part's Content-Transfer-Encoding.
func decodeTransfer(encoding string, body io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &skipSpace{r: body})
	case "quoted-printable":
		return quotedprintable.NewReader(body)
	}
	return body
}

// skipSpace drops what is no base64 character from a base64 body: line
// breaks and the stray characters some senders leave in.
type skipSpace struct{ r io.Reader }

func (s *skipSpace) Read(p []byte) (int, error) {
	for {
		n, err := s.r.Read(p)
		kept := 0
		for _, c := range p[:n] {
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' {
				p[kept] = c
				kept++
			}
		}
		if kept > 0 || err != nil {
			return kept, err
		}
	}
}

var (
	htmlHidden  = regexp.MustCompile(`(?is)<(style|script|head|title)\b.*?</(style|script|head|title)\s*>`)
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlBreak   = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h[1-6]|blockquote|table)\s*>`)
	htmlTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	blankLines  = regexp.MustCompile(`\n[ \t\x{00a0}]*(\n[ \t\x{00a0}]*){2,}`)
	lineSpaces  = regexp.MustCompile(`[ \t\x{00a0}]+\n`)
)

// htmlText is the text an HTML mail shows: its tags go, block ends
// become line breaks.
func htmlText(s string) string {
	s = htmlHidden.ReplaceAllString(s, "")
	s = htmlComment.ReplaceAllString(s, "")
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	s = htmlBreak.ReplaceAllString(s, "\n")
	s = htmlTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = lineSpaces.ReplaceAllString(s+"\n", "\n")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	s = strings.Join(lines, "\n")
	return strings.TrimSpace(blankLines.ReplaceAllString(s, "\n\n"))
}

var (
	originalMessage = regexp.MustCompile(`(?i)^-{2,}\s*(original message|ursprüngliche nachricht|urspruengliche nachricht|message d'origine|mensaje original|messaggio originale|oorspronkelijk bericht)\s*-{2,}$`)
	underline       = regexp.MustCompile(`^_{10,}$`)
	headerLine      = regexp.MustCompile(`^[\p{L}][\p{L} -]{0,30}:\s`)
)

// WithoutQuote is a reply without the mail it answers: the quoted lines
// at its end (each starting with ">") go, with the line above them that
// says who wrote them, and so does everything below an "Original
// Message" line or the line of underscores Outlook puts above the mail
// it quotes. A text that would be empty then stays as it is.
func WithoutQuote(text string) string {
	lines := strings.Split(text, "\n")
	end := len(lines)
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if originalMessage.MatchString(t) {
			end = i
			break
		}
		if underline.MatchString(t) && i+1 < len(lines) && headerLine.MatchString(strings.TrimSpace(nextFilled(lines, i+1))) {
			end = i
			break
		}
	}
	lines = lines[:end]
	// The quoted block at the end
	last := len(lines)
	quoted := false
	for last > 0 {
		t := strings.TrimSpace(lines[last-1])
		if t == "" {
			last--
			continue
		}
		if strings.HasPrefix(t, ">") {
			quoted = true
			last--
			continue
		}
		break
	}
	if quoted {
		// "On 3 May Anna Weber wrote:", in any language, on one line or two
		if last > 0 && strings.HasSuffix(strings.TrimSpace(lines[last-1]), ":") {
			last--
			if last > 0 && strings.TrimSpace(lines[last-1]) != "" && !strings.HasSuffix(strings.TrimSpace(lines[last-1]), ".") &&
				attributionStart.MatchString(strings.TrimSpace(lines[last-1])) {
				last--
			}
		}
		lines = lines[:last]
	}
	if out := strings.TrimSpace(strings.Join(lines, "\n")); out != "" {
		return out
	}
	return strings.TrimSpace(text)
}

// attributionStart is the first of two lines a mail program broke the
// "On ... wrote:" line into.
var attributionStart = regexp.MustCompile(`(?i)^(on|am|le|el|il|op) .*\d`)

func nextFilled(lines []string, from int) string {
	for _, l := range lines[from:] {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

var subjectNumber = regexp.MustCompile(`\[#(\d{1,9})\]`)

// SubjectTicket is the ticket number a subject names as "[#123]", 0 for
// none.
func SubjectTicket(subject string) int64 {
	m := subjectNumber.FindStringSubmatch(subject)
	if m == nil {
		return 0
	}
	var n int64
	for _, c := range m[1] {
		n = n*10 + int64(c-'0')
	}
	return n
}

// SubjectTag is how a ticket's number stands in the subject of its mails.
func SubjectTag(id int64) string { return "[#" + itoa(id) + "]" }

var replyPrefix = regexp.MustCompile(`(?i)^((re|aw|fwd?|wg|tr|sv|vs|antw)\s*:\s*)+`)

// Title is the title of a ticket a mail opens: its subject without the
// "Re:" in front and without a ticket number, else the first line of its
// text.
func Title(subject, text string) string {
	t := strings.TrimSpace(subjectNumber.ReplaceAllString(subject, ""))
	t = strings.TrimSpace(replyPrefix.ReplaceAllString(t, ""))
	if t == "" {
		for _, line := range strings.Split(text, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				t = line
				break
			}
		}
	}
	if r := []rune(t); len(r) > MaxTitle {
		t = strings.TrimSpace(string(r[:MaxTitle-1])) + "…"
	}
	return t
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
