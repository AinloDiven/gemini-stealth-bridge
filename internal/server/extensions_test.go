package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/prompt"
)

func TestStructuredMediaModeAndExtensionsSSE(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			_ = onFrame(&gemini.LineParseResult{
				Action: &gemini.ActionStatus{
					ToolID:         "image_generation",
					ToolTitle:      "Nano Banana",
					StatusTemplate: "{tool_logo_placeholder} Creating image...",
					BranchTitle:    "Creating image...",
				},
				MediaToolActive: true,
			})
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c_m1",
				RID:             "r_m1",
				ContextToken:    "ctx_m1",
				AnsweredModelID: testModel.ModelID,
				GroundingSources: []gemini.GroundingSource{
					{ID: 2, Title: "spec.pdf", MimeType: "application/pdf"},
					{URL: "https://example.com/ref", Title: "Ref"},
				},
				Frames: []gemini.Frame{
					{
						RCID:            "rc_m1",
						Text:            "Done [cite: 2]",
						Done:            true,
						AnsweredModelID: testModel.ModelID,
						GeneratedImages: []gemini.GeneratedImage{
							{URL: "https://lh3.googleusercontent.com/gg-dl/img1", Title: "Cat", Width: 512, Height: 512},
						},
					},
				},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_m1", RID: "r_m1"}, nil
		},
	}

	raw, _ := json.Marshal(map[string]any{
		"model":    testModel.ModelName,
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "draw a cat"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer audit")
	req.Header.Set("X-GSB-Media-Mode", "structured")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "Download Image") || strings.Contains(body, "Sources:") {
		t.Fatalf("structured mode must omit markdown media/source footers, got:\n%s", body)
	}
	for _, want := range []string{
		`"x_gemini_protocol_version":3`,
		`"x_gemini_action_status"`,
		`"media_kind":"image"`,
		`"status_template":"{tool_logo_placeholder} Creating image..."`,
		`"x_gemini_media"`,
		`/v1/media/`,
		`"x_gemini_citations"`,
		`"spec.pdf"`,
		`"https://example.com/ref"`,
		`Done [cite: 2]`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected SSE stream to contain %s, got:\n%s", want, body)
		}
	}
}

func TestDefaultMarkdownMediaModePreservesUpstreamBehavior(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c_md",
				RID:             "r_md",
				AnsweredModelID: testModel.ModelID,
				Frames: []gemini.Frame{
					{
						RCID:            "rc_md",
						Text:            "Here it is",
						Done:            true,
						AnsweredModelID: testModel.ModelID,
						GeneratedImages: []gemini.GeneratedImage{
							{URL: "https://lh3.googleusercontent.com/gg-dl/img2", Title: "Dog"},
						},
					},
				},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_md", RID: "r_md"}, nil
		},
	}

	w := postChatWithSession(t, srv, "audit", "", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "draw a dog"}},
	})
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Download Image (Dog)") {
		t.Fatalf("default markdown mode should append markdown media link, got:\n%s", w.Body.String())
	}
}

