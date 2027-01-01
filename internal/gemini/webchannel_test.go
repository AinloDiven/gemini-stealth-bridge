package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/proof"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/webchannel"
)

func wrapWebChannelFrame(aid int64, payloads ...string) string {
	b, _ := json.Marshal([]any{[]any{aid, payloads}})
	s := string(b)
	return strconv.Itoa(len(utf16.Encode([]rune(s)))) + "\n" + s
}

func encodeTestWebChannelPayload(
	cid, rid, rcid, text, thoughts, token, title, modelID, modelLabel string,
	status uint64,
	failure bool,
	action *ActionStatus,
) []byte {
	var m44 proto.Writer
	m44.Message(2, func(w *proto.Writer) {
		if cid != "" {
			w.String(1, cid)
		}
		if rid != "" {
			w.String(2, rid)
		}
	})
	if rcid != "" || text != "" || thoughts != "" || status > 0 {
		m44.Message(5, func(f5 *proto.Writer) {
			if rcid != "" {
				f5.String(1, rcid)
			}
			if text != "" {
				f5.Message(2, func(b2 *proto.Writer) {
					b2.String(1, text)
				})
			}
			if status > 0 {
				f5.Message(9, func(b9 *proto.Writer) {
					b9.Uint(1, status)
				})
			}
			if thoughts != "" {
				f5.Message(38, func(f38 *proto.Writer) {
					f38.Message(1, func(t1 *proto.Writer) {
						t1.String(1, thoughts)
					})
				})
			}
		})
	}
	if action != nil {
		m44.Message(7, func(f7 *proto.Writer) {
			if action.StatusTemplate != "" {
				f7.String(1, action.StatusTemplate)
			}
			if action.ToolID != "" || action.ToolTitle != "" {
				f7.Message(2, func(f2 *proto.Writer) {
					if action.ToolID != "" {
						f2.String(1, action.ToolID)
					}
					if action.ToolTitle != "" {
						f2.Message(2, func(meta *proto.Writer) {
							meta.String(3, action.ToolTitle)
							if action.StatusTemplate != "" {
								meta.String(6, action.StatusTemplate)
							}
						})
					}
				})
			}
			if action.ThinkingTitle != "" {
				f7.Message(6, func(f6 *proto.Writer) {
					f6.String(1, action.ThinkingTitle)
				})
			}
			if action.BranchTitle != "" {
				f7.Message(13, func(f13 *proto.Writer) {
					f13.String(9, action.BranchTitle)
				})
			}
		})
	}
	if title != "" {
		m44.Message(11, func(f11 *proto.Writer) {
			f11.String(1, title)
		})
	}
	if token != "" {
		m44.String(26, token)
	}
	if failure {
		m44.Uint(32, 1)
	}
	if modelID != "" {
		m44.String(40, modelID)
	}
	if modelLabel != "" {
		m44.String(43, modelLabel)
	}

	var m2 proto.Writer
	m2.Uint(1, 1)
	m2.Message(7, func(m7 *proto.Writer) {
		m7.Message(1, func(m1 *proto.Writer) {
			m1.Message(4, func(m4 *proto.Writer) {
				m4.Raw(4, m44.Bytes())
			})
		})
	})
	var root proto.Writer
	root.Raw(2, m2.Bytes())
	return root.Bytes()
}

func TestWebChannelSessionBuildersMatchHAR(t *testing.T) {
	model := &ModelInfo{
		ModelID:       "56fdd199312815e2",
		ModelName:     "gemini-4-helium",
		Capacity:      2,
		CapacityField: 12,
		ModelNumber:   1,
	}
	now := time.Unix(1798612382, 0)
	hdrs := BuildWebChannelExtHeaders(model, 4, "en", "CFG-UUID", "CLIENT-UUID", "boq_gemini-web-uiserver_20261218.13_p0", "Asia/Shanghai", now)
	if len(hdrs) != 5 {
		t.Fatalf("expected 5 ext headers, got %d", len(hdrs))
	}
	ext525Bytes, err := base64.StdEncoding.DecodeString(hdrs[0][1])
	if err != nil {
		t.Fatalf("decode ext-525001261: %v", err)
	}
	extFields, err := proto.Decode(ext525Bytes)
	if err != nil {
		t.Fatalf("proto decode ext-525001261: %v", err)
	}
	if f, ok := proto.Get(extFields, 5); !ok || string(f.Bytes) != "56fdd199312815e2" {
		t.Fatalf("ext field 5 = %q, ok=%v", f.Bytes, ok)
	}
	if f, ok := proto.Get(extFields, 7); !ok || string(f.Bytes) != "en" {
		t.Fatalf("ext field 7 = %q, ok=%v", f.Bytes, ok)
	}
	if f, ok := proto.Get(extFields, 15); !ok || f.Var != 1 {
		t.Fatalf("ext field 15 = %d, ok=%v", f.Var, ok)
	}
	if f, ok := proto.Get(extFields, 16); !ok || f.Var != 4 {
		t.Fatalf("ext field 16 (thinkingLevel) = %d, want 4", f.Var)
	}
	if f, ok := proto.Get(extFields, 17); !ok || string(f.Bytes) != "CLIENT-UUID" {
		t.Fatalf("ext field 17 = %q, ok=%v", f.Bytes, ok)
	}
	if f, ok := proto.Get(extFields, 28); !ok || string(f.Bytes) != "Asia/Shanghai" {
		t.Fatalf("ext field 28 = %q, ok=%v", f.Bytes, ok)
	}

	f8 := BuildWAAField8(SessionConfigParams{
		Language:        "en",
		ConfigUUID:      "CFG-UUID",
		Proof:           "!proof-value",
		Salt:            "06c14d9c4763c77b78577428cf617f6c",
		CID:             "c_123",
		ContextToken:    "AwAAA",
		Turn:            2,
		ModelNumber:     3,
		ThinkingLevel:   2,
		Temporary:       true,
		DisableTools:    true,
		PersonalContext: "off",
	})
	if gotProof, ok := ProofFromField8(f8); !ok || gotProof != "!proof-value" {
		t.Fatalf("ProofFromField8 = %q, %v", gotProof, ok)
	}
	cfg := BuildWebChannelConfig("56fdd199312815e2", "en", "CFG-UUID", f8)
	cfgTop, err := proto.Decode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f1Inner, ok, err := proto.SubMessage(cfgTop, 1)
	if err != nil || !ok {
		t.Fatalf("missing f1 inner: ok=%v err=%v", ok, err)
	}
	f1Head, ok, err := proto.SubMessage(f1Inner, 1)
	if err != nil || !ok {
		t.Fatalf("missing f1.f1: ok=%v err=%v", ok, err)
	}
	if f, ok := proto.Get(f1Head, 2); !ok || string(f.Bytes) != "56fdd199312815e2" {
		t.Fatalf("f1.f1.f2 = %q", f.Bytes)
	}
	if f, ok := proto.Get(f1Head, 5); !ok || len(f.Bytes) == 0 {
		t.Fatalf("missing f1.f1.f5")
	}
	f1_8, ok, err := proto.SubMessage(f1Inner, 8)
	if err != nil || !ok {
		t.Fatalf("missing f1.f8")
	}
	f5, ok, err := proto.SubMessage(f1_8, 5)
	if err != nil || !ok {
		t.Fatalf("missing f1.f8.f5")
	}
	leaves, ok, err := proto.SubMessage(f5, 1)
	if err != nil || !ok {
		t.Fatalf("missing leaves")
	}
	checkVar := func(num int, want uint64) {
		t.Helper()
		if f, ok := proto.Get(leaves, num); !ok || f.Var != want {
			t.Errorf("leaf %d = %d (ok=%v), want %d", num, f.Var, ok, want)
		}
	}
	checkVar(12, 1) // DisableTools
	checkVar(46, 1) // Temporary
	checkVar(68, 1) // PersonalContext=off
	checkVar(80, 3) // ModelNumber
	checkVar(81, 2) // ThinkingLevel=high
	if f72, ok, err := proto.SubMessage(leaves, 72); err != nil || !ok {
		t.Fatalf("missing leaf 72")
	} else {
		if f, ok := proto.Get(f72, 1); !ok || string(f.Bytes) != "c_123" {
			t.Errorf("leaf 72.1 = %q", f.Bytes)
		}
		if f, ok := proto.Get(f72, 8); !ok || string(f.Bytes) != "AwAAA" {
			t.Errorf("leaf 72.8 = %q", f.Bytes)
		}
	}
	if ack := BuildWebChannelAck(); len(ack) != 4 || ack[0] != 0x22 || ack[1] != 0x02 || ack[2] != 0x08 || ack[3] != 0x01 {
		t.Fatalf("ack bytes = %x, want 22020801", ack)
	}
}

