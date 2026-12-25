package recordings

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// S3Config is where an S3-compatible bucket is and how to sign in to it.
type S3Config struct {
	// Endpoint is the service's address with its scheme:
	// https://s3.eu-central-1.amazonaws.com, http://minio:9000.
	Endpoint string `json:"endpoint"`
	Region   string `json:"region"`
	Bucket   string `json:"bucket"`
	// Prefix goes in front of every object name, "" for none.
	Prefix string `json:"prefix"`
	// PathStyle addresses the bucket in the path (endpoint/bucket/name),
	// as MinIO and most other services want; false puts it in the host
	// name (bucket.endpoint/name), as AWS prefers.
	PathStyle bool   `json:"path_style"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"-"`
}

// Check says what is missing from the configuration, "" when nothing is.
func (c S3Config) Check() string {
	u, err := url.Parse(c.Endpoint)
	switch {
	case c.Endpoint == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return "endpoint"
	case c.Bucket == "":
		return "bucket"
	case c.AccessKey == "":
		return "access_key"
	case c.SecretKey == "":
		return "secret_key"
	}
	return ""
}

// S3 keeps the recordings in an S3-compatible bucket. It signs its
// requests with AWS Signature Version 4.
type S3 struct {
	cfg    S3Config
	client *http.Client
	now    func() time.Time
}

// NewS3 returns the storage of a bucket.
func NewS3(cfg S3Config, client *http.Client) *S3 {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	cfg.Prefix = strings.Trim(cfg.Prefix, "/")
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	return &S3{cfg: cfg, client: client, now: time.Now}
}

// Kind is "s3".
func (s *S3) Kind() string { return "s3" }

func (s *S3) key(name string) string {
	if s.cfg.Prefix == "" {
		return name
	}
	return s.cfg.Prefix + "/" + name
}

// objectURL is the address of an object (key "" for the bucket).
func (s *S3) objectURL(key string, query url.Values) (*url.URL, error) {
	base, err := url.Parse(strings.TrimRight(s.cfg.Endpoint, "/"))
	if err != nil {
		return nil, err
	}
	u := *base
	if s.cfg.PathStyle {
		u.Path = base.Path + "/" + s.cfg.Bucket + "/" + key
	} else {
		u.Host = s.cfg.Bucket + "." + base.Host
		u.Path = base.Path + "/" + key
	}
	u.RawPath = ""
	if query != nil {
		u.RawQuery = canonicalQuery(query)
	}
	return &u, nil
}

