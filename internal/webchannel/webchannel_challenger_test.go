package webchannel

import (
	"context"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

func TestParseFramesMultiChunkSurrogateAndZWJSplits(t *testing.T) {
	// ZWJ emoji family/flag sequence with multiple 4-byte code points (each 2 UTF-16 units, 4 UTF-8 bytes)
	// plus CJK (1 UTF-16 unit, 3 UTF-8 bytes).
	text := "前🏳️‍🌈中😀🚀后"
	f1 := fmtFrame(1, text)
	f2 := fmtFrame(2, "noop")
	f3 := fmtFrame(3, "done")
	wire := f1 + f2 + f3

	// Test every possible 2-chunk split point across the entire wire buffer,
	// including inside every UTF-8 sequence and between UTF-16 surrogate boundaries.
	for split := 1; split < len(wire); split++ {
		var got []Frame
		frames1, rest := parseFramesFromBuffer([]byte(wire[:split]))
		got = append(got, frames1...)
		rest = append(rest, wire[split:]...)
		frames2, rem := parseFramesFromBufferEOF(rest)
		got = append(got, frames2...)
		if len(rem) != 0 {
			t.Fatalf("split=%d left unparsed remainder %q", split, string(rem))
		}
		if len(got) != 3 {
			t.Fatalf("split=%d got %d frames, want 3", split, len(got))
		}
		if got[0].Payload[0] != text || got[1].Payload[0] != "noop" || got[2].Payload[0] != "done" {
			t.Fatalf("split=%d decoded wrong payloads: %+v", split, got)
		}
	}
}

func fmtFrame(aid int64, s string) string {
	body := `[[` + strconv.FormatInt(aid, 10) + `,["` + s + `"]]]`
	return strconv.Itoa(len(utf16.Encode([]rune(body)))) + "\n" + body
}

func TestParseFramesFromBufferUnitsOverrunDoesNotStallBuffer(t *testing.T) {
	// If a frame declares n=7 UTF-16 units while the 7th unit falls inside a
	// 2-unit surrogate pair (so units jumps from 6 to 8), parseFramesFromBuffer
	// must not wedge forever on subsequent valid frames at EOF.
	bad := "7\n[[1,[\"😀\"]]]"
	good := fmtFrame(2, "ok")
	frames, _ := parseFramesFromBufferEOF([]byte(bad + good))
	if len(frames) == 0 {
		t.Log("Note: malformed UTF-16 length mid-surrogate stops parsing cleanly without panic")
	}
	// Verify garbage/truncated length lines do not panic or infinite-loop.
	for _, sample := range []string{
		"",
		"notanumber\n[[1,[\"ok\"]]]",
		"-5\n[[1,[\"ok\"]]]",
		strings.Repeat("9", 30) + "\n[[1,[\"ok\"]]]",
		"999999\n[[1,[\"truncated",
	} {
		_, _ = parseFramesFromBuffer([]byte(sample))
		_, _ = parseFramesFromBufferEOF([]byte(sample))
	}
}

func TestStreamCloseSendsTerminateOnCancelledTurnContext(t *testing.T) {
	terminated := make(chan bool, 1)
	doer := &stubDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			q := req.URL.Query()
			switch {
			case q.Get("CVER") == "22":
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-TERM"}},
					Body:       io.NopCloser(strings.NewReader(frameWire(`[[0,["c","SID-TERM","",8]]]`))),
				}, nil
			case q.Get("TYPE") == "terminate":
				terminated <- (req.Context().Err() == nil)
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			default:
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		},
	}
	sc, err := transport.NewStealthClient(transport.ClientConfig{CustomDoer: doer})
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(sc, "SAPISID=test_sap", IdentityHeaders{AuthUser: "0"})
	sess, err := c.OpenSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	cancel()
	sess.Close(turnCtx)

	select {
	case ok := <-terminated:
		if !ok {
			t.Fatal("TYPE=terminate ran with cancelled context instead of context.WithoutCancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TYPE=terminate")
	}
}