func TestParseWebChannelPayloadHARFixtures(t *testing.T) {
	// 1. Real frame shape from 2026-12-30 HAR (CID, RID, RCID, Text, Status=2, ModelID, ModelLabel, empty f38)
	pb1 := encodeTestWebChannelPayload(
		"c_4629c29eb06ef536",
		"r_73065c87a83cf664",
		"rc_8f5b0f4db421903e",
		"Hello! How can I help you today?",
		"",
		"",
		"",
		"56fdd199312815e2",
		"Helium",
		2,
		false,
		nil,
	)
	u1, ok := ParseWebChannelPayload(pb1)
	if !ok {
		t.Fatal("ParseWebChannelPayload returned false")
	}
	if u1.CID != "c_4629c29eb06ef536" || u1.RID != "r_73065c87a83cf664" || u1.RCID != "rc_8f5b0f4db421903e" {
		t.Fatalf("unexpected ids: %+v", u1)
	}
	if u1.Text != "Hello! How can I help you today?" || !u1.Done || u1.Status != 2 {
		t.Fatalf("unexpected text/status: %+v", u1)
	}
	if u1.AnsweredModelID != "56fdd199312815e2" || u1.AnsweredModelLabel != "Helium" {
		t.Fatalf("unexpected answered model: %+v", u1)
	}

	// 2. Real frame shape from 2026-12-07 HAR (Thoughts in m44.f5.f38.f1.f1 + ActionStatus in m44.f7 + FailureReply)
	pb2 := encodeTestWebChannelPayload(
		"c_7b62d8f07f9dc60c",
		"r_999",
		"rc_0d0d7bef4a50d78d",
		"Final answer",
		"**Determined resource requirements**\n\nAssessed guidelines.",
		"",
		"Friendly Greeting",
		"56fdd199312815e2",
		"4 Hydrogen 中阶",
		2,
		true,
		&ActionStatus{
			ThinkingTitle:  "Evaluating whether external skill resources are needed",
			ToolID:         "skills",
			ToolTitle:      "Skills: 伊珂丝",
			StatusTemplate: "{tool_logo_placeholder} Skills: 伊珂丝",
			BranchTitle:    "开启新对话交流",
		},
	)
	u2, ok := ParseWebChannelPayload(pb2)
	if !ok {
		t.Fatal("ParseWebChannelPayload(pb2) returned false")
	}
	if u2.Thoughts != "**Determined resource requirements**\n\nAssessed guidelines." {
		t.Fatalf("Thoughts = %q", u2.Thoughts)
	}
	if u2.Title != "Friendly Greeting" || !u2.FailureReply {
		t.Fatalf("Title=%q FailureReply=%v", u2.Title, u2.FailureReply)
	}
	if u2.Action == nil || u2.Action.ToolID != "skills" || u2.Action.ToolTitle != "Skills: 伊珂丝" || u2.Activity != "开启新对话交流" {
		t.Fatalf("unexpected Action/Activity: action=%+v activity=%q", u2.Action, u2.Activity)
	}

	// 3. ContextToken frame vs "response_committed" marker
	pbCommit := encodeTestWebChannelPayload("c_1", "r_1", "", "", "", "response_committed", "", "", "", 0, false, nil)
	uCommit, ok := ParseWebChannelPayload(pbCommit)
	if !ok || uCommit.Token != "" {
		t.Fatalf("response_committed must not populate Token, got %q", uCommit.Token)
	}
	pbToken := encodeTestWebChannelPayload("c_1", "r_1", "", "", "", "AwAAAAAAAAAQANM7mBjXKZR5hXFaLBo", "", "", "", 0, false, nil)
	uToken, ok := ParseWebChannelPayload(pbToken)
	if !ok || uToken.Token != "AwAAAAAAAAAQANM7mBjXKZR5hXFaLBo" {
		t.Fatalf("Token = %q", uToken.Token)
	}
}

type wcStubDoer struct {
	mu sync.Mutex
	fn func(req *fhttp.Request) (*fhttp.Response, error)
}

func (d *wcStubDoer) Do(req *fhttp.Request) (*fhttp.Response, error) {
	return d.fn(req)
}

func (d *wcStubDoer) CloseIdleConnections() {}