func (s *S3) do(ctx context.Context, method, key string, query url.Values, body []byte, headers map[string]string) (*http.Response, error) {
	u, err := s.objectURL(key, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	// The URL above is written out encoded; keep it as it is
	req.URL.RawPath = uriEncode(req.URL.Path, false)
	req.ContentLength = int64(len(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	sum := sha256.Sum256(body)
	signV4(req, hex.EncodeToString(sum[:]), s.cfg.AccessKey, s.cfg.SecretKey, s.cfg.Region, s.now())
	return s.client.Do(req)
}

// s3Error is what a failed request answered, without the request's
// signature or any secret.
func s3Error(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	_ = xml.Unmarshal(body, &e)
	if e.Code != "" {
		return fmt.Errorf("S3 answered %d %s: %s", resp.StatusCode, e.Code, e.Message)
	}
	return fmt.Errorf("S3 answered %d", resp.StatusCode)
}

// Put stores an object.
func (s *S3) Put(ctx context.Context, name string, data []byte) error {
	if !validName(name) {
		return fmt.Errorf("recordings: bad object name %q", name)
	}
	resp, err := s.do(ctx, http.MethodPut, s.key(name), nil, data, map[string]string{"Content-Type": "application/octet-stream"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return s3Error(resp)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// Get reads an object.
func (s *S3) Get(ctx context.Context, name string) ([]byte, error) {
	if !validName(name) {
		return nil, fmt.Errorf("recordings: bad object name %q", name)
	}
	resp, err := s.do(ctx, http.MethodGet, s.key(name), nil, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoObject
	}
	if resp.StatusCode/100 != 2 {
		return nil, s3Error(resp)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxStoredPiece))
}

func (s *S3) remove(ctx context.Context, key string) error {
	resp, err := s.do(ctx, http.MethodDelete, key, nil, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return s3Error(resp)
	}
	return nil
}

// list names the keys below a prefix, a page of up to 1000 at a time.
func (s *S3) list(ctx context.Context, prefix, token string) (keys []string, next string, err error) {
	q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	if token != "" {
		q.Set("continuation-token", token)
	}
	resp, err := s.do(ctx, http.MethodGet, "", q, nil, nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, "", s3Error(resp)
	}
	var out struct {
		Contents []struct {
			Key string `xml:"Key"`
		} `xml:"Contents"`
		IsTruncated           bool   `xml:"IsTruncated"`
		NextContinuationToken string `xml:"NextContinuationToken"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, "", err
	}
	for _, c := range out.Contents {
		keys = append(keys, c.Key)
	}
	if out.IsTruncated {
		next = out.NextContinuationToken
	}
	return keys, next, nil
}

// deleteKeys removes up to 1000 keys in one request (DeleteObjects).
func (s *S3) deleteKeys(ctx context.Context, keys []string) error {
	type object struct {
		Key string `xml:"Key"`
	}
	payload := struct {
		XMLName xml.Name `xml:"Delete"`
		Quiet   bool     `xml:"Quiet"`
		Objects []object `xml:"Object"`
	}{Quiet: true}
	for _, k := range keys {
		payload.Objects = append(payload.Objects, object{Key: k})
	}
	body, err := xml.Marshal(payload)
	if err != nil {
		return err
	}
	sum := md5.Sum(body)
	resp, err := s.do(ctx, http.MethodPost, "", url.Values{"delete": {""}}, body, map[string]string{
		"Content-MD5":  base64.StdEncoding.EncodeToString(sum[:]),
		"Content-Type": "application/xml",
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return s3Error(resp)
	}
	return deleteResult(resp.Body)
}

// deleteResult reads the answer of DeleteObjects: S3 answers 200 also when
// it kept objects, and names each of them as an Error.
func deleteResult(body io.Reader) error {
	var out struct {
		XMLName xml.Name
		// Code and Message are the answer's own when it is one Error
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
		Errors  []struct {
			Key     string `xml:"Key"`
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		} `xml:"Error"`
	}
	if err := xml.NewDecoder(io.LimitReader(body, 8<<20)).Decode(&out); err != nil {
		return fmt.Errorf("S3 answered the delete with something unreadable: %w", err)
	}
	if out.XMLName.Local != "DeleteResult" {
		return fmt.Errorf("S3 answered the delete with %s %s: %s", out.XMLName.Local, out.Code, out.Message)
	}
	kept := 0
	var first string
	for _, e := range out.Errors {
		if e.Code == "NoSuchKey" {
			continue
		}
		if kept == 0 {
			first = fmt.Sprintf("%s: %s %s", e.Key, e.Code, e.Message)
		}
		kept++
	}
	if kept > 0 {
		return fmt.Errorf("S3 kept %d objects, the first is %s", kept, first)
	}
	return nil
}

// DeleteAll removes every object of a recording. An object S3 keeps does
// not stop the others from going; the error names the first problem.
func (s *S3) DeleteAll(ctx context.Context, recordingID string) error {
	if !validID(recordingID) {
		return fmt.Errorf("recordings: bad recording id %q", recordingID)
	}
	prefix := s.key(recordingID + "/")
	token := ""
	var kept error
	for {
		keys, next, err := s.list(ctx, prefix, token)
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := s.deleteKeys(ctx, keys); err != nil && kept == nil {
				kept = err
			}
		}
		if next == "" {
			return kept
		}
		token = next
	}
}

// Check writes, reads and removes a probe object in the bucket.
func (s *S3) Check(ctx context.Context) error {
	if missing := s.cfg.Check(); missing != "" {
		return errors.New("the S3 setting " + missing + " is missing or wrong")
	}
	return probe(ctx, s, func(name string) error { return s.remove(ctx, s.key(name)) })
}

// ── AWS Signature Version 4 ──────────────────────────────────────────

// uriEncode encodes as SigV4 wants: everything but A-Z, a-z, 0-9, "-",
// ".", "_" and "~"; "/" too unless it is a path.
func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		values := append([]string(nil), q[k]...)
		sort.Strings(values)
		for _, v := range values {
			parts = append(parts, uriEncode(k, true)+"="+uriEncode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// signV4 adds x-amz-date, x-amz-content-sha256 and the Authorization
// header. It signs the host and every header the request already has
// among content-md5, content-type, range and x-amz-*.
func signV4(req *http.Request, payloadHash, accessKey, secretKey, region string, now time.Time) {
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	headers := map[string]string{"host": req.URL.Host}
	for name, values := range req.Header {
		lower := strings.ToLower(name)
		if lower == "content-md5" || lower == "content-type" || lower == "range" || strings.HasPrefix(lower, "x-amz-") {
			headers[lower] = strings.TrimSpace(strings.Join(values, ","))
		}
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, name := range names {
		canonHeaders.WriteString(name + ":" + headers[name] + "\n")
	}
	signed := strings.Join(names, ";")

	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{
		req.Method,
		path,
		canonicalQuery(req.URL.Query()),
		canonHeaders.String(),
		signed,
		payloadHash,
	}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	scope := day + "/" + region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	key := hmacSHA256([]byte("AWS4"+secretKey), day)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, "s3")
	key = hmacSHA256(key, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+signature)
}
