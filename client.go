package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var httpClient = &http.Client{Timeout: 60 * time.Second}

// apiError is a non-2xx answer from billing or the panel. Code carries the
// machine-readable `error` field when the API sent one (RFC 8628's
// authorization_pending, slow_down, ...).
type apiError struct {
	Status  int
	Message string
	Code    string
}

func (e *apiError) Error() string {
	switch {
	case e.Message != "" && e.Code != "":
		return fmt.Sprintf("%s (%s, HTTP %d)", e.Message, e.Code, e.Status)
	case e.Message != "":
		return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status)
	case e.Code != "":
		return fmt.Sprintf("%s (HTTP %d)", e.Code, e.Status)
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

// parseAPIError turns an error body into an *apiError, preferring the human
// `message` field over the machine `error` code.
func parseAPIError(status int, body []byte) error {
	e := &apiError{Status: status}
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		if s, ok := m["message"].(string); ok {
			e.Message = s
		}
		if s, ok := m["error"].(string); ok {
			e.Code = s
			if e.Message == "" {
				e.Message = s
			}
		}
		return e
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	e.Message = msg
	return e
}

func apiErrorCode(err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// do sends one request. body is marshalled as JSON when non-nil; raw sends
// bytes with contentType instead. It returns the body, the response headers
// and an *apiError for a non-2xx status.
func do(method, target, bearer string, body any, raw []byte, contentType string) ([]byte, http.Header, error) {
	var rd io.Reader
	switch {
	case raw != nil:
		rd = bytes.NewReader(raw)
	case body != nil:
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		rd = bytes.NewReader(b)
		contentType = "application/json"
	}
	req, err := http.NewRequest(method, target, rd)
	if err != nil {
		return nil, nil, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "zb-cli/"+version)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, resp.Header, parseAPIError(resp.StatusCode, out)
	}
	return out, resp.Header, nil
}

// billingCall calls the billing API with the customer's zbt_ token.
func billingCall(c *Config, method, path string, body any) ([]byte, error) {
	tok := c.billingToken()
	if tok == "" {
		return nil, errors.New("not logged in to billing: run `zb login`, or set ZB_BILLING_TOKEN")
	}
	out, _, err := do(method, c.billingURL()+path, tok, body, nil, "")
	return out, err
}

// panelCall calls the game panel's client API with the ptlc_ key.
func panelCall(c *Config, method, path string, body any) ([]byte, error) {
	key := c.panelKey()
	if key == "" {
		return nil, errors.New("no game-panel key: run `zb panel link` (or `zb login` and tick the panel key box), or set ZB_PANEL_KEY")
	}
	out, _, err := do(method, c.panelURL()+path, key, body, nil, "")
	return out, err
}

// panelCallRaw is panelCall for raw request/response bodies (file contents).
func panelCallRaw(c *Config, method, path string, raw []byte, contentType string) ([]byte, error) {
	key := c.panelKey()
	if key == "" {
		return nil, errors.New("no game-panel key: run `zb panel link` (or `zb login` and tick the panel key box), or set ZB_PANEL_KEY")
	}
	out, _, err := do(method, c.panelURL()+path, key, nil, raw, contentType)
	return out, err
}

// printJSON writes a value as indented JSON to stdout.
func printJSON(v any) error {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// printRawJSON re-indents an API answer for stdout; an empty body becomes
// {"ok":true} so a 204 still prints something valid.
func printRawJSON(body []byte) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return printJSON(map[string]bool{"ok": true})
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		// Not JSON (file contents, plain text): write it through as-is.
		_, werr := stdout.Write(append(trimmed, '\n'))
		return werr
	}
	return printJSON(v)
}

func escapePath(s string) string { return url.PathEscape(s) }

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}