func TestRunWebChannelTurnSuccessAndContinuation(t *testing.T) {
	var (
		mu              sync.Mutex
		sawRefresh      bool
		sawConfigF72    bool
		sawAck          bool
		sawTerminate    bool
		capturedProof   string
	)
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proof" {
			var req proof.ProofRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.Refresh {
				sawRefresh = true
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(proof.Proof{
				Proof: "!minted-proof",
				Salt:  "00112233445566778899aabbccddeeff",
				Text:  req.Prompt,
				QH:    "qh",
				Len:   13,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer proofSrv.Close()

	// Build stream containing:
	// - replayed prevRID frame (must be skipped!)
	// - thinking + activity frame
	// - done text frame (with ModelID/Label)
	// - trailing ContextToken frame
	b64 := base64.StdEncoding.EncodeToString
	replayedFrame := b64(encodeTestWebChannelPayload("c_prev", "r_prev", "rc_prev", "OLD REPLAY", "", "", "", "", "", 2, false, nil))
	thinkFrame := b64(encodeTestWebChannelPayload("c_prev", "r_new", "rc_new", "", "Thinking step 1", "", "", "56fdd199312815e2", "Helium", 1, false, &ActionStatus{BranchTitle: "Reasoning"}))
	doneFrame := b64(encodeTestWebChannelPayload("c_prev", "r_new", "rc_new", "New turn answer!", "Thinking step 1", "", "", "56fdd199312815e2", "Helium", 2, false, nil))
	tokFrame := b64(encodeTestWebChannelPayload("c_prev", "r_new", "", "", "", "Aw_NEW_TOKEN", "", "", "", 0, false, nil))

	streamBody := wrapWebChannelFrame(1, replayedFrame) +
		wrapWebChannelFrame(2, thinkFrame) +
		wrapWebChannelFrame(3, doneFrame) +
		wrapWebChannelFrame(4, tokFrame)

	doer := &wcStubDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			q := req.URL.Query()
			var rawBody []byte
			if req.Body != nil {
				rawBody, _ = io.ReadAll(req.Body)
			}
			bodyStr := string(rawBody)

			switch {
			case q.Get("CVER") == "22":
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-1"}},
					Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-1"))),
				}, nil
			case q.Get("TYPE") == "xmlhttp":
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(streamBody)),
				}, nil
			case q.Get("TYPE") == "terminate":
				mu.Lock()
				sawTerminate = true
				mu.Unlock()
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			case strings.Contains(bodyStr, "ofs=0"):
				vals, _ := url.ParseQuery(bodyStr)
				cfgRaw, _ := base64.StdEncoding.DecodeString(vals.Get("req0___data__"))
				top, _ := proto.Decode(cfgRaw)
				f1, _, _ := proto.SubMessage(top, 1)
				if f8Raw, ok := proto.Get(f1, 8); ok {
					if gp, ok := ProofFromField8(f8Raw.Bytes); ok {
						mu.Lock()
						capturedProof = gp
						mu.Unlock()
					}
				}
				f8, _, _ := proto.SubMessage(f1, 8)
				f5, _, _ := proto.SubMessage(f8, 5)
				leaves, _, _ := proto.SubMessage(f5, 1)
				if f72, ok, _ := proto.SubMessage(leaves, 72); ok {
					c1, _ := proto.Get(f72, 1)
					c8, _ := proto.Get(f72, 8)
					if string(c1.Bytes) == "c_prev" && string(c8.Bytes) == "Aw_PREV_TOKEN" {
						mu.Lock()
						sawConfigF72 = true
						mu.Unlock()
					}
				}
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			case strings.Contains(bodyStr, "ofs=2"):
				mu.Lock()
				sawAck = true
				mu.Unlock()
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

	var updates []*LineParseResult
	resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient: sc,
		ProofClient:   proof.NewClient(proofSrv.URL),
		CookieHeader:  "SAPISID=test_sapisid",
		Identity: webchannel.IdentityHeaders{
			AuthUser:    "0",
			APIKey:      "AIzaTest",
			ServerToken: "ServTok",
		},
		Model: &ModelInfo{
			ModelID:     "56fdd199312815e2",
			ModelNumber: 1,
			Capacity:    2,
		},
		ThinkingLevel: 4,
		Metadata:      BuildContinuationMetadata("c_prev", "r_prev", "rc_prev", "Aw_PREV_TOKEN"),
		Turn:          1,
		RefreshProof:  true,
		Prompt:        "Follow up question",
	}, func(u *LineParseResult) error {
		updates = append(updates, u)
		return nil
	})
	if err != nil {
		t.Fatalf("runWebChannelTurn: %v", err)
	}
	if !sawRefresh || capturedProof != "!minted-proof" || !sawConfigF72 || !sawAck || !sawTerminate {
		t.Fatalf("flags refresh=%v proof=%q f72=%v ack=%v term=%v", sawRefresh, capturedProof, sawConfigF72, sawAck, sawTerminate)
	}
	if resp.CID != "c_prev" || resp.RID != "r_new" || resp.Body != "New turn answer!" {
		t.Fatalf("unexpected StreamResponse: %+v", resp)
	}
	var gotToken, gotThoughts, gotModelLabel string
	for _, u := range updates {
		for _, f := range u.Frames {
			if strings.Contains(f.Text, "OLD REPLAY") {
				t.Fatalf("replayed frame with prevRID was not skipped: %+v", f)
			}
			if f.Thoughts != "" {
				gotThoughts = f.Thoughts
			}
		}
		if u.ContextToken != "" {
			gotToken = u.ContextToken
		}
		if u.AnsweredModelLabel != "" {
			gotModelLabel = u.AnsweredModelLabel
		}
	}
	if gotToken != "Aw_NEW_TOKEN" || gotThoughts != "Thinking step 1" || gotModelLabel != "Helium" {
		t.Fatalf("updates missing fields: token=%q thoughts=%q label=%q", gotToken, gotThoughts, gotModelLabel)
	}
}

type blockingNoopReader struct {
	sent bool
	ctx  context.Context
}

func (r *blockingNoopReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		noop := wrapWebChannelFrame(1, "noop")
		n := copy(p, noop)
		return n, nil
	}
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func TestRunWebChannelTurnProofUnavailableAndWatchdogStall(t *testing.T) {
	sc, _ := transport.NewStealthClient(transport.ClientConfig{
		CustomDoer: &wcStubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-1"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-1"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(&blockingNoopReader{ctx: req.Context()}),
					}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			},
		},
	})

	// 1. Proof bridge returning 502 -> 503 upstream_transient (proof_unavailable), NOT auth error
	badProofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "WAA key invalid", http.StatusBadGateway)
	}))
	defer badProofSrv.Close()

	_, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient: sc,
		ProofClient:   proof.NewClient(badProofSrv.URL),
		CookieHeader:  "SAPISID=test",
		Prompt:        "hi",
	}, nil)
	var ue *transport.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 503 || ue.Code != "proof_unavailable" {
		t.Fatalf("expected 503 proof_unavailable, got %v", err)
	}

	// 2. Watchdog stall when WebChannel sends only noop frames
	goodProofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "p", Salt: "s", Text: "hi"})
	}))
	defer goodProofSrv.Close()

	_, err = runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient:  sc,
		ProofClient:    proof.NewClient(goodProofSrv.URL),
		CookieHeader:   "SAPISID=test",
		NoFrameTimeout: 80 * time.Millisecond,
		Prompt:         "hi",
	}, nil)
	if !errors.As(err, &ue) || ue.StatusCode != 504 || ue.Code != "upstream_stalled" {
		t.Fatalf("expected 504 upstream_stalled, got %v", err)
	}
}

func TestRunWebChannelTurnPostDonePollForContextToken(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "p", Salt: "s", Text: "hi"})
	}))
	defer proofSrv.Close()

	b64 := base64.StdEncoding.EncodeToString
	doneFrame := b64(encodeTestWebChannelPayload("c_poll", "r_poll", "rc_poll", "Answer without token", "", "", "", "56fdd199312815e2", "Helium", 2, false, nil))
	tokFrame := b64(encodeTestWebChannelPayload("c_poll", "r_poll", "", "", "", "Aw_POLLED_TOKEN", "", "", "", 0, false, nil))

	var xmlhttpCalls int
	var mu sync.Mutex
	sc, _ := transport.NewStealthClient(transport.ClientConfig{
		CustomDoer: &wcStubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-POLL"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-POLL"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					mu.Lock()
					xmlhttpCalls++
					call := xmlhttpCalls
					mu.Unlock()
					body := wrapWebChannelFrame(1, doneFrame)
					if call > 1 {
						body = wrapWebChannelFrame(2, tokFrame)
					}
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			},
		},
	})

	var gotToken string
	resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient: sc,
		ProofClient:   proof.NewClient(proofSrv.URL),
		CookieHeader:  "SAPISID=test",
		Prompt:        "hi",
	}, func(u *LineParseResult) error {
		if u.ContextToken != "" {
			gotToken = u.ContextToken
		}
		return nil
	})
	if err != nil {
		t.Fatalf("runWebChannelTurn: %v", err)
	}
	if resp.Body != "Answer without token" || gotToken != "Aw_POLLED_TOKEN" {
		t.Fatalf("resp=%+v gotToken=%q", resp, gotToken)
	}
}