func TestMultimodalAttachmentExtractionAndUploadKinds(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte("fake-bytes"))
	msgs := []map[string]any{
		{
			"role": "user",
			"content": []any{
				map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": b64, "format": "ogg", "filename": "voice.ogg"}},
				map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + b64, "filename": "clip.mp4"}},
				map[string]any{"type": "file", "file": map[string]any{"file_data": "data:application/pdf;base64," + b64, "filename": "doc.pdf"}},
				map[string]any{"type": "text", "text": "analyze all"},
			},
		},
	}
	atts := prompt.ExtractImageParts(msgs)
	if len(atts) != 3 {
		t.Fatalf("expected 3 multimodal attachments, got %d: %+v", len(atts), atts)
	}
	if atts[0].ContentType != "audio/ogg" || atts[0].Filename != "voice.ogg" {
		t.Fatalf("unexpected audio part: %+v", atts[0])
	}
	if atts[1].ContentType != "video/mp4" || atts[1].Filename != "clip.mp4" {
		t.Fatalf("unexpected video part: %+v", atts[1])
	}
	if atts[2].ContentType != "application/pdf" || atts[2].Filename != "doc.pdf" {
		t.Fatalf("unexpected file part: %+v", atts[2])
	}

	ac := gemini.NewAccountClient("acct", "", "", nil, nil)
	innerJSON, _, _ := ac.BuildInnerRequest("analyze all", gemini.StreamOptions{
		Files: []gemini.UploadedFile{
			{Path: "/contrib_service/a", Filename: "voice.ogg", MimeType: "audio/ogg"},
			{Path: "/contrib_service/v", Filename: "clip.mp4", MimeType: "video/mp4"},
			{Path: "/contrib_service/d", Filename: "doc.pdf", MimeType: "application/pdf"},
		},
	})
	var inner []any
	if err := json.Unmarshal([]byte(innerJSON), &inner); err != nil {
		t.Fatalf("unmarshal inner: %v", err)
	}
	files := inner[0].([]any)[3].([]any)
	wantKinds := []float64{4, 2, 3}
	for i, wantKind := range wantKinds {
		entry := files[i].([]any)
		meta := entry[0].([]any)
		if got := meta[1].(float64); got != wantKind {
			t.Fatalf("file %d kind = %v, want %v (entry=%v)", i, got, wantKind, entry)
		}
	}
}

func TestFailureReplyInner31TriggersRetry(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	calls := 0
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			calls++
			if calls == 1 {
				_ = onFrame(&gemini.LineParseResult{
					CID:             "c_err",
					RID:             "r_err",
					FailureReply:    true,
					AnsweredModelID: testModel.ModelID,
					Frames:          []gemini.Frame{{RCID: "rc_1", Text: "出了点问题，请稍后重试。", Done: true, AnsweredModelID: testModel.ModelID}},
				})
				return &gemini.StreamResponse{Status: 200, CID: "c_err", RID: "r_err"}, nil
			}
			return emitSingleTurn("c_ok", "r_ok", "rc_ok", "ctx_ok", "recovered")(ctx, p, opts, onFrame)
		},
	}

	w := postChatWithSession(t, srv, "audit", "", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if w.Code != 200 || calls != 2 || !strings.Contains(w.Body.String(), "recovered") {
		t.Fatalf("expected inner[31] failure reply to retry and recover, code=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
}

func TestActionStatusIconTemplateAndQueuedOrder(t *testing.T) {
	// Non-placeholder status_template is omitted; placeholder template and provider pass through.
	if p := buildActionStatusPayload(&gemini.ActionStatus{
		ToolID:         "web_search",
		BranchTitle:    "{tool_logo_placeholder} Searching web",
		StatusTemplate: "plain text without logo placeholder",
	}); p["source_type"] != "web_search" || p["phase"] != "searching" || p["progress_detail"] != "Searching web" || p["status_template"] != nil {
		t.Fatalf("unexpected web_search payload: %+v", p)
	}

	// WebChannel Google Search action uses ToolID="google", ToolTitle="Google Search",
	// StatusTemplate="Searching the web" (no placeholder) and maps to web_search/searching.
	if p := buildActionStatusPayload(&gemini.ActionStatus{
		ToolID:         "google",
		ToolTitle:      "Google Search",
		StatusTemplate: "Searching the web",
	}); p["source_type"] != "web_search" || p["phase"] != "searching" || p["provider"] != "google" || p["progress_detail"] != "Searching the web" || p["status_template"] != nil {
		t.Fatalf("unexpected webchannel google search payload: %+v", p)
	}

	srv, acct := newTestHarness(false, true)
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			_ = onFrame(&gemini.LineParseResult{
				Action: &gemini.ActionStatus{
					ToolID:         "youtube_tool",
					ToolTitle:      "YouTube",
					StatusTemplate: "{tool_logo_placeholder} Searching {tool_name_placeholder}",
				},
			})
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c_act",
				RID:             "r_act",
				AnsweredModelID: testModel.ModelID,
				Action:          &gemini.ActionStatus{ThinkingTitle: "Reviewing results"},
				Frames:          []gemini.Frame{{RCID: "rc_1", Text: "Done", Done: true, AnsweredModelID: testModel.ModelID}},
			})
			return &gemini.StreamResponse{Status: 200, CID: "c_act", RID: "r_act"}, nil
		},
	}
	raw, _ := json.Marshal(map[string]any{
		"model":    testModel.ModelName,
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "find video"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer audit")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)

	body := w.Body.String()
	ytIdx := strings.Index(body, `"provider":"youtube_tool"`)
	tmplIdx := strings.Index(body, `"status_template":"{tool_logo_placeholder} Searching YouTube"`)
	thinkIdx := strings.Index(body, `"progress_detail":"Reviewing results"`)
	if ytIdx < 0 || tmplIdx < 0 || thinkIdx < 0 || ytIdx >= thinkIdx {
		t.Fatalf("expected queued youtube_tool icon action before thinking action, got:\n%s", body)
	}
}

func TestMediaToolActiveBlocksRetryAndPreservesSessionBinding(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	calls := 0
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			calls++
			if calls == 1 {
				return emitSingleTurn("c_prev", "r_prev", "rc_prev", "ctx_prev", "hello")(ctx, p, opts, onFrame)
			}
			_ = onFrame(&gemini.LineParseResult{
				CID:             "c_prev",
				RID:             "r_cur",
				MediaToolActive: true,
			})
			return &gemini.StreamResponse{Status: 200, Empty: true, CID: "c_prev", RID: "r_cur"}, nil
		},
	}

	w1 := postChatWithSession(t, srv, "audit", "sess_media", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if w1.Code != 200 || srv.sessionBindingLen() != 1 {
		t.Fatalf("turn 1 failed: code=%d bindings=%d", w1.Code, srv.sessionBindingLen())
	}

	w2 := postChatWithSession(t, srv, "audit", "sess_media", map[string]any{
		"model": testModel.ModelName,
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "content": "hello"},
			map[string]any{"role": "user", "content": "generate a video"},
		},
	})
	if calls != 2 {
		t.Fatalf("expected mediaToolUsed to prevent new-chat retry on turn 2, got calls=%d code=%d", calls, w2.Code)
	}
	if srv.sessionBindingLen() != 1 {
		t.Fatalf("expected session binding to be preserved when mediaToolUsed=true, got %d", srv.sessionBindingLen())
	}
}

