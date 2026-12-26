package wazuh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// Targets of a connection: Wazuh's API and its indexer.
const (
	TargetAPI     = "api"
	TargetIndexer = "indexer"
)

// maxAnswer is the largest answer that is read; a longer one is an error.
const maxAnswer = 16 << 20

// requestTimeout is how long one request may take.
const requestTimeout = 30 * time.Second

// noAnswer is what NeoDesk says when requestTimeout or a deadline ended a
// request.
const noAnswer = "no answer in time"

// Kinds of a RequestError.
const (
	KindUnreachable = "unreachable" // no answer: network, TLS, timeout
	KindDenied      = "denied"      // 401 or 403
	KindRateLimited = "rate_limited"
	KindRedirect    = "redirect" // NeoDesk follows no redirect
	KindTooLarge    = "too_large"
	KindPartial     = "partial" // Wazuh did part of it
	KindFailed      = "failed"  // Wazuh did none of it, or another status
	KindInvalid     = "invalid" // an answer NeoDesk can't read
)

// RequestError is a request Wazuh answered with an error, or did not
// answer. Its message is NeoDesk's own sentence: nothing Wazuh or its
// indexer wrote as text is in it, so it can go into answers, stored test
// results and the audit log. The HTTP status and Wazuh's error number
// stay in it, because people search for them.
type RequestError struct {
	Target string
	Kind   string
	// Status is the HTTP status, 0 when there was no answer.
	Status int
	// Code is Wazuh's error number, 0 when there is none.
	Code    int
	Message string
	// Failed are the items Wazuh could not do, for KindPartial and a
	// request that did none of its items.
	Failed []Failure
	// RetryAt is when a rate limit ends, for KindRateLimited.
	RetryAt time.Time
}