func TestWebChannelHARAlignedAttachmentsGroundingMediaAndAuto(t *testing.T) {
	// 1. Auto model (ThinkingPolicyKnown && empty ThinkingLevels) omits f16 & f81.
	autoModel := &ModelInfo{
		ModelID:             "8c46e95b1a07cecc",
		ModelName:           "gemini-adapts-to-your-needs",
		ModelNumber:         6,
		Capacity:            2,
		ThinkingPolicyKnown: true,
	}
	extHdrs := BuildWebChannelExtHeaders(autoModel, 1, "en", "CFG-UUID", "CLI-UUID", "boq_test", "Asia/Shanghai", time.Unix(1798631873, 0))
	var raw525 string
	for _, kv := range extHdrs {
		if kv[0] == "x-goog-ext-525001261-bin" {
			raw525 = kv[1]
		}
	}
	b525, err := base64.StdEncoding.DecodeString(raw525)
	if err != nil {
		t.Fatalf("decode 525 header: %v", err)
	}
	f525, err := proto.Decode(b525)
	if err != nil {
		t.Fatalf("proto decode 525: %v", err)
	}
	if f15, ok := proto.Get(f525, 15); !ok || f15.Var != 6 {
		t.Fatalf("expected f15=6 for Auto, got %+v ok=%v", f15, ok)
	}
	if _, ok := proto.Get(f525, 16); ok {
		t.Fatal("expected f16 omitted for Auto model without thinking levels")
	}

	// 2. Attachments (image/jpeg -> 1, application/pdf -> 11) in ofs=0 leaves.f1.f4 & ofs=1 m2.f9.f3.f3.
	attFiles := prepareWebChannelAttachments([]UploadedFile{
		{Path: "/contrib_service/ttl_1d/img_abc", Filename: "pic.jpg", MimeType: "image/jpeg"},
		{Path: "/contrib_service/ttl_1d/pdf_xyz", Filename: "doc.pdf", MimeType: "application/pdf"},
	})
	if len(attFiles) != 2 || attFiles[0].UUID == "" || attFiles[1].UUID == "" || attFiles[0].UUID == attFiles[1].UUID {
		t.Fatalf("unexpected prepared attachments: %+v", attFiles)
	}
	f8 := BuildWAAField8(SessionConfigParams{
		Language:     "en",
		ConfigUUID:   "CFG-UUID",
		Proof:        "!proof",
		Salt:         "0123456789abcdef0123456789abcdef",
		ModelNumber:  6,
		OmitThinking: true,
		Files:        attFiles,
	})
	f8Top, _ := proto.Decode(f8)
	f5Sub, _, _ := proto.SubMessage(f8Top, 5)
	leaves, _, _ := proto.SubMessage(f5Sub, 1)
	if _, ok := proto.Get(leaves, 81); ok {
		t.Fatal("expected leaf 81 omitted when OmitThinking=true")
	}
	leaf1, ok, _ := proto.SubMessage(leaves, 1)
	if !ok {
		t.Fatal("missing leaf 1")
	}
	f1f4 := proto.GetAll(leaf1, 4)
	if len(f1f4) != 2 {
		t.Fatalf("expected 2 attachments in ofs=0 leaves.f1.f4, got %d", len(f1f4))
	}
	pBytes := BuildWebChannelPromptWithFiles("describe both", 1, attFiles)
	pTop, _ := proto.Decode(pBytes)
	m2, _, _ := proto.SubMessage(pTop, 2)
	m9, _, _ := proto.SubMessage(m2, 9)
	f9f3 := proto.GetAll(m9, 3)
	if len(f9f3) != 2 {
		t.Fatalf("expected 2 attachments in ofs=1 m2.f9.f3, got %d", len(f9f3))
	}
	for i, want := range []struct {
		path string
		kind uint64
		mime string
		name string
		uid  string
	}{
		{"/contrib_service/ttl_1d/img_abc", 1, "image/jpeg", "pic.jpg", attFiles[0].UUID},
		{"/contrib_service/ttl_1d/pdf_xyz", 11, "application/pdf", "doc.pdf", attFiles[1].UUID},
	} {
		wrap, _ := proto.Decode(f9f3[i].Bytes)
		inner, ok, _ := proto.SubMessage(wrap, 3)
		if !ok {
			t.Fatalf("attachment[%d] missing f3.f3", i)
		}
		meta, ok, _ := proto.SubMessage(inner, 1)
		if !ok {
			t.Fatalf("attachment[%d] missing meta f1", i)
		}
		p, _ := proto.Get(meta, 1)
		k, _ := proto.Get(meta, 2)
		mt, _ := proto.Get(meta, 4)
		uid, _ := proto.Get(meta, 5)
		fn, _ := proto.Get(inner, 2)
		if string(p.Bytes) != want.path || k.Var != want.kind || string(mt.Bytes) != want.mime || string(uid.Bytes) != want.uid || string(fn.Bytes) != want.name {
			t.Fatalf("attachment[%d] mismatch: path=%q kind=%d mime=%q uid=%q fn=%q", i, p.Bytes, k.Var, mt.Bytes, uid.Bytes, fn.Bytes)
		}
	}

	// 3. Parse Web Grounding (f5.f3) + File Citations (f5.f13.f44) + Card fallback (f5.f23).
	var groundFrame proto.Writer
	groundFrame.Message(2, func(m2 *proto.Writer) {
		m2.Uint(1, 5)
		m2.Message(7, func(m7 *proto.Writer) {
			m7.Message(1, func(m1 *proto.Writer) {
				m1.Message(4, func(m4 *proto.Writer) {
					m4.Message(4, func(m44 *proto.Writer) {
						m44.Message(2, func(ids *proto.Writer) {
							ids.String(1, "c_g1")
							ids.String(2, "r_g1")
						})
						m44.String(40, "56fdd199312815e2")
						m44.String(43, "Helium")
						m44.Message(5, func(f5 *proto.Writer) {
							f5.String(1, "rc_g1")
							f5.Message(2, func(b2 *proto.Writer) {
								b2.String(1, "http://googleusercontent.com/card_content/0\nNews summary [cite: 1, 50]")
							})
							f5.Message(3, func(f3 *proto.Writer) {
								f3.Message(2, func(ent *proto.Writer) {
									ent.Message(3, func(src *proto.Writer) {
										src.String(1, "https://www.theguardian.com/world/live/2026#:~:text=strip_me")
										src.String(2, "Live News")
										src.String(4, "News snippet")
									})
								})
							})
							f5.Message(9, func(b9 *proto.Writer) { b9.Uint(1, 2) })
							f5.Message(13, func(f13 *proto.Writer) {
								f13.Message(44, func(c44 *proto.Writer) {
									c44.Message(1, func(mw *proto.Writer) { mw.String(1, "[cite: 1, 50]") })
									c44.Message(2, func(src *proto.Writer) {
										src.Message(2, func(holder *proto.Writer) {
											holder.Message(1, func(meta *proto.Writer) {
												meta.Uint(2, 11)
												meta.String(3, "handbook.pdf")
												meta.String(12, "application/pdf")
											})
										})
									})
								})
							})
							f5.Message(23, func(f23 *proto.Writer) { f23.String(1, "Fallback card text") })
						})
					})
				})
			})
		})
	})
	gu, ok := ParseWebChannelPayload(groundFrame.Bytes())
	if !ok {
		t.Fatal("ParseWebChannelPayload grounding failed")
	}
	if len(gu.GroundingSources) != 3 {
		t.Fatalf("expected 3 grounding sources (1 web + 2 file cite IDs), got %+v", gu.GroundingSources)
	}
	if gu.GroundingSources[0].URL != "https://www.theguardian.com/world/live/2026" || gu.GroundingSources[0].Title != "Live News" || gu.GroundingSources[0].Snippet != "News snippet" {
		t.Fatalf("unexpected web grounding source: %+v", gu.GroundingSources[0])
	}
	if gu.GroundingSources[1].ID != 1 || gu.GroundingSources[1].Title != "handbook.pdf" || gu.GroundingSources[1].MimeType != "application/pdf" || gu.GroundingSources[2].ID != 50 {
		t.Fatalf("unexpected file citation sources: %+v", gu.GroundingSources[1:])
	}
	if gu.CardFallbackText != "Fallback card text" {
		t.Fatalf("expected CardFallbackText, got %q", gu.CardFallbackText)
	}

	// 4. Parse Generated Image (Nano Banana 3, f5.f13.f8, empty text!) + data_analysis_tool mode 24 -> image_generation.
	var imgFrame proto.Writer
	imgFrame.Message(2, func(m2 *proto.Writer) {
		m2.Uint(1, 7)
		m2.Message(7, func(m7 *proto.Writer) {
			m7.Message(1, func(m1 *proto.Writer) {
				m1.Message(4, func(m4 *proto.Writer) {
					m4.Message(4, func(m44 *proto.Writer) {
						m44.Message(2, func(ids *proto.Writer) {
							ids.String(1, "c_img1")
							ids.String(2, "r_img1")
						})
						m44.String(40, "56fdd199312815e2")
						m44.String(43, "Nano Banana 3")
						m44.Message(7, func(act *proto.Writer) {
							act.String(1, "Creating your image with Nano Banana 3")
							act.Message(2, func(t2 *proto.Writer) {
								t2.String(1, "data_analysis_tool")
								t2.Message(4, func(t4 *proto.Writer) {
									t4.Message(2, func(t42 *proto.Writer) {
										t42.Message(8, func(t428 *proto.Writer) { t428.Uint(1, 24) })
									})
								})
							})
						})
						m44.Message(5, func(f5 *proto.Writer) {
							f5.String(1, "rc_img1")
							f5.Message(9, func(b9 *proto.Writer) { b9.Uint(1, 2) })
							f5.Message(13, func(f13 *proto.Writer) {
								f13.Message(8, func(f8 *proto.Writer) {
									f8.Message(1, func(it *proto.Writer) {
										it.Message(1, func(s1 *proto.Writer) {
											s1.Message(4, func(im *proto.Writer) {
												im.Uint(2, 1)
												im.String(3, "watermarked_img_123.jpg")
												im.String(4, "https://lh3.googleusercontent.com/gg-dl/TEST_IMG_URL=s512")
												im.String(12, "image/jpeg")
												im.Message(16, func(dim *proto.Writer) {
													dim.Uint(1, 1152)
													dim.Uint(2, 864)
												})
											})
										})
									})
								})
							})
						})
					})
				})
			})
		})
	})
	iu, ok := ParseWebChannelPayload(imgFrame.Bytes())
	if !ok {
		t.Fatal("ParseWebChannelPayload image failed")
	}
	if !iu.MediaToolActive || iu.Action == nil || iu.Action.ToolID != "image_generation" {
		t.Fatalf("expected MediaToolActive & ToolID=image_generation, got active=%v action=%+v", iu.MediaToolActive, iu.Action)
	}
	if iu.AnsweredModelID != "" || iu.AnsweredModelLabel != "" {
		t.Fatalf("expected AnsweredModel cleared for media tool, got id=%q label=%q", iu.AnsweredModelID, iu.AnsweredModelLabel)
	}
	if len(iu.GeneratedImages) != 1 || iu.GeneratedImages[0].URL != "https://lh3.googleusercontent.com/gg-dl/TEST_IMG_URL=s0-d" || iu.GeneratedImages[0].Width != 1152 || iu.GeneratedImages[0].Height != 864 || iu.GeneratedImages[0].Title != "watermarked_img_123.jpg" {
		t.Fatalf("unexpected GeneratedImages: %+v", iu.GeneratedImages)
	}

	// 5. Parse Generated Video (f5.f13.f60) with safe URL validation.
	var vidFrame proto.Writer
	vidFrame.Message(2, func(m2 *proto.Writer) {
		m2.Uint(1, 9)
		m2.Message(7, func(m7 *proto.Writer) {
			m7.Message(1, func(m1 *proto.Writer) {
				m1.Message(4, func(m4 *proto.Writer) {
					m4.Message(4, func(m44 *proto.Writer) {
						m44.Message(2, func(ids *proto.Writer) {
							ids.String(1, "c_vid1")
							ids.String(2, "r_vid1")
						})
						m44.Message(5, func(f5 *proto.Writer) {
							f5.String(1, "rc_vid1")
							f5.Message(2, func(b2 *proto.Writer) {
								b2.String(1, "你的视频已准备就绪！\n\nhttp://googleusercontent.com/generated_video_content/12345")
							})
							f5.Message(9, func(b9 *proto.Writer) { b9.Uint(1, 2) })
							f5.Message(13, func(f13 *proto.Writer) {
								f13.Message(60, func(f60 *proto.Writer) {
									f60.Message(1, func(a *proto.Writer) {
										a.Message(1, func(b *proto.Writer) {
											b.Message(1, func(c *proto.Writer) {
												c.Message(1, func(v *proto.Writer) {
													v.Uint(2, 2)
													v.String(3, "video.mp4")
													v.Message(8, func(urls *proto.Writer) {
														urls.String(1, "https://lh3.googleusercontent.com/gg-dl/THUMB_ID")
														urls.String(2, "https://contribution.usercontent.google.com/download?c=abc&filename=video.mp4")
														urls.String(3, "https://contribution.usercontent.google.com/download?c=abc&filename=video.mp4")
													})
													v.String(12, "video/mp4")
												})
											})
										})
									})
								})
							})
						})
					})
				})
			})
		})
	})
	vu, ok := ParseWebChannelPayload(vidFrame.Bytes())
	if !ok {
		t.Fatal("ParseWebChannelPayload video failed")
	}
	if !vu.MediaToolActive || len(vu.GeneratedVideos) != 1 {
		t.Fatalf("expected 1 GeneratedVideo, got active=%v videos=%+v", vu.MediaToolActive, vu.GeneratedVideos)
	}
	v := vu.GeneratedVideos[0]
	if v.URL != "https://contribution.usercontent.google.com/download?c=abc&filename=video.mp4" || v.ThumbnailURL != "https://lh3.googleusercontent.com/gg-dl/THUMB_ID=s1024" || v.Title != "video.mp4" || v.MimeType != "video/mp4" {
		t.Fatalf("unexpected GeneratedVideo: %+v", v)
	}

	// 6. runWebChannelTurn on empty-text image-only turn succeeds (Empty=false) and sends Ack.
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "!p", Salt: "0123456789abcdef0123456789abcdef", Text: "draw"})
	}))
	defer proofSrv.Close()
	b64 := base64.StdEncoding.EncodeToString
	var sawImgAck bool
	sc, _ := transport.NewStealthClient(transport.ClientConfig{
		CustomDoer: &wcStubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				var raw []byte
				if req.Body != nil {
					raw, _ = io.ReadAll(req.Body)
				}
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-IMG"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-IMG"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					tokFrame := encodeTestWebChannelPayload("c_img1", "r_img1", "", "", "", "Aw_IMG_TOK", "", "", "", 0, false, nil)
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(1, b64(imgFrame.Bytes())) + wrapWebChannelFrame(2, b64(tokFrame)))),
					}, nil
				case strings.Contains(string(raw), "ofs=2"):
					sawImgAck = true
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			},
		},
	})
	var gotImgs []GeneratedImage
	respImg, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient: sc,
		ProofClient:   proof.NewClient(proofSrv.URL),
		CookieHeader:  "SAPISID=test",
		Prompt:        "draw a pig",
	}, func(u *LineParseResult) error {
		for _, fr := range u.Frames {
			gotImgs = append(gotImgs, fr.GeneratedImages...)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("runWebChannelTurn image-only failed: %v", err)
	}
	if respImg.Empty || !sawImgAck || len(gotImgs) != 1 {
		t.Fatalf("expected non-empty image turn with ack, got resp=%+v ack=%v imgs=%+v", respImg, sawImgAck, gotImgs)
	}
}

