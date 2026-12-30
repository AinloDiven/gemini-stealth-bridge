package webchannel

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/cookies"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

const (
	// Origin is the Gemini web origin used for SAPISIDHASH and CORS headers.
	Origin = "https://gemini.google.com"

	baseEndpoint      = "https://geminiweb-pa.clients6.google.com/v1/processSession"
	maxStreamBufBytes = 16 << 20
)

// Client speaks the Gemini WebChannel processSession protocol over a
// per-account transport.StealthClient.
type Client struct {
	sc           *transport.StealthClient
	cookieHeader string
	id           IdentityHeaders
	rid          atomic.Int64
	endpoint     string
}

// NewClient constructs a WebChannel client backed by sc.
func NewClient(sc *transport.StealthClient, cookieHeader string, id IdentityHeaders) *Client {
	c := &Client{
		sc:           sc,
		cookieHeader: cookieHeader,
		id:           id,
		endpoint:     baseEndpoint,
	}
	c.rid.Store(int64(10000 + randInt(90000)))
	return c
}

func (c *Client) nextRID() int64 { return c.rid.Add(1) }

func (c *Client) authUser() string {
	if strings.TrimSpace(c.id.AuthUser) != "" {
		return strings.TrimSpace(c.id.AuthUser)
	}
	return "0"
}

func (c *Client) headers(contentType string, extra map[string]string) map[string]string {
	h := map[string]string{
		"x-same-domain":  "",
		"sec-fetch-site": "same-site",
		"referer":        Origin + "/",
		"origin":         Origin,
	}
	if c.cookieHeader != "" {
		h["cookie"] = c.cookieHeader
	}
	if contentType != "" {
		h["content-type"] = contentType
	}
	for k, v := range extra {
		h[strings.ToLower(k)] = v
	}
	return h
}

func (c *Client) do(ctx context.Context, method, rawURL string, body []byte, contentType string, extra map[string]string) (*transport.Response, error) {
	if c == nil || c.sc == nil {
		return nil, transport.NewUpstreamError("webchannel client has nil StealthClient", 500, "internal_error", nil, nil)
	}
	res, err := c.sc.Do(ctx, transport.RequestOptions{
		Method:  method,
		URL:     rawURL,
		Kind:    transport.ReqKindCORS,
		Headers: c.headers(contentType, extra),
		Body:    body,
	})
	if err != nil {
		return nil, err
	}
	if res.Status != http.StatusOK {
		return res, classifyHTTPResponse(method, res.Status, res.Headers, res.Body)
	}
	return res, nil
}

func classifyHTTPResponse(op string, status int, headers map[string]string, body string) error {
	if status == http.StatusForbidden && (strings.Contains(body, "TOS_VIOLATION") || strings.Contains(body, "PERMISSION_DENIED")) {
		return transport.NewUpstreamError("account banned or restricted upstream (TOS_VIOLATION / PERMISSION_DENIED)", http.StatusForbidden, "account_banned", headers, nil)
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return transport.NewUpstreamError(fmt.Sprintf("%s failed: HTTP %d", op, status), status, "upstream_auth_error", headers, nil)
	case http.StatusTooManyRequests:
		return transport.NewUpstreamError(fmt.Sprintf("%s failed: HTTP 429 rate limited", op), http.StatusTooManyRequests, "rate_limit_error", headers, nil)
	default:
		snippet := strings.TrimSpace(body)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		if snippet != "" {
			return transport.NewUpstreamError(fmt.Sprintf("%s failed: HTTP %d: %s", op, status, snippet), status, "upstream_http_error", headers, nil)
		}
		return transport.NewUpstreamError(fmt.Sprintf("%s failed: HTTP %d", op, status), status, "upstream_http_error", headers, nil)
	}
}

