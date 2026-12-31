package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/config"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/cookies"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proof"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

type transportMockUpstream struct {
	mockUpstream
	mu          sync.Mutex
	transport   string
	waaProofURL string
	cookieOwner string
	setCalls    int
}

func (m *transportMockUpstream) SetTransportOptions(transportMode, waaProofURL, cookieOwner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setCalls++
	if strings.EqualFold(strings.TrimSpace(transportMode), "webchannel") {
		m.transport = "webchannel"
	} else {
		m.transport = "streamgenerate"
	}
	m.waaProofURL = strings.TrimRight(strings.TrimSpace(waaProofURL), "/")
	switch strings.ToLower(strings.TrimSpace(cookieOwner)) {
	case "external", "gsb":
		m.cookieOwner = strings.ToLower(strings.TrimSpace(cookieOwner))
	default:
		m.cookieOwner = "auto"
	}
}

func (m *transportMockUpstream) TransportMode() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.transport == "webchannel" {
		return "webchannel"
	}
	return "streamgenerate"
}

func (m *transportMockUpstream) WaaProofURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.waaProofURL
}

func (m *transportMockUpstream) CookieOwner() string {
	if m.ExternalCookieOwner() {
		return "external"
	}
	return "gsb"
}

func (m *transportMockUpstream) ExternalCookieOwner() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.cookieOwner {
	case "external":
		return true
	case "gsb":
		return false
	default:
		return m.waaProofURL != ""
	}
}

type stubServerDoer struct {
	fn func(req *fhttp.Request) (*fhttp.Response, error)
}

func (d *stubServerDoer) Do(req *fhttp.Request) (*fhttp.Response, error) {
	return d.fn(req)
}

func (d *stubServerDoer) CloseIdleConnections() {}

func newWebChannelTestHarness(t *testing.T, transportMode, waaProofURL, cookieOwner string) (*Server, *AccountState, *transportMockUpstream) {
	t.Helper()
	cfg := config.Load()
	cfg.HomeDir = t.TempDir()
	cfg.AccountsDir = filepath.Join(cfg.HomeDir, "accounts")
	cfg.APIKey = "public"
	cfg.WebUI = true
	cfg.Transport = transportMode
	cfg.WaaProofURL = waaProofURL
	cfg.CookieOwner = cookieOwner
	cfg.MaxPromptChars = 850000
	cfg.MaxOldToolChars = 32000

	srv := New(cfg)
	t.Cleanup(func() {
		srv.FlushSessionCacheNow()
		if srv.Pool != nil {
			srv.Pool.Reset()
		}
	})
	mock := &transportMockUpstream{
		transport:   transportMode,
		waaProofURL: waaProofURL,
		cookieOwner: cookieOwner,
	}
	acct := &AccountState{
		ID:          "wc1",
		Email:       "wc1@example.com",
		Transport:   transportMode,
		WaaProofURL: waaProofURL,
		CookieOwner: mock.CookieOwner(),
		Models: []gemini.ModelInfo{
			{
				ModelName:           "gemini-4-hydrogen",
				ModelID:             "56fdd199312815e2",
				DisplayName:         "Everyday help",
				Description:         "4 Hydrogen",
				Aliases:             []string{"gemini-helium", "gemini-hydrogen"},
				Capacity:            2,
				ModelNumber:         1,
				ThinkingLevels:      []string{"low", "medium", "high"},
				ThinkingPolicyKnown: true,
			},
			{
				ModelName:           "gemini-4-neon",
				ModelID:             "e6fa609c3fa255c0",
				AltModelIDs:         []string{"95a4c0abcba24364"},
				DisplayName:         "Deeper analysis",
				Description:         "4 Neon",
				Aliases:             []string{"gemini-neon"},
				Capacity:            2,
				ModelNumber:         3,
				ThinkingLevels:      []string{"low", "medium", "high"},
				ThinkingPolicyKnown: true,
			},
		},
		Capacity: 2,
		ModelsAt: time.Now(),
		Client:   mock,
	}
	srv.SetAccounts([]*AccountState{acct})
	return srv, acct, mock
}