func TestParseWebChannelSearchToolSourcesF38(t *testing.T) {
	// Build a WebChannel frame whose f5.f3 is empty, while f5.f38.f2.f8 carries
	// "Searched the web" source cards (including a favicon URL that must be skipped).
	var pb proto.Writer
	pb.Message(2, func(m2 *proto.Writer) {
		m2.Uint(1, 1)
		m2.Message(7, func(m7 *proto.Writer) {
			m7.Message(1, func(m1 *proto.Writer) {
				m1.Message(4, func(m4 *proto.Writer) {
					m4.Message(4, func(m44 *proto.Writer) {
						m44.Message(2, func(ids *proto.Writer) {
							ids.String(1, "c_f38")
							ids.String(2, "r_f38")
						})
						m44.Message(5, func(f5 *proto.Writer) {
							f5.String(1, "rc_f38")
							f5.Message(2, func(b2 *proto.Writer) {
								b2.String(1, "今日科技新闻摘要")
							})
							f5.Message(9, func(b9 *proto.Writer) {
								b9.Uint(1, 2)
							})
							f5.Message(38, func(f38 *proto.Writer) {
								f38.Message(1, func(t1 *proto.Writer) {
									t1.String(1, "Checking news")
								})
								f38.Message(2, func(card *proto.Writer) {
									card.String(2, "Searched the web")
									card.String(3, "Google Search")
									card.Message(8, func(s *proto.Writer) {
										s.String(1, "https://t1.gstatic.com/faviconV2?url=https://news.cn/")
										s.String(2, "https://www.news.cn/tech/1.html#:~:text=hello")
										s.String(3, "新华社评出2026年国际十大新闻")
									})
									card.Message(8, func(s *proto.Writer) {
										s.String(1, "https://t1.gstatic.com/faviconV2?url=https://ithome.com/")
										s.String(2, "https://www.ithome.com/1/047/302.htm")
										s.String(3, "IT之家科技快讯")
									})
									card.Message(8, func(s *proto.Writer) {
										// Static icon URL must be ignored
										s.String(2, "https://t3.gstatic.com/faviconV2?url=https://example.com/")
										s.String(3, "Favicon")
									})
								})
							})
						})
					})
				})
			})
		})
	})

	u, ok := ParseWebChannelPayload(pb.Bytes())
	if !ok {
		t.Fatal("ParseWebChannelPayload returned ok=false")
	}
	if u.Thoughts != "Checking news" {
		t.Fatalf("Thoughts = %q, want Checking news", u.Thoughts)
	}
	if len(u.GroundingSources) != 2 {
		t.Fatalf("expected 2 grounding sources from f5.f38.f2.f8, got %+v", u.GroundingSources)
	}
	if u.GroundingSources[0].URL != "https://www.news.cn/tech/1.html" || u.GroundingSources[0].Title != "新华社评出2026年国际十大新闻" {
		t.Fatalf("unexpected source[0]: %+v", u.GroundingSources[0])
	}
	if u.GroundingSources[1].URL != "https://www.ithome.com/1/047/302.htm" || u.GroundingSources[1].Title != "IT之家科技快讯" {
		t.Fatalf("unexpected source[1]: %+v", u.GroundingSources[1])
	}
}