func (e *RequestError) Error() string {
	where := "Wazuh's API"
	if e.Target == TargetIndexer {
		where = "Wazuh's indexer"
	}
	switch {
	case e.Status == 0:
		return where + ": " + e.Message
	case e.Code != 0:
		return fmt.Sprintf("%s answered %d (Wazuh error %d): %s", where, e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("%s answered %d: %s", where, e.Status, e.Message)
}

// Denied reports whether err is a 401 or 403 of Wazuh.
func Denied(err error) bool {
	var re *RequestError
	return errors.As(err, &re) && re.Kind == KindDenied
}

// CertPool reads PEM CA certificates; nil for none, which means the
// system's. Anything but certificates, also text around or between
// them, is refused: a pasted file with a stray line is better fixed than
// half read.
func CertPool(caPEM string) (*x509.CertPool, error) {
	if strings.TrimSpace(caPEM) == "" {
		return nil, nil
	}
	pool := x509.NewCertPool()
	rest := []byte(caPEM)
	n := 0
	for len(bytes.TrimSpace(rest)) > 0 {
		// Each block is read from where the last one ended: a broken
		// block is refused, never skipped for a good one after it
		rest = bytes.TrimLeft(rest, " \t\r\n")
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return nil, errors.New("the CA certificates hold text that is not part of a certificate")
		}
		end := bytes.Index(rest, []byte("\n-----END "))
		if end < 0 {
			return nil, errors.New("a CA certificate is not complete")
		}
		lineEnd := bytes.IndexByte(rest[end+1:], '\n')
		if lineEnd < 0 {
			lineEnd = len(rest)
		} else {
			lineEnd += end + 2
		}
		block, left := pem.Decode(rest[:lineEnd])
		if block == nil || len(bytes.TrimSpace(left)) > 0 {
			return nil, errors.New("a CA certificate is not complete")
		}
		if block.Type != "CERTIFICATE" {
			return nil, errors.New("the CA certificates hold something other than certificates")
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, errors.New("a CA certificate can't be read")
		}
		pool.AddCert(c)
		n++
		rest = rest[lineEnd:]
	}
	if n == 0 {
		return nil, errors.New("the CA certificates are not PEM certificates")
	}
	return pool, nil
}

// endpoint is one target of a connection: its address, its HTTP client
// through the guard with the connection's CA certificates, and the
// connection's bucket and metrics.
type endpoint struct {
	target     string
	connection string
	base       *url.URL
	http       *http.Client
	bucket     *bucket
	metrics    *metrics
	// sent counts the requests this endpoint sent
	sent atomic.Int64
	// cert is the SHA-256 of the certificate the server last showed, in
	// hex: what the manager says of itself besides its name (shared.go)
	cert atomic.Value
}

// certFingerprint is the SHA-256 of the certificate the endpoint's server
// last showed, "" before an answer.
func (e *endpoint) certFingerprint() string {
	if e == nil {
		return ""
	}
	s, _ := e.cert.Load().(string)
	return s
}

// newEndpoint checks the address (https, allowed by the guard) and makes
// its client. The client follows no redirect: Go keeps the Authorization
// header on a redirect to the same host and sends the body again on 307
// and 308, so a redirect to http:// would carry the credentials in plain
// text.
func newEndpoint(target, connection, rawURL string, guard *integrations.Guard, roots *x509.CertPool, b *bucket, m *metrics) (*endpoint, error) {
	u, err := guard.CheckURL(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return nil, &integrations.BlockedError{Message: "Wazuh's API and indexer are reached over https:// only."}
	}
	c := guard.HTTPClient(requestTimeout)
	if tr, ok := c.Transport.(*http.Transport); ok {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &endpoint{target: target, connection: connection, base: u, http: c, bucket: b, metrics: m}, nil
}

// rawBody is a request body sent as it is, such as a rule file, instead
// of as JSON.
type rawBody struct {
	contentType string
	data        []byte
}

// answer is what a target answered.
type answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// send makes one request: it waits for the budget, sends, and reads the
// answer. It returns an error when there was no usable answer: none at
// all, a redirect, one over maxAnswer, or a rate limit, which also closes
// the connection's budget for the rest of Wazuh's minute. Otherwise the
// caller reads the status and counts the result.
func (e *endpoint) send(ctx context.Context, method, path string, query url.Values, body any, auth func(*http.Request)) (*answer, error) {
	return e.sendBefore(ctx, method, path, query, body, auth, nil)
}

func (e *endpoint) sendBefore(ctx context.Context, method, path string, query url.Values, body any, auth func(*http.Request), before func(context.Context) error) (*answer, error) {
	waited, err := e.bucket.WaitFor(ctx, e.target)
	e.metrics.wait(e.connection, waited)
	if err != nil {
		var limited *limitedError
		if errors.As(err, &limited) {
			return nil, &RequestError{Target: e.target, Kind: KindRateLimited, RetryAt: limited.until,
				Message: "Wazuh refused requests for the rest of its minute; NeoDesk waits for the minute to end before it asks again."}
		}
		return nil, &RequestError{Target: e.target, Kind: KindUnreachable, Message: "gave up waiting for the connection's request budget"}
	}
	u := *e.base
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawQuery = query.Encode()
	if u.Scheme != "https" {
		return nil, &RequestError{Target: e.target, Kind: KindInvalid, Message: "the address is not https://"}
	}
	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case rawBody:
		reader, contentType = bytes.NewReader(b.data), b.contentType
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader, contentType = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, err
	}
	countRequest(ctx)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if auth != nil {
		auth(req)
	}
	if before != nil {
		if err := before(ctx); err != nil {
			e.bucket.giveBack()
			return nil, err
		}
	}
	e.sent.Add(1)
	res, err := e.http.Do(req)
	if err != nil {
		e.metrics.request(e.connection, e.target, ResultError)
		return nil, &RequestError{Target: e.target, Kind: KindUnreachable, Message: plainNetError(err)}
	}
	defer res.Body.Close()
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		sum := sha256.Sum256(res.TLS.PeerCertificates[0].Raw)
		e.cert.Store(hex.EncodeToString(sum[:]))
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		e.metrics.request(e.connection, e.target, ResultFailed)
		return nil, &RequestError{Target: e.target, Kind: KindRedirect, Status: res.StatusCode,
			Message: "it sent NeoDesk to another address, and NeoDesk follows no redirect: enter the address Wazuh answers on itself."}
	}
	if res.StatusCode == http.StatusTooManyRequests {
		// Closed at once, before anything else is read
		until := e.bucket.blockFor(e.target, retryAfter(res.Header))
		e.metrics.request(e.connection, e.target, ResultRateLimited)
		e.metrics.limited(e.connection)
		data, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return &answer{Status: res.StatusCode, Header: res.Header, Body: data}, &RequestError{Target: e.target, Kind: KindRateLimited,
			Status: res.StatusCode, Code: codeOf(data), RetryAt: until,
			Message: "Wazuh refused requests for the rest of its minute; NeoDesk waits for the minute to end before it asks again."}
	}
	limit := maxAnswer
	if n, ok := ctx.Value(answerLimitKey{}).(int); ok {
		limit = min(limit, n)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		e.metrics.request(e.connection, e.target, ResultError)
		return nil, &RequestError{Target: e.target, Kind: KindUnreachable, Status: res.StatusCode, Message: "the answer broke off: " + plainNetError(err)}
	}
	if len(data) > limit {
		e.metrics.request(e.connection, e.target, ResultFailed)
		return nil, &RequestError{Target: e.target, Kind: KindTooLarge, Status: res.StatusCode,
			Message: "the answer is larger than NeoDesk reads."}
	}
	return &answer{Status: res.StatusCode, Header: res.Header, Body: data}, nil
}