func doJSONRequest(t *testing.T, srv *Server, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rBody = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:20133"+path, rBody)
	req.RemoteAddr = "127.0.0.1:54321"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func wrapWCFrame(aid int, payloads ...string) string {
	b, _ := json.Marshal([]any{[]any{aid, payloads}})
	s := string(b)
	return strconv.Itoa(len(s)) + "\n" + s
}

func encodeWCTestPayload(cid, rid, rcid, text, thoughts, ctxTok, actStatus, ansID, ansLabel string, done bool) []byte {
	var m44 proto.Writer
	m44.Message(2, func(w *proto.Writer) {
		if cid != "" {
			w.String(1, cid)
		}
		if rid != "" {
			w.String(2, rid)
		}
	})
	var status uint64 = 1
	if done {
		status = 2
	}
	if rcid != "" || text != "" || thoughts != "" || done {
		m44.Message(5, func(f5 *proto.Writer) {
			if rcid != "" {
				f5.String(1, rcid)
			}
			if text != "" {
				f5.Message(2, func(b2 *proto.Writer) {
					b2.String(1, text)
				})
			}
			f5.Message(9, func(b9 *proto.Writer) {
				b9.Uint(1, status)
			})
			if thoughts != "" {
				f5.Message(38, func(f38 *proto.Writer) {
					f38.Message(1, func(t1 *proto.Writer) {
						t1.String(1, thoughts)
					})
				})
			}
		})
	}
	if actStatus != "" {
		m44.Message(7, func(f7 *proto.Writer) {
			f7.String(1, actStatus)
			f7.Message(6, func(f6 *proto.Writer) {
				f6.String(1, actStatus)
			})
		})
	}
	if ctxTok != "" {
		m44.String(26, ctxTok)
	}
	if ansID != "" {
		m44.String(40, ansID)
	}
	if ansLabel != "" {
		m44.String(43, ansLabel)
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

func TestWebChannelChatCompletions_JSON_SSE_EarlySSE_Tools_MultiTurn(t *testing.T) {
	srv, _, mock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	var seenTurn []int
	var seenMeta []string
	turnCount := 0

	mock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		turnCount++
		seenTurn = append(seenTurn, opts.Turn)
		if len(opts.Metadata) > 0 {
			cid, _ := opts.Metadata[0].(string)
			tok, _ := opts.Metadata[9].(string)
			seenMeta = append(seenMeta, cid+"|"+tok)
		} else {
			seenMeta = append(seenMeta, "")
		}

		// Tool call turn when tools are provided in prompt.
		if strings.Contains(promptText, "get_weather") {
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c_tool",
				RID:             "r_tool",
				AnsweredModelID: "56fdd199312815e2",
				Frames: []gemini.Frame{
					{
						RCID:               "rc_tool",
						Thoughts:           "Checking weather tool.",
						Text:               "```json\n{\"tool_calls\":[{\"name\":\"get_weather\",\"arguments\":{\"city\":\"Tokyo\"}}]}\n```",
						Done:               true,
						AnsweredModelID:    "56fdd199312815e2",
						AnsweredModelLabel: "Helium",
					},
				},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_tool", RID: "r_tool"}, nil
		}

		_ = onFrame(&gemini.LineParseResult{
			CID:                "c_wc",
			RID:                fmt.Sprintf("r_%d", turnCount),
			ContextToken:       fmt.Sprintf("ctx_%d", turnCount),
			AnsweredModelID:    "56fdd199312815e2",
			AnsweredModelLabel: "Helium",
			Action:             &gemini.ActionStatus{ToolID: "web_search", ToolTitle: "Google Search", StatusTemplate: "Searching {{tool}}"},
			Frames: []gemini.Frame{
				{
					RCID:               fmt.Sprintf("rc_%d", turnCount),
					Thoughts:           "Thinking step 1",
					Text:               "Hello ",
					Done:               false,
					AnsweredModelID:    "56fdd199312815e2",
					AnsweredModelLabel: "Helium",
				},
			},
		})
		_ = onFrame(&gemini.LineParseResult{
			CID:                "c_wc",
			RID:                fmt.Sprintf("r_%d", turnCount),
			ContextToken:       fmt.Sprintf("ctx_%d", turnCount),
			AnsweredModelID:    "56fdd199312815e2",
			AnsweredModelLabel: "Helium",
			Frames: []gemini.Frame{
				{
					RCID:               fmt.Sprintf("rc_%d", turnCount),
					Thoughts:           "Thinking step 1",
					Text:               fmt.Sprintf("Hello world turn %d!", turnCount),
					Done:               true,
					AnsweredModelID:    "56fdd199312815e2",
					AnsweredModelLabel: "Helium",
				},
			},
		})
		return &gemini.StreamResponse{Status: 200, CID: "c_wc", RID: fmt.Sprintf("r_%d", turnCount)}, nil
	}

	// 1. Non-streaming JSON + X-GSB-Session turn 0 + eksie_bot headers.
	rec1 := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", map[string]string{
		"X-GSB-Session":    "tg_9001_0",
		"X-GSB-Media-Mode": "structured",
	}, map[string]any{
		"model":            "gemini-4-hydrogen",
		"reasoning_effort": "medium",
		"messages":         []any{map[string]any{"role": "user", "content": "hi turn 1"}},
	})
	if rec1.Code != 200 {
		t.Fatalf("JSON turn 1 failed: %d %s", rec1.Code, rec1.Body.String())
	}
	if rec1.Header().Get("X-GSB-Account") != "wc1" || rec1.Header().Get("X-GSB-Model") != "gemini-4-hydrogen" || rec1.Header().Get("X-GSB-Attempt") != "1" {
		t.Fatalf("missing eksie_bot diagnostic headers: account=%q model=%q attempt=%q",
			rec1.Header().Get("X-GSB-Account"), rec1.Header().Get("X-GSB-Model"), rec1.Header().Get("X-GSB-Attempt"))
	}
	var jsonResp map[string]any
	if err := json.Unmarshal(rec1.Body.Bytes(), &jsonResp); err != nil {
		t.Fatalf("decode JSON resp: %v", err)
	}
	choice := jsonResp["choices"].([]any)[0].(map[string]any)
	msg := choice["message"].(map[string]any)
	if msg["content"] != "Hello world turn 1!" || msg["reasoning_content"] != "Thinking step 1" {
		t.Fatalf("unexpected JSON message: %+v", msg)
	}

	// 2. SSE streaming with EarlySSE=true + X-GSB-Session turn 1 continuation + reasoning + action_status.
	srv.UpdateCfg(func(c *config.Config) {
		c.EarlySSE = true
		c.RejectDowngrade = false
	})
	rec2 := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", map[string]string{
		"X-GSB-Session":    "tg_9001_0",
		"X-GSB-Media-Mode": "structured",
	}, map[string]any{
		"model":    "gemini-4-hydrogen",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "hi turn 2"}},
	})
	if rec2.Code != 200 {
		t.Fatalf("SSE turn 2 failed: %d %s", rec2.Code, rec2.Body.String())
	}
	sseBody := rec2.Body.String()
	var sseText strings.Builder
	var sseReasoning strings.Builder
	for _, line := range strings.Split(sseBody, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		raw := strings.TrimPrefix(line, "data: ")
		if raw == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(raw), &chunk) != nil {
			continue
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		delta, _ := choices[0].(map[string]any)["delta"].(map[string]any)
		if s, ok := delta["content"].(string); ok {
			sseText.WriteString(s)
		}
		if s, ok := delta["reasoning_content"].(string); ok {
			sseReasoning.WriteString(s)
		}
	}
	if sseReasoning.String() != "Thinking step 1" ||
		!strings.Contains(sseBody, `"x_gemini_action_status"`) ||
		sseText.String() != "Hello world turn 2!" ||
		!strings.Contains(sseBody, "data: [DONE]") {
		t.Fatalf("SSE stream missing expected chunks: text=%q reasoning=%q body=%s", sseText.String(), sseReasoning.String(), sseBody)
	}
	if len(seenTurn) != 2 || seenTurn[0] != 0 || seenTurn[1] != 1 || seenMeta[1] != "c_wc|ctx_1" {
		t.Fatalf("unexpected session continuation state: turns=%v meta=%v", seenTurn, seenMeta)
	}

	// 3. Toolbridge function calling over SSE.
	srv.UpdateCfg(func(c *config.Config) {
		c.EarlySSE = false
		c.RejectDowngrade = true
	})
	recTool := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model":  "gemini-4-hydrogen",
		"stream": true,
		"messages": []any{
			map[string]any{"role": "user", "content": "weather in Tokyo?"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": "get_weather",
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{"city": map[string]any{"type": "string"}},
						"required":   []any{"city"},
					},
				},
			},
		},
	})
	if recTool.Code != 200 {
		t.Fatalf("tool call request failed: %d %s", recTool.Code, recTool.Body.String())
	}
	toolBody := recTool.Body.String()
	if !strings.Contains(toolBody, "get_weather") || !strings.Contains(toolBody, "Tokyo") || !strings.Contains(toolBody, `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected tool_calls SSE output, got: %s", toolBody)
	}
}

func TestWebChannelResponses_Reasoning_Tools_MultiTurn(t *testing.T) {
	srv, _, mock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	var turns []int
	callNum := 0
	mock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		callNum++
		turns = append(turns, opts.Turn)
		if callNum == 1 {
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c_resp",
				RID:             "r_resp1",
				ContextToken:    "ctx_resp1",
				AnsweredModelID: "e6fa609c3fa255c0",
				Frames: []gemini.Frame{
					{
						RCID:               "rc_resp1",
						Thoughts:           "Need to call lookup tool.",
						Text:               "```json\n{\"tool_calls\":[{\"name\":\"lookup\",\"arguments\":{\"id\":\"42\"}}]}\n```",
						Done:               true,
						AnsweredModelID:    "e6fa609c3fa255c0",
						AnsweredModelLabel: "Neon",
					},
				},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_resp", RID: "r_resp1"}, nil
		}
		_ = onFrame(&gemini.LineParseResult{
			CID:             "c_resp",
			RID:             "r_resp2",
			ContextToken:    "ctx_resp2",
			AnsweredModelID: "95a4c0abcba24364", // AltModelID on Neon
			Frames: []gemini.Frame{
				{
					RCID:               "rc_resp2",
					Thoughts:           "Summarizing tool result.",
					Text:               "Item 42 is ready.",
					Done:               true,
					AnsweredModelID:    "95a4c0abcba24364",
					AnsweredModelLabel: "Neon",
				},
			},
		})
		return &gemini.StreamResponse{Status: 200, CID: "c_resp", RID: "r_resp2"}, nil
	}

	// Turn 0: tool call over /v1/responses SSE.
	rec1 := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", map[string]string{
		"X-GSB-Session": "tg_resp_0",
	}, map[string]any{
		"model":  "gemini-4-neon",
		"stream": true,
		"input":  "look up 42",
		"tools": []any{
			map[string]any{
				"type": "function",
				"name": "lookup",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"id": map[string]any{"type": "string"}},
					"required":   []any{"id"},
				},
			},
		},
	})
	if rec1.Code != 200 {
		t.Fatalf("/v1/responses turn 0 failed: %d %s", rec1.Code, rec1.Body.String())
	}
	if !strings.Contains(rec1.Body.String(), "response.reasoning_summary_text.delta") ||
		!strings.Contains(rec1.Body.String(), "response.function_call_arguments.delta") ||
		!strings.Contains(rec1.Body.String(), `"lookup"`) {
		t.Fatalf("expected reasoning + function_call SSE events, got: %s", rec1.Body.String())
	}

	// Turn 1: continuation with X-GSB-Session.
	rec2 := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", map[string]string{
		"X-GSB-Session": "tg_resp_0",
	}, map[string]any{
		"model": "gemini-4-neon",
		"input": "continue",
	})
	if rec2.Code != 200 {
		t.Fatalf("/v1/responses turn 1 failed: %d %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Body.String(), "Item 42 is ready.") || len(turns) != 2 || turns[0] != 0 || turns[1] != 1 {
		t.Fatalf("expected Turn=1 continuation and output text, got turns=%v body=%s", turns, rec2.Body.String())
	}
}