func TestRunWebChannelTurnReopensBackwardGETOnMidTurnEOF(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{
			Proof: "!reopen-proof",
			Salt:  "00112233445566778899aabbccddeeff",
			Text:  "long search turn",
		})
	}))
	defer proofSrv.Close()

	b64 := base64.StdEncoding.EncodeToString
	thinkSearch := b64(encodeTestWebChannelPayload("c_long", "r_long", "rc_long", "", "Searching multiple sources", "", "", "56fdd199312815e2", "Helium High", 1, false, &ActionStatus{
		ToolID:         "google",
		ToolTitle:      "Google Search",
		StatusTemplate: "Searching the web",
	}))
	partial1 := b64(encodeTestWebChannelPayload("c_long", "r_long", "rc_long", "前半段正文", "Searching multiple sources", "", "", "56fdd199312815e2", "Helium High", 1, false, nil))
	partial2 := b64(encodeTestWebChannelPayload("c_long", "r_long", "rc_long", "前半段正文，继续补充", "Searching multiple sources", "", "", "56fdd199312815e2", "Helium High", 1, false, nil))
	finalDone := b64(encodeTestWebChannelPayload("c_long", "r_long", "rc_long", "前半段正文，继续补充，完整收尾！", "Searching multiple sources", "", "", "56fdd199312815e2", "Helium High", 2, false, nil))
	tokFrame := b64(encodeTestWebChannelPayload("c_long", "r_long", "", "", "", "Aw_REOPEN_TOK", "", "", "", 0, false, nil))

	var (
		mu           sync.Mutex
		seenAIDs     []string
		sawAck       bool
		sawTerminate bool
	)
	sc, err := transport.NewStealthClient(transport.ClientConfig{
		CustomDoer: &wcStubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				var rawBody []byte
				if req.Body != nil {
					rawBody, _ = io.ReadAll(req.Body)
				}
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-REOPEN"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-REOPEN"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					aid := q.Get("AID")
					mu.Lock()
					seenAIDs = append(seenAIDs, aid)
					call := len(seenAIDs)
					mu.Unlock()
					var body string
					switch call {
					case 1:
						// First ~45s backward GET closes cleanly mid-answer without Done or IgA=.
						body = wrapWebChannelFrame(1, "noop") +
							wrapWebChannelFrame(2, "CgA=") +
							wrapWebChannelFrame(3, thinkSearch) +
							wrapWebChannelFrame(4, partial1)
					case 2:
						// Second backward GET rotates again mid-answer.
						body = wrapWebChannelFrame(5, partial2)
					case 3:
						// Third backward GET completes the answer and closes the channel.
						body = wrapWebChannelFrame(6, finalDone) +
							wrapWebChannelFrame(7, tokFrame) +
							wrapWebChannelFrame(8, "IgA=")
					default:
						t.Errorf("unexpected extra xmlhttp GET #%d (AID=%s)", call, aid)
					}
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				case q.Get("TYPE") == "terminate":
					mu.Lock()
					sawTerminate = true
					mu.Unlock()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				case strings.Contains(string(rawBody), "ofs=2"):
					mu.Lock()
					sawAck = true
					mu.Unlock()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var (
		gotDone  bool
		gotToken string
		deltas   []string
	)
	resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient: sc,
		ProofClient:   proof.NewClient(proofSrv.URL),
		CookieHeader:  "SAPISID=test",
		Model:         &ModelInfo{ModelID: "56fdd199312815e2", ModelNumber: 1, Capacity: 2},
		Prompt:        "long search turn",
	}, func(u *LineParseResult) error {
		if u.ContextToken != "" {
			gotToken = u.ContextToken
		}
		for _, fr := range u.Frames {
			if fr.Text != "" {
				deltas = append(deltas, fr.Text)
			}
			if fr.Done {
				gotDone = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("runWebChannelTurn failed across backward GET rotation: %v", err)
	}
	if !gotDone || gotToken != "Aw_REOPEN_TOK" || resp.Body != "前半段正文，继续补充，完整收尾！" {
		t.Fatalf("unexpected completion state: done=%v token=%q resp=%+v deltas=%v", gotDone, gotToken, resp, deltas)
	}
	if !sawAck || !sawTerminate {
		t.Fatalf("expected ack and terminate, got ack=%v term=%v", sawAck, sawTerminate)
	}
	mu.Lock()
	gotAIDs := append([]string(nil), seenAIDs...)
	mu.Unlock()
	if strings.Join(gotAIDs, ",") != "0,4,5" {
		t.Fatalf("xmlhttp AID sequence = %v, want [0 4 5]", gotAIDs)
	}
}

func TestRunWebChannelTurnStopsReopenOnChannelCloseOrEmptyEOF(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "!p", Salt: "00112233445566778899aabbccddeeff", Text: "hi"})
	}))
	defer proofSrv.Close()

	b64 := base64.StdEncoding.EncodeToString
	partial := b64(encodeTestWebChannelPayload("c_end", "r_end", "rc_end", "partial", "", "", "", "56fdd199312815e2", "Helium", 1, false, nil))
	doneNoTok := b64(encodeTestWebChannelPayload("c_end", "r_end", "rc_end", "done no tok", "", "", "", "56fdd199312815e2", "Helium", 2, false, nil))

	t.Run("IgA_sentinel_stops_reopen", func(t *testing.T) {
		var calls int
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{"X-Http-Session-Id": []string{"G1"}}, Body: io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "S1")))}, nil
				case q.Get("TYPE") == "xmlhttp":
					calls++
					body := wrapWebChannelFrame(1, partial) + wrapWebChannelFrame(2, "IgA=")
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})
		resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc, ProofClient: proof.NewClient(proofSrv.URL), CookieHeader: "SAPISID=test", Prompt: "hi",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if calls != 1 || resp.Body != "partial" {
			t.Fatalf("expected 1 xmlhttp call after IgA=, got calls=%d resp=%+v", calls, resp)
		}
	})

	t.Run("stop_control_frame_stops_reopen", func(t *testing.T) {
		var calls int
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{"X-Http-Session-Id": []string{"G2"}}, Body: io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "S2")))}, nil
				case q.Get("TYPE") == "xmlhttp":
					calls++
					body := wrapWebChannelFrame(1, partial) + wrapWebChannelFrame(2, "stop")
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})
		_, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc, ProofClient: proof.NewClient(proofSrv.URL), CookieHeader: "SAPISID=test", Prompt: "hi",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if calls != 1 {
			t.Fatalf("expected 1 xmlhttp call after stop, got %d", calls)
		}
	})

	t.Run("repeated_empty_EOFs_bounded", func(t *testing.T) {
		var calls int
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{"X-Http-Session-Id": []string{"G3"}}, Body: io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "S3")))}, nil
				case q.Get("TYPE") == "xmlhttp":
					calls++
					body := ""
					if calls == 1 {
						body = wrapWebChannelFrame(1, partial)
					}
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})
		_, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc, ProofClient: proof.NewClient(proofSrv.URL), CookieHeader: "SAPISID=test", Prompt: "hi",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		// 1 initial partial GET + webChannelMaxEmptyEOFs (2) empty follow-ups, then stops cleanly.
		if calls != 1+webChannelMaxEmptyEOFs {
			t.Fatalf("expected %d xmlhttp calls, got %d", 1+webChannelMaxEmptyEOFs, calls)
		}
	})

	t.Run("done_with_IgA_skips_grace_and_extra_polls", func(t *testing.T) {
		var calls int
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{"X-Http-Session-Id": []string{"G4"}}, Body: io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "S4")))}, nil
				case q.Get("TYPE") == "xmlhttp":
					calls++
					body := wrapWebChannelFrame(1, doneNoTok) + wrapWebChannelFrame(2, "IgA=")
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})
		start := time.Now()
		resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc, ProofClient: proof.NewClient(proofSrv.URL), CookieHeader: "SAPISID=test", Prompt: "hi",
		}, nil)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if calls != 1 || resp.Body != "done no tok" || elapsed > time.Second {
			t.Fatalf("expected fast 1-call completion on done+IgA=, got calls=%d elapsed=%v resp=%+v", calls, elapsed, resp)
		}
	})
}