func TestInvalidMediaModeHeaderReturns400AndRemoteMultimodalFetch(t *testing.T) {
	srv, _ := newTestHarness(false, true)
	raw, _ := json.Marshal(map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer audit")
	req.Header.Set("X-GSB-Media-Mode", "bogus")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("expected 400 for invalid X-GSB-Media-Mode, got %d: %s", w.Code, w.Body.String())
	}

	t.Setenv("BRIDGE_ALLOW_PRIVATE_IMAGE_URLS", "1")
	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.7 test"))
	}))
	defer mediaSrv.Close()
	att, err := prompt.FetchRemoteAttachment(context.Background(), mediaSrv.URL+"/doc.pdf", "application/octet-stream", "doc.pdf", 0)
	if err != nil || att == nil || att.ContentType != "application/pdf" || att.Filename != "doc.pdf" {
		t.Fatalf("expected remote PDF attachment to succeed, got att=%+v err=%v", att, err)
	}
}

func TestBuildActionStatusPayloadToolTemplateAndAudioMIME(t *testing.T) {
	toolPayload := buildActionStatusPayload(&gemini.ActionStatus{
		ToolID:         "skills",
		ToolTitle:      "Skills",
		ThinkingTitle:  "Recalling user preferences",
		StatusTemplate: "{tool_logo_placeholder} Using Skills",
	})
	if toolPayload == nil {
		t.Fatalf("expected non-nil payload for skills tool frame")
	}
	if got := toolPayload["source_type"]; got != "tool_progress" {
		t.Fatalf("expected source_type=tool_progress for tool frame with status_template, got %v", got)
	}
	if got := toolPayload["provider"]; got != "skills" {
		t.Fatalf("expected provider=skills, got %v", got)
	}
	if got := toolPayload["status_template"]; got != "{tool_logo_placeholder} Using Skills" {
		t.Fatalf("expected status_template preserved, got %v", got)
	}
	if got := toolPayload["progress_detail"]; got != "Recalling user preferences" {
		t.Fatalf("expected progress_detail preserved, got %v", got)
	}

	thinkingPayload := buildActionStatusPayload(&gemini.ActionStatus{
		ThinkingTitle: "Analyzing the question",
	})
	if thinkingPayload == nil || thinkingPayload["source_type"] != "thinking_progress" {
		t.Fatalf("expected thinking_progress for pure thinking frame, got %+v", thinkingPayload)
	}

	for _, ct := range []string{"audio/mpeg", "audio/mp4", "audio/wav", "audio/ogg"} {
		if got := safeMediaContentType([]byte("dummy"), ct); got != ct {
			t.Fatalf("expected safeMediaContentType(%q) == %q, got %q", ct, ct, got)
		}
	}
	if got := safeMediaContentType([]byte("<html></html>"), "text/html"); got != "application/octet-stream" {
		t.Fatalf("expected text/html downgraded to application/octet-stream, got %q", got)
	}
}