func headerCaseInsensitive(headers map[string]string, key string) string {
	if v, ok := headers[key]; ok {
		return v
	}
	for k, v := range headers {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// Session represents one open WebChannel processSession channel.
type Session struct {
	c        *Client
	gsid     string
	sid      string
	authUser string
	lastAID  atomic.Int64
}

// OpenSession performs the count=0 handshake and returns an initialized Session.
func (c *Client) OpenSession(ctx context.Context) (*Session, error) {
	auth := cookies.SAPISIDHash(c.cookieHeader, Origin)
	if auth == "" {
		return nil, transport.NewUpstreamError("missing SAPISID in cookie header for WebChannel handshake", http.StatusUnauthorized, "upstream_auth_error", nil, nil)
	}

	block := []string{
		"Authorization:" + auth,
		"X-Goog-AuthUser:" + c.authUser(),
	}
	if c.id.APIKey != "" {
		block = append(block, "X-Goog-Api-Key:"+c.id.APIKey)
	}
	if c.id.ServerToken != "" {
		block = append(block, "X-Server-Token:"+c.id.ServerToken)
	}
	for _, kv := range c.id.Extra {
		if kv[0] != "" {
			block = append(block, kv[0]+":"+kv[1])
		}
	}

	q := url.Values{}
	q.Set("VER", "8")
	q.Set("RID", strconv.FormatInt(c.nextRID(), 10))
	q.Set("CVER", "22")
	q.Set("X-HTTP-Session-Id", "gsessionid")
	q.Set("$httpHeaders", strings.Join(block, "\r\n"))
	q.Set("zx", randAlpha(12))
	q.Set("t", "1")
	qs := strings.ReplaceAll(q.Encode(), "+", "%20")

	res, err := c.do(ctx, http.MethodPost, c.endpoint+"?"+qs, []byte("count=0"), "application/x-www-form-urlencoded", nil)
	if err != nil {
		return nil, err
	}

	gsid := headerCaseInsensitive(res.Headers, "x-http-session-id")
	if gsid == "" {
		gsid = randToken(32)
	}
	frames := ParseFrames(res.Body)
	if len(frames) == 0 {
		return nil, transport.NewUpstreamError("webchannel handshake returned no frames", http.StatusBadGateway, "upstream_parse_error", res.Headers, nil)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(frames[0].Raw, &arr); err != nil || len(arr) < 2 {
		return nil, transport.NewUpstreamError("webchannel handshake returned malformed frame", http.StatusBadGateway, "upstream_parse_error", res.Headers, err)
	}
	var inner []json.RawMessage
	if err := json.Unmarshal(arr[1], &inner); err != nil || len(inner) < 2 {
		return nil, transport.NewUpstreamError("webchannel handshake returned unexpected frame shape", http.StatusBadGateway, "upstream_parse_error", res.Headers, err)
	}
	var sid string
	if err := json.Unmarshal(inner[1], &sid); err != nil || sid == "" {
		return nil, transport.NewUpstreamError("webchannel handshake missing SID", http.StatusBadGateway, "upstream_parse_error", res.Headers, err)
	}

	return &Session{
		c:        c,
		gsid:     gsid,
		sid:      sid,
		authUser: c.authUser(),
	}, nil
}

func (s *Session) forwardURL(rid int64) string {
	q := url.Values{}
	q.Set("VER", "8")
	q.Set("gsessionid", s.gsid)
	q.Set("SID", s.sid)
	q.Set("RID", strconv.FormatInt(rid, 10))
	q.Set("AID", strconv.FormatInt(s.lastAID.Load(), 10))
	q.Set("zx", randAlpha(12))
	q.Set("t", "1")
	return s.c.endpoint + "?" + q.Encode()
}

func (s *Session) sessionExtraHeaders() map[string]string {
	return map[string]string{
		"x-http-session-id": s.gsid,
		"x-goog-authuser":   s.authUser,
	}
}

// Send posts one request slot (ofs 0 = config, 1 = prompt, 2 = ack).
func (s *Session) Send(ctx context.Context, ofs int, data []byte) ([]byte, error) {
	form := "count=1&ofs=" + strconv.Itoa(ofs) + "&req0___data__=" + url.QueryEscape(base64.StdEncoding.EncodeToString(data))
	res, err := s.c.do(ctx, http.MethodPost, s.forwardURL(s.c.nextRID()), []byte(form), "application/x-www-form-urlencoded", s.sessionExtraHeaders())
	if err != nil {
		return nil, err
	}
	return []byte(res.Body), nil
}

// SendPair posts two request slots (ofs=0 and ofs=1) in a single POST.
func (s *Session) SendPair(ctx context.Context, data0, data1 []byte) ([]byte, error) {
	form := "count=2&ofs=0&req0___data__=" + url.QueryEscape(base64.StdEncoding.EncodeToString(data0)) +
		"&req1___data__=" + url.QueryEscape(base64.StdEncoding.EncodeToString(data1))
	res, err := s.c.do(ctx, http.MethodPost, s.forwardURL(s.c.nextRID()), []byte(form), "application/x-www-form-urlencoded", s.sessionExtraHeaders())
	if err != nil {
		return nil, err
	}
	return []byte(res.Body), nil
}

func (s *Session) backwardURL() string {
	q := url.Values{}
	q.Set("gsessionid", s.gsid)
	q.Set("VER", "8")
	q.Set("RID", "rpc")
	q.Set("SID", s.sid)
	q.Set("AID", strconv.FormatInt(s.lastAID.Load(), 10))
	q.Set("CI", "0")
	q.Set("TYPE", "xmlhttp")
	q.Set("zx", randAlpha(12))
	q.Set("t", "1")
	return s.c.endpoint + "?" + q.Encode()
}

// Poll performs a single backward GET and returns any complete frames it carried.
func (s *Session) Poll(ctx context.Context) ([]Frame, error) {
	res, err := s.c.do(ctx, http.MethodGet, s.backwardURL(), nil, "", s.sessionExtraHeaders())
	if err != nil {
		return nil, err
	}
	frames := ParseFrames(res.Body)
	s.trackAID(frames)
	return frames, nil
}

// Stream opens the backward channel and invokes onFrames as complete frames
// arrive. Returning true stops streaming via transport.ErrStopStreaming.
func (s *Session) Stream(ctx context.Context, onFrames func([]Frame) bool) error {
	return s.StreamWithHeaders(ctx, nil, onFrames)
}

// StreamWithHeaders opens the backward channel like Stream, additionally
// invoking onHeaders when response headers arrive.
func (s *Session) StreamWithHeaders(ctx context.Context, onHeaders func(status int), onFrames func([]Frame) bool) error {
	if s.c == nil || s.c.sc == nil {
		return transport.NewUpstreamError("webchannel client has nil StealthClient", 500, "internal_error", nil, nil)
	}
	var (
		buf     []byte
		stopped bool
	)
	res, err := s.c.sc.Do(ctx, transport.RequestOptions{
		Method:    http.MethodGet,
		URL:       s.backwardURL(),
		Kind:      transport.ReqKindCORS,
		Headers:   s.c.headers("", s.sessionExtraHeaders()),
		OnHeaders: onHeaders,
		OnChunk: func(chunk string) error {
			buf = append(buf, chunk...)
			if len(buf) > maxStreamBufBytes {
				return transport.NewUpstreamError("webchannel stream frame exceeds size limit", http.StatusBadGateway, "upstream_parse_error", nil, nil)
			}
			frames, rest := parseFramesFromBuffer(buf)
			buf = rest
			if len(frames) > 0 {
				s.trackAID(frames)
				if onFrames != nil && onFrames(frames) {
					stopped = true
					return transport.ErrStopStreaming
				}
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	if res.Status != http.StatusOK {
		return classifyHTTPResponse("stream", res.Status, res.Headers, res.Body)
	}
	if !stopped && len(buf) > 0 {
		frames, _ := parseFramesFromBufferEOF(buf)
		if len(frames) > 0 {
			s.trackAID(frames)
			if onFrames != nil {
				onFrames(frames)
			}
		}
	}
	return nil
}

// LastAID returns the highest WebChannel array ID observed on this session.
func (s *Session) LastAID() int64 {
	if s == nil {
		return 0
	}
	return s.lastAID.Load()
}

func (s *Session) trackAID(frames []Frame) {
	for _, f := range frames {
		for {
			cur := s.lastAID.Load()
			if f.AID <= cur {
				break
			}
			if s.lastAID.CompareAndSwap(cur, f.AID) {
				break
			}
		}
	}
}

// Ack posts the ofs=2 acknowledgement.
func (s *Session) Ack(ctx context.Context, ack []byte) error {
	_, err := s.Send(ctx, 2, ack)
	return err
}

// Close sends the WebChannel terminate notification even if ctx is already cancelled.
func (s *Session) Close(ctx context.Context) {
	if s == nil || s.c == nil || s.c.sc == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	termCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	q := url.Values{}
	q.Set("VER", "8")
	q.Set("gsessionid", s.gsid)
	q.Set("SID", s.sid)
	q.Set("RID", strconv.FormatInt(s.c.nextRID(), 10))
	q.Set("TYPE", "terminate")
	q.Set("zx", randAlpha(12))
	_, _ = s.c.do(termCtx, http.MethodPost, s.c.endpoint+"?"+q.Encode(), nil, "text/plain;charset=UTF-8", nil)
}

func randInt(n int) int {
	if n <= 0 {
		return 0
	}
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return int(time.Now().UnixNano()) % n
	}
	return (int(b[0])<<8 | int(b[1])) % n
}

func randToken(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

const alphaChars = "abcdefghijklmnopqrstuvwxyz0123456789"

func randAlpha(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = 'a'
		}
		return string(b)
	}
	for i := range b {
		b[i] = alphaChars[int(b[i])%len(alphaChars)]
	}
	return string(b)
}