func TestWebChannelHandshakeWatchdogAndTrace(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/proof" {
			_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "!p_ack", Salt: "0123456789abcdef0123456789abcdef", Text: "hi"})
			return
		}
		http.NotFound(w, r)
	}))
	defer proofSrv.Close()

	t.Run("ofs1_waits_for_CgA_and_sends_AID2", func(t *testing.T) {
		finalDone := base64.StdEncoding.EncodeToString(encodeTestWebChannelPayload("c_ack", "r_ack", "rc_ack", "ack worked", "", "Aw_ACK_TOK", "56fdd199312815e2", "Helium", "", 2, true, nil))
		var (
			mu          sync.Mutex
			ofs1AID     string
			ofs1At      time.Time
			cgAckSentAt time.Time
		)
		pr, pw := io.Pipe()
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				var rawBody []byte
				if req.Body != nil {
					rawBody, _ = io.ReadAll(req.Body)
				}
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{"X-Http-Session-Id": []string{"GACK"}}, Body: io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SACK")))}, nil
				case q.Get("TYPE") == "xmlhttp":
					go func() {
						time.Sleep(120 * time.Millisecond)
						mu.Lock()
						cgAckSentAt = time.Now()
						mu.Unlock()
						_, _ = pw.Write([]byte(wrapWebChannelFrame(1, "noop") + wrapWebChannelFrame(2, "CgA=")))
					}()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: pr}, nil
				case strings.Contains(string(rawBody), "ofs=1"):
					mu.Lock()
					ofs1AID = q.Get("AID")
					ofs1At = time.Now()
					mu.Unlock()
					go func() {
						_, _ = pw.Write([]byte(wrapWebChannelFrame(3, finalDone) + wrapWebChannelFrame(4, "IgA=")))
						_ = pw.Close()
					}()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})

		resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc,
			ProofClient:   proof.NewClient(proofSrv.URL),
			CookieHeader:  "SAPISID=test",
			Metadata:      []any{"c_prev", "r_prev", "", nil, nil, nil, nil, nil, nil, "Aw_PREV_TOK"},
			Turn:          36,
			Prompt:        "hi",
		}, nil)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resp.Body != "ack worked" {
			t.Fatalf("unexpected body: %q", resp.Body)
		}
		mu.Lock()
		defer mu.Unlock()
		if ofs1AID != "2" {
			t.Fatalf("expected ofs=1 to send AID=2 after CgA= ACK, got AID=%q", ofs1AID)
		}
		if ofs1At.Before(cgAckSentAt) {
			t.Fatalf("ofs=1 sent before CgA= ACK arrived (ofs1=%v ack=%v)", ofs1At, cgAckSentAt)
		}
	})

	t.Run("cid_and_rid_echo_do_not_reset_watchdog", func(t *testing.T) {
		origAck := webChannelConfigAckWait
		webChannelConfigAckWait = 50 * time.Millisecond
		t.Cleanup(func() { webChannelConfigAckWait = origAck })

		cidOnly := base64.StdEncoding.EncodeToString(encodeTestWebChannelPayload("c_echo", "", "", "", "", "", "", "", "", 0, false, nil))
		ridOnly := base64.StdEncoding.EncodeToString(encodeTestWebChannelPayload("c_echo", "r_echo", "", "", "", "", "", "", "", 0, false, nil))
		pr, pw := io.Pipe()

		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{"X-Http-Session-Id": []string{"GECHO"}}, Body: io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SECHO")))}, nil
				case q.Get("TYPE") == "xmlhttp":
					go func() {
						_, _ = pw.Write([]byte(wrapWebChannelFrame(1, "noop") + wrapWebChannelFrame(2, "CgA=")))
						// Keep sending CID/RID-only echoes every 60ms; if they mistakenly
						// reset the 180ms watchdog, the stream would hang past 500ms!
						ticker := time.NewTicker(60 * time.Millisecond)
						defer ticker.Stop()
						aid := int64(3)
						for {
							select {
							case <-req.Context().Done():
								_ = pw.Close()
								return
							case <-ticker.C:
								if aid%2 == 1 {
									_, _ = pw.Write([]byte(wrapWebChannelFrame(aid, cidOnly)))
								} else {
									_, _ = pw.Write([]byte(wrapWebChannelFrame(aid, ridOnly)))
								}
								aid++
							}
						}
					}()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: pr}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})

		start := time.Now()
		_, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient:  sc,
			ProofClient:    proof.NewClient(proofSrv.URL),
			CookieHeader:   "SAPISID=test",
			NoFrameTimeout: 180 * time.Millisecond,
			Prompt:         "hi",
		}, nil)
		elapsed := time.Since(start)
		var ue *transport.UpstreamError
		if !errors.As(err, &ue) || ue.Code != "upstream_stalled" {
			t.Fatalf("expected upstream_stalled, got %v", err)
		}
		if elapsed > 600*time.Millisecond {
			t.Fatalf("CID/RID echo frames must not reset watchdog, elapsed=%v", elapsed)
		}
	})

	t.Run("trace_records_unparsed_proto_tags_without_leaking_payload", func(t *testing.T) {
		var w proto.Writer
		w.String(3, "SECRET_USER_TEXT_MUST_NOT_APPEAR")
		w.Uint(5, 1013)
		tr := newWCFrameTrace(time.Now())
		tr.addUnparsed(7, "unparsed", w.Bytes())
		s := tr.summary()
		if tr.unparsedCount() != 1 || !strings.Contains(s, "unparsed@7") || !strings.Contains(s, "tags=3:2,5:0") {
			t.Fatalf("unexpected unparsed trace summary: %q", s)
		}
		if strings.Contains(s, "SECRET_USER_TEXT") {
			t.Fatalf("trace leaked payload text: %q", s)
		}
	})
}

