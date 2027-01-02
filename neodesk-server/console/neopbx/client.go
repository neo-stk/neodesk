package neopbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Failure codes the routes turn into sentences.
const (
	FailOff          = "off"           // the link is off or has no address or token
	FailUnreachable  = "unreachable"   // no connection, or the guard refused the address
	FailTimeout      = "timeout"       // NeoPBX did not answer in time
	FailSignIn       = "sign_in"       // NeoPBX refused the token (401)
	FailForbidden    = "forbidden"     // the token lacks a permission (403)
	FailNoExtension  = "no_extension"  // the account has no extension at NeoPBX
	FailRefused      = "refused"       // NeoPBX refused the call (4xx)
	FailBadAnswer    = "bad_answer"    // the answer did not read
	FailServerFailed = "server_failed" // NeoPBX failed (5xx)
)

// Error is a failure of a request to NeoPBX, with its code.
type Error struct {
	Code   string
	Status int
	Err    error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return "neopbx: " + e.Code + ": " + e.Err.Error()
	}
	return "neopbx: " + e.Code
}

// Unwrap is the error underneath, nil when there is none.
func (e *Error) Unwrap() error { return e.Err }

// CodeOf is the failure code of err, FailUnreachable for any other error.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return FailUnreachable
}

// Timeout bounds one request to NeoPBX.
const Timeout = 10 * time.Second

// userAgent names the link to NeoPBX.
const userAgent = "NeoDesk-NeoPBX-Link/1"

// maxAnswer limits what is read of an answer.
const maxAnswer = 4 << 20

// Client asks NeoPBX's API with the link's token.
type Client struct {
	// Base is the console's address without a trailing slash.
	Base  string
	Token string
	HTTP  *http.Client
}

// do sends a request and reads the answer's data into out (nil skips it).
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return &Error{Code: FailUnreachable, Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var ne interface{ Timeout() bool }
		if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			return &Error{Code: FailTimeout, Err: err}
		}
		return &Error{Code: FailUnreachable, Err: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return &Error{Code: FailUnreachable, Err: err}
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return &Error{Code: FailSignIn, Status: resp.StatusCode}
	case resp.StatusCode == http.StatusForbidden:
		return &Error{Code: FailForbidden, Status: resp.StatusCode}
	case resp.StatusCode >= 500:
		return &Error{Code: FailServerFailed, Status: resp.StatusCode}
	case resp.StatusCode >= 300:
		return &Error{Code: FailRefused, Status: resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || len(env.Data) == 0 {
		return &Error{Code: FailBadAnswer, Status: resp.StatusCode, Err: err}
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return &Error{Code: FailBadAnswer, Status: resp.StatusCode, Err: err}
	}
	return nil
}

// Check asks NeoPBX for one extension: it proves the address, the token
// and its permission to read extensions.
func (c *Client) Check(ctx context.Context) error {
	var page struct {
		Total int `json:"total"`
	}
	return c.do(ctx, http.MethodGet, "/api/extensions?limit=1&offset=0", nil, &page)
}

// extension is an extension as NeoPBX lists it.
type extension struct {
	ID        string  `json:"id"`
	Number    string  `json:"number"`
	AccountID *string `json:"account_id"`
}

type extensionPage struct {
	Items []extension `json:"items"`
	Total int         `json:"total"`
}

// maxExtensionPages bounds the walk over NeoPBX's extensions.
const maxExtensionPages = 20

// ExtensionFor finds the extension a console account calls from: the
// number given (the settings' explicit entry), else the extension of the
// NeoPBX account with the same e-mail address. It answers the
// extension's id and number.
func (c *Client) ExtensionFor(ctx context.Context, number, email string) (id, num string, err error) {
	if number != "" {
		var page extensionPage
		if err := c.do(ctx, http.MethodGet, "/api/extensions?limit=50&offset=0&q="+url.QueryEscape(number), nil, &page); err != nil {
			return "", "", err
		}
		for _, e := range page.Items {
			if e.Number == number {
				return e.ID, e.Number, nil
			}
		}
		return "", "", &Error{Code: FailNoExtension}
	}
	email = strings.TrimSpace(email)
	if email == "" {
		return "", "", &Error{Code: FailNoExtension}
	}
	var users struct {
		Items []struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/users?limit=50&offset=0&q="+url.QueryEscape(email), nil, &users); err != nil {
		return "", "", err
	}
	account := ""
	for _, u := range users.Items {
		if strings.EqualFold(strings.TrimSpace(u.Email), email) {
			account = u.ID
			break
		}
	}
	if account == "" {
		return "", "", &Error{Code: FailNoExtension}
	}
	const limit = 200
	for p := 0; p < maxExtensionPages; p++ {
		var page extensionPage
		path := "/api/extensions?limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(p*limit)
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return "", "", err
		}
		for _, e := range page.Items {
			if e.AccountID != nil && *e.AccountID == account {
				return e.ID, e.Number, nil
			}
		}
		if (p+1)*limit >= page.Total || len(page.Items) == 0 {
			break
		}
	}
	return "", "", &Error{Code: FailNoExtension}
}

// Call asks NeoPBX to call number from the extension: its phones ring
// first, and once one answers NeoPBX calls the number. It answers the
// call's id.
func (c *Client) Call(ctx context.Context, extensionID, number string) (string, error) {
	var call struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, "/api/calls", map[string]string{"extension_id": extensionID, "number": number}, &call)
	if err != nil {
		return "", err
	}
	if call.ID == "" {
		return "", &Error{Code: FailBadAnswer, Err: fmt.Errorf("no call id")}
	}
	return call.ID, nil
}