func TestWebChannelVisibilityEndpointsAndSchedulerSingleOwner(t *testing.T) {
	srv, extAcct, extMock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	var extRotates, gsbRotates atomic.Int32
	extMock.rotateFn = func(ctx context.Context) (*cookies.RotateResult, error) {
		extRotates.Add(1)
		return &cookies.RotateResult{Status: 200, Rotated: true}, nil
	}

	gsbMock := &transportMockUpstream{transport: "streamgenerate", cookieOwner: "gsb"}
	gsbMock.rotateFn = func(ctx context.Context) (*cookies.RotateResult, error) {
		gsbRotates.Add(1)
		return &cookies.RotateResult{Status: 200, Rotated: true}, nil
	}
	gsbAcct := &AccountState{
		ID:          "sg1",
		Email:       "sg1@example.com",
		Transport:   "streamgenerate",
		CookieOwner: "gsb",
		Models:      extAcct.Models,
		ModelsAt:    time.Now(),
		Client:      gsbMock,
	}
	srv.SetAccounts([]*AccountState{extAcct, gsbAcct})

	// Visibility in /health, /v1/sessions, /v1/accounts.
	for _, ep := range []string{"/health", "/v1/sessions", "/v1/accounts"} {
		rec := doJSONRequest(t, srv, http.MethodGet, ep, nil, nil)
		if rec.Code != 200 {
			t.Fatalf("%s returned %d: %s", ep, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"transport"`) || !strings.Contains(body, `"waaProofUrl"`) || !strings.Contains(body, `"cookieOwner"`) {
			t.Fatalf("%s missing transport visibility fields: %s", ep, body)
		}
	}

	// Scheduler: ScheduleAccountTimers must not arm NextRotateAt for external owner,
	// and RunSchedulerStep must skip RotateCookies for external owner.
	now := time.Now()
	srv.ScheduleAccountTimers(now)
	extAcct.mu.RLock()
	extNextRot := extAcct.NextRotateAt
	extAcct.mu.RUnlock()
	gsbAcct.mu.RLock()
	gsbNextRot := gsbAcct.NextRotateAt
	gsbAcct.mu.RUnlock()
	if !extNextRot.IsZero() {
		t.Fatalf("expected NextRotateAt zero for external owner, got %v", extNextRot)
	}
	if gsbNextRot.IsZero() {
		t.Fatal("expected NextRotateAt armed for gsb owner")
	}

	// Advance clock past gsbNextRot and also force a stale NextRotateAt on extAcct to prove RunSchedulerStep clears/skips it.
	extAcct.mu.Lock()
	extAcct.NextRotateAt = now.Add(-time.Minute)
	extAcct.mu.Unlock()
	gsbAcct.mu.Lock()
	gsbAcct.NextRotateAt = now.Add(-time.Minute)
	gsbAcct.mu.Unlock()

	srv.RunSchedulerStep(context.Background(), now)
	if extRotates.Load() != 0 {
		t.Fatalf("expected 0 RotateCookies calls for external owner, got %d", extRotates.Load())
	}
	if gsbRotates.Load() != 1 {
		t.Fatalf("expected 1 RotateCookies call for gsb owner, got %d", gsbRotates.Load())
	}
}

func TestWebChannelAdminConfigLivePropagationAndBridgeImport(t *testing.T) {
	home := t.TempDir()
	acctsDir := filepath.Join(home, "accounts")

	// Start a mock WAA proof bridge + mock Google /app + otAQ7b endpoint.
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cookies" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_admin_1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_admin_1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_admin_1", Domain: ".google.com", Path: "/"},
					{Name: "OSID", Value: "osid_admin_1", Domain: "gemini.google.com", Path: "/"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer bridge.Close()

	cfg := config.Load()
	cfg.HomeDir = home
	cfg.AccountsDir = acctsDir
	cfg.EnvFile = filepath.Join(home, "config.env")
	cfg.APIKey = "public"
	cfg.WebUI = true
	cfg.Transport = "streamgenerate"
	cfg.WaaProofURL = ""
	cfg.CookieOwner = "auto"
	cfg.TransportPerAccount = map[string]string{"pinned_sg": "streamgenerate"}
	cfg.WaaProofURLs = map[string]string{"pinned_url": "http://127.0.0.1:29999"}

	// Seed two real *gemini.AccountClient instances in accounts/.
	if _, err := cookies.SaveCredentialFile(filepath.Join(acctsDir, "live1.json"), cookies.CredentialFile{
		Name: "live1", Email: "live1@example.com", Cookies: "SAPISID=s1; __Secure-1PSID=p1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cookies.SaveCredentialFile(filepath.Join(acctsDir, "pinned_sg.json"), cookies.CredentialFile{
		Name: "pinned_sg", Email: "pinned@example.com", Cookies: "SAPISID=s2; __Secure-1PSID=p2",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cookies.SaveCredentialFile(filepath.Join(acctsDir, "file_pinned.json"), cookies.CredentialFile{
		Name: "file_pinned", Email: "filepinned@example.com", Cookies: "SAPISID=s3; __Secure-1PSID=p3",
		Transport: "streamgenerate", CookieOwner: "gsb",
	}); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg)
	if n := srv.LoadCredentials(); n != 3 {
		t.Fatalf("expected 3 loaded accounts, got %d", n)
	}

	// 1. GET /v1/admin/config exposes transport, waaProofUrl, cookieOwner.
	getCfgRec := doJSONRequest(t, srv, http.MethodGet, "/v1/admin/config", nil, nil)
	if getCfgRec.Code != 200 {
		t.Fatalf("GET /v1/admin/config failed: %d %s", getCfgRec.Code, getCfgRec.Body.String())
	}
	var cfgResp map[string]any
	_ = json.Unmarshal(getCfgRec.Body.Bytes(), &cfgResp)
	cfgObj := cfgResp["config"].(map[string]any)
	if cfgObj["transport"] != "streamgenerate" || cfgObj["cookieOwner"] != "auto" {
		t.Fatalf("unexpected initial admin config: %+v", cfgObj)
	}

	// 2. PATCH /v1/admin/config with persist: true updates live AccountClients respecting per-account & file overrides.
	patchRec := doJSONRequest(t, srv, http.MethodPatch, "/v1/admin/config", nil, map[string]any{
		"transport":   "webchannel",
		"waaProofUrl": bridge.URL,
		"cookieOwner": "auto",
		"persist":     true,
	})
	if patchRec.Code != 200 {
		t.Fatalf("PATCH /v1/admin/config failed: %d %s", patchRec.Code, patchRec.Body.String())
	}
	envMap := config.LoadEnvFile(cfg.EnvFile)
	if envMap["BRIDGE_TRANSPORT"] != "webchannel" || envMap["BRIDGE_WAA_PROOF_URL"] != bridge.URL || envMap["BRIDGE_COOKIE_OWNER"] != "auto" {
		t.Fatalf("expected config.env persisted values, got %+v", envMap)
	}

	live1 := srv.findAccountByID("live1").Client.(*gemini.AccountClient)
	if live1.TransportMode() != "webchannel" || live1.WaaProofURL() != bridge.URL || !live1.ExternalCookieOwner() {
		t.Fatalf("live1 did not receive propagated transport options: mode=%q url=%q ext=%v",
			live1.TransportMode(), live1.WaaProofURL(), live1.ExternalCookieOwner())
	}
	pinnedSG := srv.findAccountByID("pinned_sg").Client.(*gemini.AccountClient)
	if pinnedSG.TransportMode() != "streamgenerate" {
		t.Fatalf("pinned_sg should respect BRIDGE_TRANSPORT_PER_ACCOUNT=streamgenerate, got %q", pinnedSG.TransportMode())
	}
	filePinned := srv.findAccountByID("file_pinned").Client.(*gemini.AccountClient)
	if filePinned.TransportMode() != "streamgenerate" || filePinned.ExternalCookieOwner() {
		t.Fatalf("file_pinned should respect CredentialFile transport/cookieOwner, got mode=%q ext=%v",
			filePinned.TransportMode(), filePinned.ExternalCookieOwner())
	}

	// Invalid transport returns 400.
	badPatch := doJSONRequest(t, srv, http.MethodPatch, "/v1/admin/config", nil, map[string]any{"transport": "bogus"})
	if badPatch.Code != 400 {
		t.Fatalf("expected 400 for invalid transport, got %d", badPatch.Code)
	}

	// 3. POST /v1/admin/accounts/import with empty cookie seeds from bridge URL and probes cleanly.
	srv.clientFactory = func(a *AccountState) UpstreamClient {
		if a.ID == "" {
			// Probe candidate during import
			if ac, ok := a.Client.(*gemini.AccountClient); ok {
				if ac.TransportMode() != "webchannel" || ac.WaaProofURL() != bridge.URL || !ac.ExternalCookieOwner() {
					t.Errorf("import candidate missing transport options: mode=%q url=%q ext=%v",
						ac.TransportMode(), ac.WaaProofURL(), ac.ExternalCookieOwner())
				}
				if !strings.Contains(ac.CookieHeader(), "SAPISID=sap_admin_1") {
					t.Errorf("import candidate missing seeded cookies: %q", ac.CookieHeader())
				}
			}
			return &mockUpstream{
				bootFn: func(context.Context) error { return nil },
				modelsFn: func(context.Context, bool) (*gemini.AvailableModelsResult, error) {
					return &gemini.AvailableModelsResult{
						Status: 200,
						Models: []gemini.ModelInfo{{ModelName: "gemini-4-hydrogen", ModelID: "56fdd199312815e2"}},
					}, nil
				},
			}
		}
		return a.Client
	}
	impRec := doJSONRequest(t, srv, http.MethodPost, "/v1/admin/accounts/import", nil, map[string]any{
		"id":          "bridge_imp",
		"cookie":      "",
		"waaProofUrl": bridge.URL,
	})
	if impRec.Code != 200 {
		t.Fatalf("POST /v1/admin/accounts/import with empty cookie failed: %d %s", impRec.Code, impRec.Body.String())
	}
	savedImp, _, err := cookies.LoadAccountFile(filepath.Join(acctsDir, "bridge_imp.json"))
	if err != nil {
		t.Fatalf("LoadAccountFile bridge_imp: %v", err)
	}
	if savedImp.Transport != "webchannel" || savedImp.WaaProofURL != bridge.URL || savedImp.CookieOwner != "external" {
		t.Fatalf("imported bridge account missing persisted transport fields: %+v", savedImp)
	}

	// 4. Normal cookie import without explicit per-account transport fields must NOT leak global config onto disk.
	normRec := doJSONRequest(t, srv, http.MethodPost, "/v1/admin/accounts/import", nil, map[string]any{
		"id":     "norm_imp",
		"cookie": "SAPISID=sap_admin_1; __Secure-1PSID=psid_admin_1",
	})
	if normRec.Code != 200 {
		t.Fatalf("POST /v1/admin/accounts/import normal cookie failed: %d %s", normRec.Code, normRec.Body.String())
	}
	savedNorm, _, err := cookies.LoadAccountFile(filepath.Join(acctsDir, "norm_imp.json"))
	if err != nil {
		t.Fatalf("LoadAccountFile norm_imp: %v", err)
	}
	if savedNorm.Transport != "" || savedNorm.WaaProofURL != "" || savedNorm.CookieOwner != "" {
		t.Fatalf("normal import leaked global transport config to disk: %+v", savedNorm)
	}
}

func TestWebChannelZeroFileLoadCredentialsSynthesizesWaaBridge(t *testing.T) {
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cookies" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_synth", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_synth", Domain: ".google.com", Path: "/"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer bridge.Close()

	home := t.TempDir()
	cfg := config.Load()
	cfg.HomeDir = home
	cfg.AccountsDir = filepath.Join(home, "accounts")
	cfg.CredFile = filepath.Join(home, "web-credentials.json")
	cfg.CookieDB = ""
	cfg.WaaProofURL = bridge.URL

	srv := New(cfg)
	if n := srv.LoadCredentials(); n != 1 {
		t.Fatalf("expected 1 synthesized waa-bridge account, got %d", n)
	}
	acct := srv.findAccountByID("waa-bridge")
	if acct == nil {
		t.Fatal("expected synthesized waa-bridge account")
	}
	ac, ok := acct.Client.(*gemini.AccountClient)
	if !ok {
		t.Fatalf("expected *gemini.AccountClient, got %T", acct.Client)
	}
	if ac.TransportMode() != "webchannel" || ac.WaaProofURL() != bridge.URL || !ac.ExternalCookieOwner() {
		t.Fatalf("unexpected waa-bridge transport config: mode=%q url=%q ext=%v",
			ac.TransportMode(), ac.WaaProofURL(), ac.ExternalCookieOwner())
	}
	if !strings.Contains(ac.CookieHeader(), "SAPISID=sap_synth") {
		t.Fatalf("expected seeded SAPISID=sap_synth in waa-bridge, got %q", ac.CookieHeader())
	}

	// Also verify clean registration when bridge is temporarily unreachable at startup.
	bridge.Close()
	srv2 := New(cfg)
	if n := srv2.LoadCredentials(); n != 1 || srv2.findAccountByID("waa-bridge") == nil {
		t.Fatalf("expected waa-bridge registered even when startup seed fails, got %d", n)
	}
}

func TestWebChannelRefreshProofNextRetryWiring(t *testing.T) {
	for _, errKind := range []string{"empty_upstream_response", "upstream_error_reply", "model_identity_unknown"} {
		t.Run("chat_"+errKind, func(t *testing.T) {
			srv, acct, mock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
			srv.UpdateCfg(func(c *config.Config) {
				c.MaxAttempts = 3
				c.MaxUpstreamAttempts = 3
				c.RejectDowngrade = true
			})
			var seenRefresh []bool
			attempt := 0
			mock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
				attempt++
				seenRefresh = append(seenRefresh, opts.RefreshProof)
				if attempt == 1 {
					switch errKind {
					case "empty_upstream_response":
						return &gemini.StreamResponse{Status: 200}, nil
					case "upstream_error_reply":
						_ = onFrame(&gemini.LineParseResult{
							CID: "c1", RID: "r1", AnsweredModelID: "56fdd199312815e2",
							Frames: []gemini.Frame{{RCID: "rc1", Text: "I seem to be encountering an error right now.", Done: true, AnsweredModelID: "56fdd199312815e2"}},
						})
						return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r1"}, nil
					case "model_identity_unknown":
						_ = onFrame(&gemini.LineParseResult{
							CID: "c1", RID: "r1",
							Frames: []gemini.Frame{{RCID: "rc1", Text: "unverified", Done: true}},
						})
						return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r1"}, nil
					}
				}
				_ = onFrame(&gemini.LineParseResult{
					CID: "c1", RID: "r2", AnsweredModelID: "56fdd199312815e2",
					Frames: []gemini.Frame{{RCID: "rc2", Text: "recovered", Done: true, AnsweredModelID: "56fdd199312815e2"}},
				})
				return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r2"}, nil
			}
			acct.Client = mock

			rec := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
				"model":    "gemini-4-hydrogen",
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			})
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "recovered") {
				t.Fatalf("expected recovery on attempt 2, got %d %s", rec.Code, rec.Body.String())
			}
			if len(seenRefresh) != 2 || seenRefresh[0] || !seenRefresh[1] {
				t.Fatalf("expected seenRefresh=[false true], got %v", seenRefresh)
			}
		})

		t.Run("responses_"+errKind, func(t *testing.T) {
			srv, acct, mock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
			srv.UpdateCfg(func(c *config.Config) {
				c.MaxAttempts = 3
				c.MaxUpstreamAttempts = 3
				c.RejectDowngrade = true
			})
			var seenRefresh []bool
			attempt := 0
			mock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
				attempt++
				seenRefresh = append(seenRefresh, opts.RefreshProof)
				if attempt == 1 {
					switch errKind {
					case "empty_upstream_response":
						return &gemini.StreamResponse{Status: 200}, nil
					case "upstream_error_reply":
						_ = onFrame(&gemini.LineParseResult{
							CID: "c1", RID: "r1", AnsweredModelID: "56fdd199312815e2",
							Frames: []gemini.Frame{{RCID: "rc1", Text: "I seem to be encountering an error right now.", Done: true, AnsweredModelID: "56fdd199312815e2"}},
						})
						return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r1"}, nil
					case "model_identity_unknown":
						_ = onFrame(&gemini.LineParseResult{
							CID: "c1", RID: "r1",
							Frames: []gemini.Frame{{RCID: "rc1", Text: "unverified", Done: true}},
						})
						return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r1"}, nil
					}
				}
				_ = onFrame(&gemini.LineParseResult{
					CID: "c1", RID: "r2", AnsweredModelID: "56fdd199312815e2",
					Frames: []gemini.Frame{{RCID: "rc2", Text: "recovered_resp", Done: true, AnsweredModelID: "56fdd199312815e2"}},
				})
				return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r2"}, nil
			}
			acct.Client = mock

			rec := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", nil, map[string]any{
				"model": "gemini-4-hydrogen",
				"input": "hi",
			})
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "recovered_resp") {
				t.Fatalf("expected recovery on attempt 2, got %d %s", rec.Code, rec.Body.String())
			}
			if len(seenRefresh) != 2 || seenRefresh[0] || !seenRefresh[1] {
				t.Fatalf("expected seenRefresh=[false true], got %v", seenRefresh)
			}
		})
	}

	t.Run("responses_failure_reply_non_canned_retries_and_exhausts", func(t *testing.T) {
		srv, acct, mock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
		srv.UpdateCfg(func(c *config.Config) {
			c.MaxAttempts = 3
			c.MaxUpstreamAttempts = 3
			c.RejectDowngrade = true
		})
		var seenRefresh []bool
		attempt := 0
		mock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			attempt++
			seenRefresh = append(seenRefresh, opts.RefreshProof)
			if attempt == 1 {
				// Non-canned text alongside FailureReply=true + Done=true must promote to upstream_error_reply and retry with RefreshProof=true.
				_ = onFrame(&gemini.LineParseResult{
					CID:             "c1",
					RID:             "r1",
					FailureReply:    true,
					AnsweredModelID: "56fdd199312815e2",
					Frames:          []gemini.Frame{{RCID: "rc1", Text: "non-canned failure payload", Done: true, AnsweredModelID: "56fdd199312815e2"}},
				})
				return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r1"}, nil
			}
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c1",
				RID:             "r2",
				AnsweredModelID: "56fdd199312815e2",
				Frames:          []gemini.Frame{{RCID: "rc2", Text: "recovered_after_failure_reply", Done: true, AnsweredModelID: "56fdd199312815e2"}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c1", RID: "r2"}, nil
		}
		acct.Client = mock

		rec := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", nil, map[string]any{
			"model": "gemini-4-hydrogen",
			"input": "hi",
		})
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "recovered_after_failure_reply") {
			t.Fatalf("expected recovery after FailureReply=true on /v1/responses, got %d %s", rec.Code, rec.Body.String())
		}
		if len(seenRefresh) != 2 || seenRefresh[0] || !seenRefresh[1] {
			t.Fatalf("expected seenRefresh=[false true], got %v", seenRefresh)
		}

		// When all retries keep returning FailureReply=true, surface 502 upstream_error_reply.
		attempt = 0
		seenRefresh = nil
		mock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			attempt++
			seenRefresh = append(seenRefresh, opts.RefreshProof)
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c1",
				RID:             fmt.Sprintf("r%d", attempt),
				FailureReply:    true,
				AnsweredModelID: "56fdd199312815e2",
				Frames:          []gemini.Frame{{RCID: fmt.Sprintf("rc%d", attempt), Text: "persistent non-canned failure", Done: true, AnsweredModelID: "56fdd199312815e2"}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c1", RID: fmt.Sprintf("r%d", attempt)}, nil
		}
		recFail := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", nil, map[string]any{
			"model": "gemini-4-hydrogen",
			"input": "hi",
		})
		if recFail.Code != 502 || !strings.Contains(recFail.Body.String(), "upstream_error_reply") {
			t.Fatalf("expected 502 upstream_error_reply when FailureReply retries exhaust, got %d %s", recFail.Code, recFail.Body.String())
		}
		if len(seenRefresh) != 2 || seenRefresh[0] || !seenRefresh[1] {
			t.Fatalf("expected 1 retry with RefreshProof=true before exhausting, got %v", seenRefresh)
		}
	})
}

func TestWebChannelAttachmentsAndHistoryOffloadSupport(t *testing.T) {
	// 1. WebChannel-only account uploads image attachments and passes opts.Files into StreamGenerateLive.
	srv, wcAcct, wcMock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	var gotFiles [][]gemini.UploadedFile
	wcMock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		gotFiles = append(gotFiles, append([]gemini.UploadedFile(nil), opts.Files...))
		_ = onFrame(&gemini.LineParseResult{
			CID: "c_wc_att", RID: "r_wc_att", AnsweredModelID: "56fdd199312815e2",
			GroundingSources: []gemini.GroundingSource{
				{URL: "https://example.com/ref", Title: "Example Ref", Snippet: "Grounded snippet"},
			},
			Frames: []gemini.Frame{{
				RCID:            "rc_wc_att",
				Text:            "That is a 1x1 pixel PNG.",
				Done:            true,
				AnsweredModelID: "56fdd199312815e2",
				GroundingSources: []gemini.GroundingSource{
					{URL: "https://example.com/ref", Title: "Example Ref", Snippet: "Grounded snippet"},
				},
			}},
		})
		return &gemini.StreamResponse{
			Status: 200, CID: "c_wc_att", RID: "r_wc_att",
			GroundingSources: []gemini.GroundingSource{
				{URL: "https://example.com/ref", Title: "Example Ref", Snippet: "Grounded snippet"},
			},
		}, nil
	}
	tinyPNG := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	recImg := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model": "gemini-4-hydrogen",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "what is this?"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": tinyPNG}},
				},
			},
		},
	})
	if recImg.Code != 200 || !strings.Contains(recImg.Body.String(), "1x1 pixel PNG") || !strings.Contains(recImg.Body.String(), "https://example.com/ref") {
		t.Fatalf("expected 200 with image reply and grounding, got %d %s", recImg.Code, recImg.Body.String())
	}
	if len(gotFiles) != 1 || len(gotFiles[0]) != 1 || !strings.HasSuffix(gotFiles[0][0].Path, ".png") {
		t.Fatalf("expected 1 uploaded png file on webchannel, got %+v", gotFiles)
	}

	// 2. WebChannel-only account supports HistoryOffload (large multi-turn history offloaded as attachment).
	srv.UpdateCfg(func(c *config.Config) {
		c.MaxPromptChars = 210000
		c.HistoryOffload = true
	})
	bigHistory := []any{
		map[string]any{"role": "user", "content": "opening turn"},
		map[string]any{"role": "assistant", "content": strings.Repeat("A", 120000)},
		map[string]any{"role": "user", "content": strings.Repeat("B", 120000)},
		map[string]any{"role": "assistant", "content": "mid ack"},
		map[string]any{"role": "user", "content": "mid question"},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "final question"},
	}
	recOffload := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model":    "gemini-4-hydrogen",
		"messages": bigHistory,
	})
	if recOffload.Code != 200 || len(gotFiles) != 2 || len(gotFiles[1]) == 0 {
		t.Fatalf("expected 200 HistoryOffload on webchannel with overflow file, got code=%d files=%+v body=%s", recOffload.Code, gotFiles, recOffload.Body.String())
	}
	if wcAcct.Fails != 0 {
		t.Fatalf("expected 0 fails, got %d", wcAcct.Fails)
	}
}

func TestWebChannelMediaEndpointsAndServerSideMediaSupport(t *testing.T) {
	// 1. WebChannel-only pool supports /v1/images/generations & /v1/videos/generations natively.
	srv, wcAcct, wcMock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	wcMock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		if strings.Contains(strings.ToLower(promptText), "video") {
			_ = onFrame(&gemini.LineParseResult{
				CID: "c_vid", RID: "r_vid", MediaToolActive: true, VideoToolActive: true,
				Frames: []gemini.Frame{{
					RCID: "rc_vid",
					Text: "Your video is ready.",
					Done: true,
					GeneratedVideos: []gemini.GeneratedVideo{{
						URL:          "https://contribution.usercontent.google.com/download?c=test&filename=video.mp4",
						ThumbnailURL: "https://lh3.googleusercontent.com/gg-dl/THUMB=s1024",
						Title:        "video.mp4",
						MimeType:     "video/mp4",
					}},
				}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_vid", RID: "r_vid"}, nil
		}
		_ = onFrame(&gemini.LineParseResult{
			CID: "c_img", RID: "r_img", MediaToolActive: true,
			Frames: []gemini.Frame{{
				RCID: "rc_img",
				Done: true,
				GeneratedImages: []gemini.GeneratedImage{{
					URL:   "https://lh3.googleusercontent.com/gg-dl/IMG=s0-d",
					Title: "Sunset",
				}},
			}},
		})
		return &gemini.StreamResponse{Status: 200, CID: "c_img", RID: "r_img"}, nil
	}

	recImg := doJSONRequest(t, srv, http.MethodPost, "/v1/images/generations", nil, map[string]any{"prompt": "a sunset"})
	if recImg.Code != 200 || !strings.Contains(recImg.Body.String(), "/v1/media/") {
		t.Fatalf("/v1/images/generations expected 200 with proxy URL, got %d %s", recImg.Code, recImg.Body.String())
	}
	recVid := doJSONRequest(t, srv, http.MethodPost, "/v1/videos/generations", nil, map[string]any{"prompt": "a running pig"})
	if recVid.Code != 200 || !strings.Contains(recVid.Body.String(), "/v1/media/") {
		t.Fatalf("/v1/videos/generations expected 200 with proxy URL, got %d %s", recVid.Code, recVid.Body.String())
	}

	// 2. executeServerSideMediaCalls works natively on a WebChannel-only account (Round 1 tool call -> media gen -> Round 2 answer).
	var turnIdx int
	wcMock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		turnIdx++
		switch turnIdx {
		case 1:
			_ = onFrame(&gemini.LineParseResult{
				CID: "c_m1", RID: "r_m1", AnsweredModelID: "56fdd199312815e2",
				Frames: []gemini.Frame{{
					RCID:            "rc_m1",
					Text:            "```json\n{\"tool_calls\":[{\"name\":\"generate_media\",\"arguments\":{\"media_type\":\"image\",\"prompt\":\"cat\"}}]}\n```",
					Done:            true,
					AnsweredModelID: "56fdd199312815e2",
				}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_m1", RID: "r_m1"}, nil
		case 2:
			_ = onFrame(&gemini.LineParseResult{
				CID: "c_m2", RID: "r_m2", MediaToolActive: true,
				Frames: []gemini.Frame{{
					RCID:            "rc_m2",
					Done:            true,
					GeneratedImages: []gemini.GeneratedImage{{URL: "https://lh3.googleusercontent.com/gg-dl/CAT=s0-d", Title: "Cat"}},
				}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_m2", RID: "r_m2"}, nil
		default:
			_ = onFrame(&gemini.LineParseResult{
				CID: "c_m3", RID: "r_m3", AnsweredModelID: "56fdd199312815e2",
				Frames: []gemini.Frame{{
					RCID:            "rc_m3",
					Text:            "Done! Your cat image is ready.",
					Done:            true,
					AnsweredModelID: "56fdd199312815e2",
				}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_m3", RID: "r_m3"}, nil
		}
	}
	recSrvMedia := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model": "gemini-4-hydrogen",
		"messages": []any{
			map[string]any{"role": "user", "content": "draw a cat image"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":       "read_file",
					"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
				},
			},
		},
	})
	if recSrvMedia.Code != 200 || !strings.Contains(recSrvMedia.Body.String(), "Your cat image is ready") || turnIdx != 3 {
		t.Fatalf("expected 200 after 3-turn server-side media gen on webchannel, got code=%d turns=%d body=%s", recSrvMedia.Code, turnIdx, recSrvMedia.Body.String())
	}
	if wcAcct.Fails != 0 {
		t.Fatalf("expected 0 fails, got %d", wcAcct.Fails)
	}
}

func TestWebChannelRealAccountClientE2EAndStreamGenerateFallback(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	var (
		mu                sync.Mutex
		proofReqs         []proof.ProofRequest
		sawProcessSession bool
		sawStreamGenerate bool
		turnNum           int
	)

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cookies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_real_1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_real_1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_real_1", Domain: ".google.com", Path: "/"},
				},
			})
		case "/proof":
			var req proof.ProofRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			proofReqs = append(proofReqs, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(proof.Proof{
				Proof: "!real-proof",
				Salt:  "abcdef0123456789abcdef0123456789",
				Text:  req.Prompt,
				QH:    "qh",
				Len:   len(req.Prompt),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer proofSrv.Close()

	doer := &stubServerDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			q := req.URL.Query()
			switch {
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"QrtxK":"0","d2zJAe":"AIzaRealKey","PI9WOb":"SrvRealTok","cfb2h":"boq_real","FdrFJe":"999","SNlM0e":"at_real"}`)),
				}, nil
			case strings.Contains(u, "otAQ7b"):
				inner := `[1,null,false,null,null,null,true,null,null,null,null,null,false,false,null,[["56fdd199312815e2","Helium","Helium",null,2,null,null,true,"Helium4p0",20,"Helium","Everyday help","4 Hydrogen",null,null,true,"Helium4p0",1]],[8],[2]]`
				esc, _ := json.Marshal(inner)
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(")]}'\n\n" + `[["wrb.fr","otAQ7b",` + string(esc) + `]]` + "\n")),
				}, nil
			case strings.Contains(u, "/v1/processSession"):
				mu.Lock()
				sawProcessSession = true
				mu.Unlock()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-REAL"}},
						Body:       io.NopCloser(strings.NewReader(wrapWCFrame(0, "c", "SID-REAL"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp" && q.Get("RID") == "rpc":
					mu.Lock()
					turnNum++
					cur := turnNum
					mu.Unlock()
					var pl string
					if cur == 1 {
						// Return empty on attempt 1 to verify refreshProofNext retries with RefreshProof=true!
						pl = b64(encodeWCTestPayload("c_r1", "r_r1", "rc_r1", "", "", "Aw_Tok_Empty", "", "56fdd199312815e2", "Helium", true))
					} else {
						pl = b64(encodeWCTestPayload("c_r1", "r_r2", "rc_r2", "Real WebChannel answer", "Real thought", "Aw_Tok_Real", "Thinking...", "56fdd199312815e2", "Helium", true))
					}
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(wrapWCFrame(1, pl)))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			case strings.Contains(u, "StreamGenerate"):
				mu.Lock()
				sawStreamGenerate = true
				mu.Unlock()
				inner := `[null,["c_sg","r_sg"],null,null,[["rc_sg",["Real StreamGenerate fallback"],null,null,null,null,null,null,[2]]],{"40":"56fdd199312815e2","43":"Helium"}]`
				esc, _ := json.Marshal(inner)
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(")]}'\n\n" + `[["wrb.fr",null,` + string(esc) + `]]` + "\n")),
				}, nil
			default:
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		},
	}

	home := t.TempDir()
	cfg := config.Load()
	cfg.HomeDir = home
	cfg.AccountsDir = filepath.Join(home, "accounts")
	cfg.APIKey = "public"
	cfg.WebUI = true
	cfg.Transport = "webchannel"
	cfg.WaaProofURL = proofSrv.URL
	cfg.CookieOwner = "external"

	srv := New(cfg)
	srv.Pool = transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 2})
	t.Cleanup(func() {
		srv.FlushSessionCacheNow()
		srv.Pool.Reset()
	})

	// Seed account file with empty cookies so external-bridge onboarding works through LoadCredentials.
	if _, err := cookies.SaveCredentialFile(filepath.Join(cfg.AccountsDir, "real1.json"), cookies.CredentialFile{
		Name: "real1", Email: "real1@example.com", Cookies: "", Transport: "", WaaProofURL: "", CookieOwner: "",
	}); err != nil {
		t.Fatal(err)
	}
	if n := srv.LoadCredentials(); n != 1 {
		t.Fatalf("expected 1 loaded account, got %d", n)
	}

	// 1. WebChannel chat completion with empty-response retry -> RefreshProof=true on attempt 2.
	recWC := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", map[string]string{
		"X-GSB-Session": "tg_real_0",
	}, map[string]any{
		"model":    "gemini-4-hydrogen",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "hello real webchannel"}},
	})
	if recWC.Code != 200 || !strings.Contains(recWC.Body.String(), "Real WebChannel answer") {
		t.Fatalf("expected real WebChannel SSE answer, got %d %s", recWC.Code, recWC.Body.String())
	}
	mu.Lock()
	if !sawProcessSession || len(proofReqs) != 2 || proofReqs[0].Refresh || !proofReqs[1].Refresh {
		t.Fatalf("expected processSession + RefreshProof=[false true], got ps=%v reqs=%+v", sawProcessSession, proofReqs)
	}
	mu.Unlock()

	// 2. Live switch to streamgenerate via PATCH /v1/admin/config -> StreamGenerate fallback smoke test.
	recPatch := doJSONRequest(t, srv, http.MethodPatch, "/v1/admin/config", nil, map[string]any{
		"transport":   "streamgenerate",
		"cookieOwner": "gsb",
	})
	if recPatch.Code != 200 {
		t.Fatalf("PATCH /v1/admin/config failed: %d %s", recPatch.Code, recPatch.Body.String())
	}
	recSG := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model":    "gemini-4-hydrogen",
		"messages": []any{map[string]any{"role": "user", "content": "hello sg fallback"}},
	})
	if recSG.Code != 200 || !sawStreamGenerate || !strings.Contains(recSG.Body.String(), "Real StreamGenerate fallback") {
		t.Fatalf("expected StreamGenerate fallback smoke test to pass, got %d sawSG=%v body=%s",
			recSG.Code, sawStreamGenerate, recSG.Body.String())
	}
}

type wakeTrackingClient struct {
	*transportMockUpstream
	wakeCalls atomic.Int32
}

func (w *wakeTrackingClient) WakeExternalBridge(ctx context.Context) (bool, error) {
	w.wakeCalls.Add(1)
	return true, nil
}

func TestIdleSleepPausesBackgroundAndWakesExternalBridgeOnChat(t *testing.T) {
	srv, acct, baseMock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	var availCalls atomic.Int32
	baseMock.modelsFn = func(ctx context.Context, force bool) (*gemini.AvailableModelsResult, error) {
		availCalls.Add(1)
		return &gemini.AvailableModelsResult{Status: 200, Models: acct.Models, Capacity: 2}, nil
	}
	baseMock.streamFn = func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		_ = onFrame(&gemini.LineParseResult{
			CID:             "c_wake",
			RID:             "r_wake",
			AnsweredModelID: "56fdd199312815e2",
			Frames:          []gemini.Frame{{RCID: "rc_wake", Text: "awake!", Done: true, AnsweredModelID: "56fdd199312815e2"}},
		})
		return &gemini.StreamResponse{Status: 200, CID: "c_wake", RID: "r_wake"}, nil
	}
	waker := &wakeTrackingClient{transportMockUpstream: baseMock}
	acct.Client = waker

	curTime := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	srv.clock = func() time.Time { return curTime }
	srv.UpdateCfg(func(c *config.Config) {
		c.IdleSleepMin = 29 * time.Minute
		c.IdleSleepMax = 35 * time.Minute
		c.ModelRefreshEvery = 30 * time.Minute
	})

	// Initial scheduler step arms idle deadline (still active).
	acct.NextModelRefAt = curTime.Add(-1 * time.Minute)
	srv.RunSchedulerStep(context.Background(), curTime)
	if got := availCalls.Load(); got != 1 {
		t.Fatalf("expected 1 active model refresh before sleep, got %d", got)
	}

	// Advance 36 minutes (past 35m max) -> enters SLEEPING, pauses background refreshes!
	curTime = curTime.Add(36 * time.Minute)
	acct.NextModelRefAt = curTime.Add(-1 * time.Minute)
	srv.RunSchedulerStep(context.Background(), curTime)
	if got := availCalls.Load(); got != 1 {
		t.Fatalf("expected 0 model refreshes while sleeping, got %d", got)
	}

	// Passive GET /health and GET /v1/models must report sleeping and must NOT wake!
	recH := doJSONRequest(t, srv, http.MethodGet, "/health", nil, nil)
	if recH.Code != 200 || !strings.Contains(recH.Body.String(), `"sleepState":"sleeping"`) {
		t.Fatalf("expected /health sleepState=sleeping, got %d %s", recH.Code, recH.Body.String())
	}
	recM := doJSONRequest(t, srv, http.MethodGet, "/v1/models", nil, nil)
	if recM.Code != 200 {
		t.Fatalf("expected cached /v1/models 200 while sleeping, got %d", recM.Code)
	}
	if waker.wakeCalls.Load() != 0 {
		t.Fatalf("passive /health and /v1/models must not wake bridge, wakeCalls=%d", waker.wakeCalls.Load())
	}

	// Real user chat wakes gsb and triggers WakeExternalBridge!
	recChat := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model":    "gemini-4-hydrogen",
		"messages": []any{map[string]any{"role": "user", "content": "wake up"}},
	})
	if recChat.Code != 200 {
		t.Fatalf("expected chat after sleep to succeed, got %d %s", recChat.Code, recChat.Body.String())
	}
	if waker.wakeCalls.Load() != 1 {
		t.Fatalf("expected 1 WakeExternalBridge call on wake, got %d", waker.wakeCalls.Load())
	}
	recH2 := doJSONRequest(t, srv, http.MethodGet, "/health", nil, nil)
	if !strings.Contains(recH2.Body.String(), `"sleepState":"active"`) {
		t.Fatalf("expected /health sleepState=active after chat, got %s", recH2.Body.String())
	}
}