func TestWebChannelContextTokenAndCIDOnlyContinuation(t *testing.T) {
	t.Run("field72_encodes_cid_without_context_token", func(t *testing.T) {
		f8 := BuildWAAField8(SessionConfigParams{
			Language:   "zh-CN",
			ConfigUUID: "CFG-CID-ONLY",
			Proof:      "!proof",
			Salt:       "0123456789abcdef0123456789abcdef",
			CID:        "c_keep_me",
			Turn:       4,
		})
		top, err := proto.Decode(f8)
		if err != nil {
			t.Fatal(err)
		}
		f5, ok, err := proto.SubMessage(top, 5)
		if err != nil || !ok {
			t.Fatalf("missing f5: ok=%v err=%v", ok, err)
		}
		leaves, ok, err := proto.SubMessage(f5, 1)
		if err != nil || !ok {
			t.Fatalf("missing leaves: ok=%v err=%v", ok, err)
		}
		f72, ok, err := proto.SubMessage(leaves, 72)
		if err != nil || !ok {
			t.Fatalf("expected leaf 72 to be encoded even without ContextToken")
		}
		if c1, ok := proto.Get(f72, 1); !ok || string(c1.Bytes) != "c_keep_me" {
			t.Fatalf("leaf 72.1 = %q (ok=%v), want c_keep_me", c1.Bytes, ok)
		}
		if c8, ok := proto.Get(f72, 8); ok {
			t.Fatalf("expected leaf 72.8 omitted when ContextToken empty, got %q", c8.Bytes)
		}
	})

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "p", Salt: "s", Text: "hi"})
	}))
	defer proofSrv.Close()

	b64 := base64.StdEncoding.EncodeToString

	t.Run("delayed_post_done_token_captured_on_live_stream_without_eof", func(t *testing.T) {
		origGrace := webChannelPostDoneGrace
		webChannelPostDoneGrace = 2 * time.Second
		defer func() { webChannelPostDoneGrace = origGrace }()

		doneFrame := b64(encodeTestWebChannelPayload("c_vid", "r_vid", "rc_vid", "video ok", "", "", "e6fa609c3fa255c0", "Neon Medium", "", 2, false, nil))
		tokFrame := b64(encodeTestWebChannelPayload("c_vid", "r_vid", "", "", "", "Aw_DELAYED_VIDEO_TOK", "", "", "", 0, false, nil))

		var xmlhttpCalls atomic.Int32
		pr, pw := io.Pipe()
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"G-VID"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "S-VID"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					xmlhttpCalls.Add(1)
					go func() {
						_, _ = pw.Write([]byte(wrapWebChannelFrame(1, "CgA=")))
						_, _ = pw.Write([]byte(wrapWebChannelFrame(2, doneFrame)))
						// Simulate video commit delay before m44.f26 arrives on the same
						// open long-poll stream (no HTTP EOF before ofs=2).
						time.Sleep(220 * time.Millisecond)
						_, _ = pw.Write([]byte(wrapWebChannelFrame(3, tokFrame)))
						// Keep pipe open until client closes body (matching real Google).
						<-req.Context().Done()
						_ = pw.Close()
					}()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: pr}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})

		var gotToken string
		start := time.Now()
		resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc,
			ProofClient:   proof.NewClient(proofSrv.URL),
			CookieHeader:  "SAPISID=test",
			Prompt:        "hi",
		}, func(u *LineParseResult) error {
			if u.ContextToken != "" {
				gotToken = u.ContextToken
			}
			return nil
		})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("runWebChannelTurn: %v", err)
		}
		if resp.Body != "video ok" || gotToken != "Aw_DELAYED_VIDEO_TOK" {
			t.Fatalf("resp=%+v gotToken=%q", resp, gotToken)
		}
		if xmlhttpCalls.Load() != 1 {
			t.Fatalf("expected 1 streaming GET without post-done Poll reconnect, got %d", xmlhttpCalls.Load())
		}
		if elapsed > 1200*time.Millisecond {
			t.Fatalf("expected immediate return once delayed token arrived, elapsed=%v", elapsed)
		}
	})

	t.Run("temporary_turn_does_not_wait_for_post_done_token", func(t *testing.T) {
		origGrace := webChannelPostDoneGrace
		webChannelPostDoneGrace = 3 * time.Second
		defer func() { webChannelPostDoneGrace = origGrace }()

		doneFrame := b64(encodeTestWebChannelPayload("c_tmp", "r_tmp", "rc_tmp", "temp ok", "", "", "e6fa609c3fa255c0", "Neon Medium", "", 2, false, nil))
		pr, pw := io.Pipe()
		sc, _ := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"G-TMP"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "S-TMP"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					go func() {
						_, _ = pw.Write([]byte(wrapWebChannelFrame(1, "CgA=")))
						_, _ = pw.Write([]byte(wrapWebChannelFrame(2, doneFrame)))
						<-req.Context().Done()
						_ = pw.Close()
					}()
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: pr}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			}},
		})

		start := time.Now()
		resp, err := runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc,
			ProofClient:   proof.NewClient(proofSrv.URL),
			CookieHeader:  "SAPISID=test",
			Temporary:     true,
			Prompt:        "hi",
		}, nil)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("runWebChannelTurn: %v", err)
		}
		if resp.Body != "temp ok" || elapsed > time.Second {
			t.Fatalf("expected temporary turn to finish immediately on done, elapsed=%v resp=%+v", elapsed, resp)
		}
	})
}