func (e *endpoint) count(result string) { e.metrics.request(e.connection, e.target, result) }

// Rate limits: Wazuh's API sends no Retry-After; its counter starts a new
// minute a minute after the first request of the old one.
const (
	defaultBlock = time.Minute
	maxBlock     = 5 * time.Minute
)

// retryAfter reads a Retry-After of seconds; Wazuh's minute without one,
// at most maxBlock.
func retryAfter(h http.Header) time.Duration {
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if s, err := strconv.ParseInt(v, 10, 64); err == nil && s > 0 {
			// Capped before it becomes a duration, which a huge number
			// would overflow
			if s > int64(maxBlock/time.Second) {
				s = int64(maxBlock / time.Second)
			}
			return time.Duration(s) * time.Second
		}
	}
	return defaultBlock
}

// codeOf reads Wazuh's error number from an answer: "error" in the API's
// answers, "code" in its problem answers (429, 6000).
func codeOf(body []byte) int {
	var e struct {
		Error json.RawMessage `json:"error"`
		Code  json.RawMessage `json:"code"`
	}
	if json.Unmarshal(body, &e) != nil {
		return 0
	}
	for _, raw := range []json.RawMessage{e.Error, e.Code} {
		var n int
		if len(raw) > 0 && json.Unmarshal(raw, &n) == nil && n > 2 {
			return n
		}
	}
	return 0
}

// plainNetError sorts a request's error into one of NeoDesk's own
// sentences: nothing of the peer's text (a certificate's names, a
// malformed header) gets through. The guard's refusal is NeoDesk's own
// and names the address the person typed.
func plainNetError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var blocked *integrations.BlockedError
	var dns *net.DNSError
	var unknown x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidErr x509.CertificateInvalidError
	var ne net.Error
	switch {
	case errors.As(err, &blocked):
		return blocked.Message
	case errors.Is(err, context.Canceled):
		return "the request was cancelled"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return noAnswer
	case errors.As(err, &dns):
		return "the name can't be resolved"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.As(err, &unknown):
		return "the certificate is not trusted"
	case errors.As(err, &hostErr):
		return "the certificate is for another name"
	case errors.As(err, &invalidErr) && invalidErr.Reason == x509.Expired:
		return "the certificate has expired or is not valid yet"
	case errors.As(err, &invalidErr):
		return "the certificate is not valid"
	case strings.Contains(err.Error(), "redirect") || strings.Contains(err.Error(), "Location"):
		return "a redirect was refused"
	}
	return "the connection failed (protocol error)"
}

// requestCounterKey carries a counter of the HTTP requests sent under a
// context: a sync counts what it cost, sign-ins and repeats after a 401
// included.
type requestCounterKey struct{}

func withRequestCounter(ctx context.Context, n *int64) context.Context {
	return context.WithValue(ctx, requestCounterKey{}, n)
}

func countRequest(ctx context.Context) {
	if n, ok := ctx.Value(requestCounterKey{}).(*int64); ok {
		atomic.AddInt64(n, 1)
	}
}

type answerLimitKey struct{}

func withAnswerLimit(ctx context.Context, limit int) context.Context {
	return context.WithValue(ctx, answerLimitKey{}, limit)
}
