package webchannel

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/cookies"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func frameWire(body string) string {
	return strconv.Itoa(utf16Len(body)) + "\n" + body
}

func TestSplitFramesAndIncrementalBufferUTF16(t *testing.T) {
	// Include ASCII, 3-byte CJK (1 UTF-16 unit each), and 4-byte emoji (2 UTF-16 units / surrogate pair).
	p1 := fmt.Sprintf(`[[1,[%q]]]`, base64.StdEncoding.EncodeToString([]byte("hello 世界 😀🚀!")))
	// Also test raw CJK + emoji directly inside the JSON string (not base64) so UTF-16 vs UTF-8 byte lengths diverge!
	p2 := `[[2,["世界😀🚀你好"]]]`
	p3 := `[[3,["noop"]]]`

	wire := frameWire(p1) + frameWire(p2) + frameWire(p3)

	// Verify SplitFrames on full payload.
	chunks := SplitFrames(wire)
	if len(chunks) != 3 {
		t.Fatalf("SplitFrames got %d chunks, want 3", len(chunks))
	}
	if chunks[1] != p2 {
		t.Fatalf("chunk[1] = %q, want %q", chunks[1], p2)
	}

	// Verify incremental parseFramesFromBuffer byte-by-byte (splitting every multi-byte UTF-8 rune
	// and surrogate pair, and hitting byte-count == utf16-count halfway through p2).
	var buf []byte
	var got []Frame
	for i := 0; i < len(wire); i++ {
		buf = append(buf, wire[i])
		frames, rest := parseFramesFromBuffer(buf)
		buf = rest
		got = append(got, frames...)
	}
	if len(buf) != 0 {
		t.Fatalf("unconsumed buffer remainder %q", string(buf))
	}
	if len(got) != 3 {
		t.Fatalf("incremental got %d frames, want 3", len(got))
	}
	if got[1].AID != 2 || len(got[1].Payload) != 1 || got[1].Payload[0] != "世界😀🚀你好" {
		t.Fatalf("frame[1] = %+v", got[1])
	}
	if got[2].AID != 3 || len(got[2].Payload) != 1 || got[2].Payload[0] != "noop" {
		t.Fatalf("frame[2] = %+v", got[2])
	}
}

func TestParseFramesFromBufferSplitChunkLengths(t *testing.T) {
	// Frame with 10 CJK chars (10 UTF-16 units, 30 UTF-8 bytes) inside JSON:
	// total UTF-16 len = len(`[[1,["`) + 10 + len(`"]]]`) = 6 + 10 + 4 = 20 UTF-16 units, 40 UTF-8 bytes.
	payload := `[[1,["一二三四五六七八九十"]]]`
	wire := frameWire(payload)

	// Cut after 25 bytes (> 20 UTF-16 length, < 40 UTF-8 byte length) AND mid-UTF-8 char!
	cut := 3 + 25 // "20\n" + 25 bytes
	frames1, rest := parseFramesFromBuffer([]byte(wire[:cut]))
	if len(frames1) != 0 {
		t.Fatalf("expected 0 frames on partial UTF-16 chunk, got %d", len(frames1))
	}
	if string(rest) != wire[:cut] {
		t.Fatalf("expected full buffer preserved, got %q", string(rest))
	}

	rest = append(rest, wire[cut:]...)
	frames2, rem := parseFramesFromBuffer(rest)
	if len(rem) != 0 || len(frames2) != 1 || frames2[0].Payload[0] != "一二三四五六七八九十" {
		t.Fatalf("after completion got frames=%+v rem=%q", frames2, string(rem))
	}
}

type stubDoer struct {
	mu   sync.Mutex
	fn   func(req *fhttp.Request) (*fhttp.Response, error)
	reqs []*fhttp.Request
}

func (d *stubDoer) Do(req *fhttp.Request) (*fhttp.Response, error) {
	d.mu.Lock()
	d.reqs = append(d.reqs, req)
	fn := d.fn
	d.mu.Unlock()
	return fn(req)
}

func (d *stubDoer) CloseIdleConnections() {}

