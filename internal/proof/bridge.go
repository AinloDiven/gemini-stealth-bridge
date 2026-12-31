// Package proof implements an HTTP client for a local external WAA proof
// bridge sidecar.
package proof

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const maxResponseBytes = 4 << 20 // 4 MiB

var essentialCookieOrder = []string{
	"SID", "HSID", "SSID", "APISID", "SAPISID",
	"OSID", "__Secure-OSID",
	"__Secure-1PSID", "__Secure-1PAPISID", "__Secure-3PSID", "__Secure-3PAPISID",
	"__Secure-1PSIDTS", "__Secure-3PSIDTS",
	"SIDCC", "__Secure-1PSIDCC", "__Secure-3PSIDCC", "NID", "AEC",
	"LSID", "__Host-1PLSID", "__Host-3PLSID", "__Host-GAPS",
	"ACCOUNT_CHOOSER",
}

var cookieSecretPattern = regexp.MustCompile(`(?i)(__Secure-[A-Za-z0-9_-]+|__Host-[A-Za-z0-9_-]+|SAPISID|APISID|HSID|SSID|SIDCC|SID|OSID|LSID|NID|AEC|ACCOUNT_CHOOSER)=[^;\s"'&]+`)
var bearerSecretPattern = regexp.MustCompile(`(?i)\b(Bearer\s+)[A-Za-z0-9._~+/=-]{6,}`)

// Proof is a freshly minted BotGuard/WAA proof returned by POST /proof.
type Proof struct {
	Proof         string `json:"proof"`
	Salt          string `json:"salt"`
	Text          string `json:"text"`
	QH            string `json:"qh"`
	Len           int    `json:"len"`
	ChallengeHash string `json:"challengeHash,omitempty"`
}