func TestEntityCardsExtensionAndMarkdownFallback(t *testing.T) {
	shopURL := "https://google.com/search?q=Serving+spoon&ibp=oshop"
	card := gemini.EntityCard{
		EntityID:   "11021097002740021797",
		EntityType: "product",
		Title:      "Prada Serving Spoon - Gold/silver",
		URL:        shopURL,
		Price:      "$170.00",
		Brand:      "Prada",
	}

	makeSrv := func() *Server {
		srv, acct := newTestHarness(false, true)
		acct.Client = &mockUpstream{
			streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
				_ = onFrame(&gemini.LineParseResult{
					CID:             "c_ec",
					RID:             "r_ec",
					AnsweredModelID: testModel.ModelID,
					EntityCards:     []gemini.EntityCard{card},
					Frames: []gemini.Frame{
						{
							RCID:            "rc_ec",
							Text:            "这就是那把 Prada Serving Spoon。",
							Done:            true,
							AnsweredModelID: testModel.ModelID,
							EntityCards:     []gemini.EntityCard{card},
						},
					},
				})
				return &gemini.StreamResponse{Status: 200, CID: "c_ec", RID: "r_ec", EntityCards: []gemini.EntityCard{card}}, nil
			},
		}
		return srv
	}

	t.Run("structured_mode_emits_x_gemini_entity_cards_without_markdown_footer", func(t *testing.T) {
		srv := makeSrv()
		raw, _ := json.Marshal(map[string]any{
			"model":    testModel.ModelName,
			"stream":   true,
			"messages": []any{map[string]any{"role": "user", "content": "prada spoon"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer audit")
		req.Header.Set("X-GSB-Media-Mode", "structured")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		body := w.Body.String()
		for _, want := range []string{`"x_gemini_entity_cards"`, `"11021097002740021797"`, `"$170.00"`, `"Prada Serving Spoon - Gold/silver"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %s in SSE:\n%s", want, body)
			}
		}
		if strings.Contains(body, "[Prada Serving Spoon - Gold/silver](") {
			t.Fatalf("structured mode must not append markdown link footer, got:\n%s", body)
		}
	})

	t.Run("markdown_mode_appends_clickable_link_and_nonstream_includes_extension", func(t *testing.T) {
		srv := makeSrv()
		raw, _ := json.Marshal(map[string]any{
			"model":    testModel.ModelName,
			"stream":   false,
			"messages": []any{map[string]any{"role": "user", "content": "prada spoon"}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer audit")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var parsed struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			EntityCards []map[string]any `json:"x_gemini_entity_cards"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &parsed); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if len(parsed.Choices) == 0 || !strings.Contains(parsed.Choices[0].Message.Content, "[Prada Serving Spoon - Gold/silver]("+shopURL+") ($170.00)") {
			t.Fatalf("expected markdown fallback link in default mode, got: %q", w.Body.String())
		}
		if len(parsed.EntityCards) != 1 || parsed.EntityCards[0]["entity_id"] != "11021097002740021797" {
			t.Fatalf("expected x_gemini_entity_cards in non-stream payload, got: %+v", parsed.EntityCards)
		}
	})
}