type chunkedReader struct {
	chunks []string
	idx    int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.idx])
	r.chunks[r.idx] = r.chunks[r.idx][n:]
	if len(r.chunks[r.idx]) == 0 {
		r.idx++
	}
	return n, nil
}

func TestWebChannelClientLifecycleOverStealthClient(t *testing.T) {
	var (
		mu             sync.Mutex
		sawHandshake   bool
		sawConfig      bool
		sawPrompt      bool
		sawAck         bool
		sawTerminate   bool
		handshakeQuery url.Values
		handshakeHdrs  fhttp.Header
	)

	streamFrame1 := frameWire(`[[1,["世界😀"]]]`)
	streamFrame2 := frameWire(`[[2,["done"]]]`)
	// Split right in the middle of the 4-byte emoji inside streamFrame1.
	emojiIdx := strings.Index(streamFrame1, "😀") + 2
	chunkA := streamFrame1[:emojiIdx]
	chunkB := streamFrame1[emojiIdx:] + streamFrame2
	chunkC := frameWire(`[[3,["ignored-after-stop"]]]`)

	doer := &stubDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			q := req.URL.Query()
			var bodyBytes []byte
			if req.Body != nil {
				bodyBytes, _ = io.ReadAll(req.Body)
			}
			bodyStr := string(bodyBytes)

			// Verify HAR-aligned outer headers on every processSession request.
			// StealthClient stores HTTP/2 wire headers with lowercase keys.
			headerVal := func(k string) string {
				if vals := req.Header[strings.ToLower(k)]; len(vals) > 0 {
					return vals[0]
				}
				return req.Header.Get(k)
			}
			if got := headerVal("x-same-domain"); got != "" {
				t.Errorf("x-same-domain should be empty/omitted, got %q", got)
			}
			if got := headerVal("x-http-session-id"); got != "" {
				t.Errorf("x-http-session-id should be omitted on outer headers (matches HAR), got %q", got)
			}
			if got := headerVal("x-goog-authuser"); got != "" {
				t.Errorf("x-goog-authuser should be omitted on outer headers (matches HAR), got %q", got)
			}
			if got := headerVal("pragma"); got != "no-cache" {
				t.Errorf("pragma = %q, want no-cache", got)
			}
			if got := headerVal("cache-control"); got != "no-cache" {
				t.Errorf("cache-control = %q, want no-cache", got)
			}
			if got := headerVal("sec-fetch-site"); got != "same-site" {
				t.Errorf("sec-fetch-site = %q, want same-site", got)
			}
			if got := headerVal("referer"); got != "https://gemini.google.com/" {
				t.Errorf("referer = %q, want https://gemini.google.com/", got)
			}
			if got := headerVal("origin"); got != "https://gemini.google.com" {
				t.Errorf("origin = %q, want https://gemini.google.com", got)
			}

			mu.Lock()
			defer mu.Unlock()
			switch {
			case q.Get("CVER") == "22":
				sawHandshake = true
				handshakeQuery = q
				handshakeHdrs = req.Header.Clone()
				hsFrame := frameWire(`[[0,["c","SID-123","",8]]]`)
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-456"}},
					Body:       io.NopCloser(strings.NewReader(hsFrame)),
				}, nil
			case q.Get("TYPE") == "xmlhttp":
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(&chunkedReader{chunks: []string{chunkA, chunkB, chunkC}}),
				}, nil
			case q.Get("TYPE") == "terminate":
				sawTerminate = true
				if err := req.Context().Err(); err != nil {
					t.Errorf("terminate request should use uncancelled context, got err=%v", err)
				}
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			case strings.Contains(bodyStr, "ofs=0") && strings.Contains(bodyStr, "count=2"):
				sawConfig = true
				sawPrompt = true
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			case strings.Contains(bodyStr, "ofs=0"):
				sawConfig = true
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			case strings.Contains(bodyStr, "ofs=2"):
				sawAck = true
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			default:
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}
		},
	}

	sc, err := transport.NewStealthClient(transport.ClientConfig{CustomDoer: doer})
	if err != nil {
		t.Fatalf("NewStealthClient: %v", err)
	}

	cookieHdr := "SAPISID=test_sapisid; __Secure-1PSID=psid_val"
	c := NewClient(sc, cookieHdr, IdentityHeaders{
		AuthUser:    "0",
		APIKey:      "AIzaTestKey",
		ServerToken: "ServerTok123",
		Extra: [][2]string{
			{"x-goog-ext-73010989-bin", "CAA="},
			{"X-WebChannel-Content-Type", "application/x-protobuf"},
		},
	})

	sess, err := c.OpenSession(context.Background())
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	if !sawHandshake || sess.gsid != "GSID-456" || sess.sid != "SID-123" {
		t.Fatalf("unexpected session: gsid=%q sid=%q saw=%v", sess.gsid, sess.sid, sawHandshake)
	}
	_ = handshakeHdrs
	hh := handshakeQuery.Get("$httpHeaders")
	if !strings.Contains(hh, "Authorization:SAPISIDHASH ") {
		t.Fatalf("$httpHeaders missing SAPISIDHASH: %q", hh)
	}
	expectedPrefix := cookies.SAPISIDHash(cookieHdr, Origin)
	// Same-second timestamp check (first 21 chars: "SAPISIDHASH <10digits>_")
	if len(expectedPrefix) < 25 || !strings.Contains(hh, expectedPrefix[:22]) {
		t.Fatalf("Authorization hash mismatch: got %q, want prefix %q", hh, expectedPrefix[:22])
	}
	if !strings.Contains(hh, "X-Goog-Api-Key:AIzaTestKey") || !strings.Contains(hh, "X-Server-Token:ServerTok123") {
		t.Fatalf("$httpHeaders missing identity tokens: %q", hh)
	}

	if _, err := sess.SendPair(context.Background(), []byte("cfg"), []byte("prompt")); err != nil {
		t.Fatalf("SendPair: %v", err)
	}
	if !sawConfig || !sawPrompt {
		t.Fatalf("SendPair did not hit config/prompt")
	}

	var streamed []Frame
	err = sess.Stream(context.Background(), func(frames []Frame) bool {
		streamed = append(streamed, frames...)
		for _, f := range frames {
			if len(f.Payload) > 0 && f.Payload[0] == "done" {
				return true // must trigger transport.ErrStopStreaming
			}
		}
		return false
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if len(streamed) != 2 || streamed[0].Payload[0] != "世界😀" || streamed[1].Payload[0] != "done" {
		t.Fatalf("unexpected streamed frames: %+v", streamed)
	}

	if err := sess.Ack(context.Background(), []byte{0x22, 0x02, 0x08, 0x01}); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	if !sawAck {
		t.Fatal("Ack not sent")
	}

	// Close must still fire TYPE=terminate when passed an already-cancelled context.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	sess.Close(cancelledCtx)
	if !sawTerminate {
		t.Fatal("Close did not send TYPE=terminate on cancelled context")
	}
}

func TestWebChannelErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		status   int
		wantCode string
	}{
		{401, "upstream_auth_error"},
		{403, "upstream_auth_error"},
		{429, "rate_limit_error"},
		{502, "upstream_http_error"},
	} {
		doer := &stubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				return &fhttp.Response{
					StatusCode: tc.status,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader("error")),
				}, nil
			},
		}
		sc, _ := transport.NewStealthClient(transport.ClientConfig{CustomDoer: doer, Timeout: 5 * time.Second})
		c := NewClient(sc, "SAPISID=test", IdentityHeaders{AuthUser: "0"})
		_, err := c.OpenSession(context.Background())
		var ue *transport.UpstreamError
		if !errors.As(err, &ue) {
			t.Fatalf("status %d: expected UpstreamError, got %v", tc.status, err)
		}
		if ue.StatusCode != tc.status || ue.Code != tc.wantCode {
			t.Fatalf("status %d: got (%d, %q), want (%d, %q)", tc.status, ue.StatusCode, ue.Code, tc.status, tc.wantCode)
		}
	}
}