// ProofRequest is the JSON request body sent to POST /proof.
type ProofRequest struct {
	Prompt  string `json:"prompt"`
	Salt    string `json:"salt,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

// Cookie represents one exported cookie from GET /cookies.
type Cookie struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Domain   string `json:"domain"`
	Path     string `json:"path"`
	Secure   bool   `json:"secure"`
	HTTPOnly bool   `json:"httpOnly"`
}

type cookieResponse struct {
	Cookies []Cookie `json:"cookies"`
}

// WakeResult describes the response returned by POST /wake on bridges that
// support idle sleep.
type WakeResult struct {
	Woke             bool   `json:"woke"`
	State            string `json:"state,omitempty"`
	Rotated          bool   `json:"rotated,omitempty"`
	RotateStatus     *int   `json:"rotateStatus,omitempty"`
	CookieGeneration int    `json:"cookieGeneration,omitempty"`
}

// Client is an HTTP client for a local WAA proof bridge.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// NewClient constructs a proof bridge Client targeting baseURL.
func NewClient(baseURL string) *Client {
	return NewClientWithToken(baseURL, "")
}

// NewClientWithToken constructs a proof bridge Client targeting baseURL with an
// optional Bearer token sent via the Authorization header.
func NewClientWithToken(baseURL, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		Token:   strings.TrimSpace(token),
		HTTP:    &http.Client{Timeout: 120 * time.Second},
	}
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 120 * time.Second}
}

func (c *Client) doStatus(ctx context.Context, method, path string, body any) (int, []byte, error) {
	if c == nil || strings.TrimSpace(c.BaseURL) == "" {
		return 0, nil, fmt.Errorf("proof bridge %s: empty base URL", path)
	}
	var reqBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("proof bridge %s: encode request: %w", path, err)
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reqBody)
	if err != nil {
		return 0, nil, fmt.Errorf("proof bridge %s: build request: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(c.Token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("proof bridge %s: %w", path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("proof bridge %s: read response: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := sanitizeErrorSnippet(string(data), 300)
		if snippet == "" {
			return resp.StatusCode, data, fmt.Errorf("proof bridge %s: http %d", path, resp.StatusCode)
		}
		return resp.StatusCode, data, fmt.Errorf("proof bridge %s: http %d: %s", path, resp.StatusCode, snippet)
	}
	return resp.StatusCode, data, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	_, data, err := c.doStatus(ctx, method, path, body)
	return data, err
}

// Proof generates a WAA proof binding prompt and salt. When refresh is true,
// compatible bridges are hinted to refresh any cached challenge/session state.
func (c *Client) Proof(ctx context.Context, prompt, salt string, refresh bool) (Proof, error) {
	var out Proof
	data, err := c.do(ctx, http.MethodPost, "/proof", ProofRequest{
		Prompt:  prompt,
		Salt:    salt,
		Refresh: refresh,
	})
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, fmt.Errorf("proof bridge /proof: decode response: %w", err)
	}
	if out.Proof == "" || out.Salt == "" {
		return out, fmt.Errorf("proof bridge /proof: empty proof or salt")
	}
	return out, nil
}

// Cookies fetches the bridge's current cookies and builds a canonical '; '-joined Cookie header.
func (c *Client) Cookies(ctx context.Context) ([]Cookie, string, error) {
	data, err := c.do(ctx, http.MethodGet, "/cookies", nil)
	if err != nil {
		return nil, "", err
	}
	var out cookieResponse
	if err := json.Unmarshal(data, &out); err != nil {
		// Never embed raw /cookies body in errors to avoid leaking cookie material.
		return nil, "", fmt.Errorf("proof bridge /cookies: decode response: %w", err)
	}
	if len(out.Cookies) == 0 {
		return nil, "", fmt.Errorf("proof bridge /cookies: no cookies")
	}
	header := buildCookieHeader(out.Cookies)
	if header == "" {
		return nil, "", fmt.Errorf("proof bridge /cookies: no valid cookies")
	}
	return out.Cookies, header, nil
}

// Rotate triggers cookie rotation on the proof bridge (POST /rotate).
func (c *Client) Rotate(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodPost, "/rotate", struct{}{})
	return err
}

// Wake notifies a sleep-capable proof bridge (POST /wake) to leave idle sleep
// and refresh stale cookies before upstream calls. Bridges that do not
// implement /wake (HTTP 404) are treated as already awake.
func (c *Client) Wake(ctx context.Context) (bool, error) {
	status, data, err := c.doStatus(ctx, http.MethodPost, "/wake", struct{}{})
	if err != nil {
		if status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	var out WakeResult
	if len(data) > 0 {
		if uErr := json.Unmarshal(data, &out); uErr != nil {
			return false, fmt.Errorf("proof bridge /wake: decode response: %w", uErr)
		}
	}
	return out.Woke || out.Rotated, nil
}

// Health checks whether the proof bridge is reachable and healthy (GET /health).
func (c *Client) Health(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/health", nil)
	return err
}

func buildCookieHeader(cookies []Cookie) string {
	type selected struct {
		val       string
		domScore  int
		pathScore int
	}
	picked := make(map[string]selected, len(cookies))
	var order []string

	for _, ck := range cookies {
		name := strings.TrimSpace(ck.Name)
		val := strings.TrimSpace(ck.Value)
		if name == "" || val == "" || strings.EqualFold(val, "deleted") || strings.EqualFold(val, `""`) {
			continue
		}
		dom := strings.TrimSpace(ck.Domain)
		ds := 1
		if dom != "" {
			ds = googleCookieDomainScore(name, dom)
			if ds == 0 {
				continue
			}
		}
		ps := 0
		if p := strings.TrimSpace(ck.Path); p == "" || p == "/" {
			ps = 1
		}
		prev, exists := picked[name]
		if !exists {
			order = append(order, name)
			picked[name] = selected{val: val, domScore: ds, pathScore: ps}
			continue
		}
		if ds > prev.domScore || (ds == prev.domScore && ps > prev.pathScore) {
			picked[name] = selected{val: val, domScore: ds, pathScore: ps}
		}
	}

	if len(picked) == 0 {
		return ""
	}

	used := make(map[string]bool, len(picked))
	parts := make([]string, 0, len(picked))
	for _, name := range essentialCookieOrder {
		if s, ok := picked[name]; ok {
			parts = append(parts, name+"="+s.val)
			used[name] = true
		}
	}
	for _, name := range order {
		if used[name] {
			continue
		}
		parts = append(parts, name+"="+picked[name].val)
		used[name] = true
	}
	return strings.Join(parts, "; ")
}

func googleCookieDomainScore(name, domain string) int {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if d != "google.com" && !strings.HasSuffix(d, ".google.com") {
		return 0
	}
	switch name {
	case "OSID", "__Secure-OSID":
		if d == "gemini.google.com" {
			return 4
		}
		if d == "google.com" {
			return 3
		}
		return 2
	case "LSID", "__Host-1PLSID", "__Host-3PLSID", "__Host-GAPS", "ACCOUNT_CHOOSER":
		if d == "accounts.google.com" {
			return 4
		}
		if d == "google.com" {
			return 3
		}
		return 2
	default:
		if d == "google.com" {
			return 3
		}
		return 2
	}
}

func sanitizeErrorSnippet(raw string, limit int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = cookieSecretPattern.ReplaceAllString(s, "$1=[REDACTED]")
	s = bearerSecretPattern.ReplaceAllString(s, "$1[REDACTED]")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}
