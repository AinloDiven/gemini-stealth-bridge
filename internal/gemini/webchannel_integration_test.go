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
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/cookies"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proof"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

func TestAccountClientTransportOptionsAndPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acct_wc.json")

	ac := NewAccountClient("acct_wc", "SAPISID=sap1; __Secure-1PSID=p1", "", nil, nil)
	if ac.TransportMode() != "streamgenerate" {
		t.Fatalf("default TransportMode = %q, want streamgenerate", ac.TransportMode())
	}
	if ac.CookieOwner() != "gsb" || ac.ExternalCookieOwner() {
		t.Fatalf("default CookieOwner = %q (external=%v), want gsb/false", ac.CookieOwner(), ac.ExternalCookieOwner())
	}

	// "auto" with non-empty waaProofURL resolves to "external".
	ac.SetTransportOptions("webchannel", "http://127.0.0.1:20136/", "")
	if ac.TransportMode() != "webchannel" || ac.WaaProofURL() != "http://127.0.0.1:20136" {
		t.Fatalf("unexpected transport options: mode=%q url=%q", ac.TransportMode(), ac.WaaProofURL())
	}
	if ac.CookieOwner() != "external" || !ac.ExternalCookieOwner() {
		t.Fatalf("expected auto + waaProofURL -> external, got %q", ac.CookieOwner())
	}

	// Explicit "gsb" overrides "auto" even when waaProofURL is set.
	ac.SetTransportOptions("webchannel", "http://127.0.0.1:20136", "gsb")
	if ac.CookieOwner() != "gsb" || ac.ExternalCookieOwner() {
		t.Fatalf("expected explicit gsb cookie owner, got %q", ac.CookieOwner())
	}

	// Explicit "external" persisted via SetFileTransportOptions + SaveToFile / LoadAccountFromFile.
	ac.SetFileTransportOptions("webchannel", "http://127.0.0.1:20136", "external")
	ac.SaveToFile(path)

	reloaded, err := LoadAccountFromFile(path, nil, nil)
	if err != nil {
		t.Fatalf("LoadAccountFromFile: %v", err)
	}
	if reloaded.TransportMode() != "webchannel" || reloaded.WaaProofURL() != "http://127.0.0.1:20136" || !reloaded.ExternalCookieOwner() {
		t.Fatalf("reloaded transport mismatch: mode=%q url=%q ext=%v", reloaded.TransportMode(), reloaded.WaaProofURL(), reloaded.ExternalCookieOwner())
	}

	// Switching back to streamgenerate + gsb via SetFileTransportOptions persists cleanly.
	reloaded.SetFileTransportOptions("streamgenerate", "", "gsb")
	reloaded.SaveToFile(path)
	reloaded2, err := LoadAccountFromFile(path, nil, nil)
	if err != nil {
		t.Fatalf("LoadAccountFromFile #2: %v", err)
	}
	if reloaded2.TransportMode() != "streamgenerate" || reloaded2.CookieOwner() != "gsb" {
		t.Fatalf("expected persisted switch back to streamgenerate/gsb, got mode=%q owner=%q", reloaded2.TransportMode(), reloaded2.CookieOwner())
	}
}

func TestWebChannelBootstrapWIZTokensAndFallbackModels(t *testing.T) {
	var rotateCalls atomic.Int32
	var appHTML string

	doer := &stubGeminiDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "RotateCookies"):
				rotateCalls.Add(1)
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(appHTML)),
				}, nil
			default:
				return &fhttp.Response{StatusCode: 404, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		},
	}

	pool := transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 2})
	defer pool.Reset()

	// 1. WebChannel bootstrap succeeds without SNlM0e when d2zJAe + PI9WOb + cfb2h are present.
	appHTML = `{"QrtxK":"2","d2zJAe":"AIzaPageKey","PI9WOb":"ServerTokVal","cfb2h":"boq_gemini_20261230","FdrFJe":"777","oPEP7c":"wc@example.com"}`
	ac := NewAccountClient("wc_no_snlm0e", "SAPISID=sap_wc; __Secure-1PSID=p1", "", pool, cookies.NewRotator())
	ac.SetTransportOptions("webchannel", "", "gsb")
	if err := ac.Bootstrap(context.Background()); err != nil {
		t.Fatalf("expected webchannel Bootstrap without SNlM0e to succeed, got %v", err)
	}
	if ac.AuthUser() != 2 || ac.Email() != "wc@example.com" {
		t.Fatalf("unexpected AuthUser=%d Email=%q", ac.AuthUser(), ac.Email())
	}

	// AvailableModels falls back to WebChannelFallbackModels when SNlM0e is empty in webchannel mode.
	modelsRes, err := ac.AvailableModels(context.Background(), true)
	if err != nil {
		t.Fatalf("AvailableModels webchannel fallback failed: %v", err)
	}
	if len(modelsRes.Models) != 4 || modelsRes.Models[1].ModelID != "56fdd199312815e2" {
		t.Fatalf("unexpected fallback models: %+v", modelsRes.Models)
	}

	// 2. Missing d2zJAe / PI9WOb fails in webchannel mode; when ExternalCookieOwner=true it does NOT call RotateCookies.
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cookies" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_wc", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "p1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_bridge", Domain: ".google.com", Path: "/"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer proofSrv.Close()

	appHTML = `<html>signed out</html>`
	acExt := NewAccountClient("wc_ext_fail", "SAPISID=sap_wc; __Secure-1PSID=p1", "", pool, cookies.NewRotator())
	acExt.SetTransportOptions("webchannel", proofSrv.URL, "external")
	err = acExt.Bootstrap(context.Background())
	var ue *transport.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 401 || ue.Code != "upstream_auth_error" {
		t.Fatalf("expected 401 upstream_auth_error, got %v", err)
	}
	if rotateCalls.Load() != 0 {
		t.Fatalf("expected 0 RotateCookies calls under ExternalCookieOwner, got %d", rotateCalls.Load())
	}

	// 3. StreamGenerate mode still requires SNlM0e even if d2zJAe + PI9WOb are present.
	appHTML = `{"QrtxK":"0","d2zJAe":"AIzaPageKey","PI9WOb":"ServerTokVal","cfb2h":"boq_gemini_20261230"}`
	acSG := NewAccountClient("sg_no_snlm0e", "SAPISID=sap_wc; __Secure-1PSID=p1", "", pool, cookies.NewRotator())
	acSG.SetTransportOptions("streamgenerate", "", "gsb")
	err = acSG.Bootstrap(context.Background())
	if !errors.As(err, &ue) || ue.StatusCode != 401 {
		t.Fatalf("expected streamgenerate Bootstrap without SNlM0e to fail with 401, got %v", err)
	}
}

func TestSingleCookieOwnerSyncGuardAndSetCookieStrip(t *testing.T) {
	var (
		mu             sync.Mutex
		bridgeCookies  []proof.Cookie
		rotatePostHits atomic.Int32
		otAQ7bHits     atomic.Int32
	)
	bridgeCookies = []proof.Cookie{
		{Name: "SAPISID", Value: "sap_a", Domain: ".google.com", Path: "/"},
		{Name: "__Secure-1PSID", Value: "psid_a", Domain: ".google.com", Path: "/"},
		{Name: "__Secure-1PSIDTS", Value: "ts_v1", Domain: ".google.com", Path: "/"},
		{Name: "__Secure-3PSIDTS", Value: "ts3_v1", Domain: ".google.com", Path: "/"},
	}

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cookies" {
			mu.Lock()
			ck := append([]proof.Cookie(nil), bridgeCookies...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"cookies": ck})
			return
		}
		http.NotFound(w, r)
	}))
	defer proofSrv.Close()

	doer := &stubGeminiDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "RotateCookies"):
				rotatePostHits.Add(1)
				return &fhttp.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("should not be called"))}, nil
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header: fhttp.Header{
						"Set-Cookie": []string{
							"__Secure-1PSIDTS=spoof_from_gemini; Path=/; Secure",
							"__Secure-3PSIDTS=spoof3_from_gemini; Path=/; Secure",
							"SIDCC=sidcc_from_gemini; Path=/; Secure",
						},
					},
					Body: io.NopCloser(strings.NewReader(`{"SNlM0e":"at_1","d2zJAe":"AIzaKey","PI9WOb":"SrvTok","cfb2h":"boq_1","FdrFJe":"111"}`)),
				}, nil
			case strings.Contains(u, "otAQ7b"):
				otAQ7bHits.Add(1)
				// HAR-like otAQ7b entry with md[5] AND md[6] alt model IDs
				inner := `[1,null,false,null,null,null,true,null,null,null,null,null,false,false,null,[["8c46e95b1a07cecc","Auto","Adapts to your needs",null,2,null,null,false,"",1,"Auto","Auto","Adapts to your needs",null,null,false,"",6],["56fdd199312815e2","Helium","Helium",null,2,null,null,true,"Helium4p0",20,"Helium","Everyday help","Helium",null,null,true,"Helium4p0",1],["e6fa609c3fa255c0","Neon","Neon",null,2,["95a4c0abcba24364"],["9d8ca3786ebdfbea","95a4c0abcba24364"],false,"",4,"Neon","Deeper analysis","Neon",null,null,false,"",3]],[8],[2]]`
				esc, _ := marshalJSONString(inner)
				body := ")]}'\n\n" + `[["wrb.fr","otAQ7b",` + esc + `]]` + "\n"
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			default:
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
			}
		},
	}

	pool := transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 2})
	defer pool.Reset()

	credPath := filepath.Join(t.TempDir(), "ext_acct.json")

	// Empty initial cookies -> Bootstrap seeds from GET /cookies and strips PSIDTS from gemini.google.com Set-Cookie.
	ac := NewAccountClient("ext_acct", "", credPath, pool, cookies.NewRotator())
	ac.SetTransportOptions("webchannel", proofSrv.URL, "external")
	if err := ac.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap seed failed: %v", err)
	}
	hdr := ac.CookieHeader()
	if !strings.Contains(hdr, "__Secure-1PSIDTS=ts_v1") || !strings.Contains(hdr, "__Secure-3PSIDTS=ts3_v1") {
		t.Fatalf("expected bridge TS cookies preserved, got %q", hdr)
	}
	if strings.Contains(hdr, "spoof_from_gemini") || strings.Contains(hdr, "spoof3_from_gemini") {
		t.Fatalf("external owner TS cookies must not be overwritten by Set-Cookie: %q", hdr)
	}
	if !strings.Contains(hdr, "SIDCC=sidcc_from_gemini") {
		t.Fatalf("expected non-TS Set-Cookie SIDCC absorbed, got %q", hdr)
	}

	// AvailableModels parses md[5]/md[6] AltModelIDs cleanly.
	modRes, err := ac.AvailableModels(context.Background(), true)
	if err != nil {
		t.Fatalf("AvailableModels failed: %v", err)
	}
	if len(modRes.Models) != 3 || len(modRes.Models[2].AltModelIDs) != 2 {
		t.Fatalf("expected Neon with 2 deduplicated AltModelIDs, got %+v", modRes.Models)
	}
	if !MatchesModel(modRes.Models[2], "gemini-4-neon") || !MatchesModel(modRes.Models[2], "gemini-4-argon") {
		t.Fatalf("expected live otAQ7b Neon to match gemini-4-neon and gemini-4-argon, got aliases=%v", modRes.Models[2].Aliases)
	}

	// RotateCookies yields to external owner: no RotateCookies POST, returns Rotated=false when unchanged.
	rot1, err := ac.RotateCookies(context.Background())
	if err != nil || rot1.Status != 200 || rot1.Rotated {
		t.Fatalf("expected clean no-op RotateResult, got %+v err=%v", rot1, err)
	}
	if rotatePostHits.Load() != 0 {
		t.Fatalf("RotateCookies hit accounts.google.com under external owner!")
	}

	// Bridge rotates TS cookies -> RotateCookies syncs and invalidates cached WIZ tokens.
	mu.Lock()
	bridgeCookies[2].Value = "ts_v2"
	bridgeCookies[3].Value = "ts3_v2"
	mu.Unlock()
	rot2, err := ac.RotateCookies(context.Background())
	if err != nil || !rot2.Rotated || !strings.Contains(rot2.CookieHeader, "__Secure-1PSIDTS=ts_v2") {
		t.Fatalf("expected synced rotation ts_v2, got %+v err=%v", rot2, err)
	}
	ac.mu.RLock()
	clearedTokens := ac.at == "" && ac.pageAPIKey == "" && ac.serverToken == ""
	ac.mu.RUnlock()
	if !clearedTokens {
		t.Fatal("expected cached WIZ tokens cleared when bridge cookies changed")
	}

	// Cross-account SAPISID guard: if bridge switches to another Google account, reject with 401 cookie_owner_mismatch.
	mu.Lock()
	bridgeCookies[0].Value = "sap_other_account"
	mu.Unlock()
	_, err = ac.RotateCookies(context.Background())
	var ue *transport.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 401 || ue.Code != "cookie_owner_mismatch" {
		t.Fatalf("expected 401 cookie_owner_mismatch, got %v", err)
	}
	if cookies.ExtractSAPISID(ac.CookieHeader()) != "sap_a" {
		t.Fatalf("cookieHeader was overwritten despite mismatch! got %q", ac.CookieHeader())
	}
}

func TestWebChannelEndToEndIntegrationAndTransportToggle(t *testing.T) {
	var (
		mu                  sync.Mutex
		proofReqs           []proof.ProofRequest
		sawUpload           bool
		sawProcessSession   bool
		sawStreamGenerate   bool
		sawF72Continuation  bool
		sawAuthHeaders      bool
		turnCounter         int
	)

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cookies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_e2e", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "p1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts1", Domain: ".google.com", Path: "/"},
				},
			})
		case "/proof":
			var req proof.ProofRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			proofReqs = append(proofReqs, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(proof.Proof{
				Proof: "!e2e-proof",
				Salt:  "0123456789abcdef0123456789abcdef",
				Text:  req.Prompt,
				QH:    "qh",
				Len:   len(req.Prompt),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer proofSrv.Close()

	b64 := base64.StdEncoding.EncodeToString

	doer := &stubGeminiDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			q := req.URL.Query()
			var rawBody []byte
			if req.Body != nil {
				rawBody, _ = io.ReadAll(req.Body)
			}
			bodyStr := string(rawBody)

			switch {
			case strings.Contains(u, "push.clients6.google.com/upload/"):
				mu.Lock()
				sawUpload = true
				mu.Unlock()
				cmd := req.Header.Get("X-Goog-Upload-Command")
				if cmd == "" {
					for k, vals := range req.Header {
						if strings.EqualFold(k, "x-goog-upload-command") && len(vals) > 0 {
							cmd = vals[0]
							break
						}
					}
				}
				if strings.EqualFold(cmd, "start") {
					return &fhttp.Response{
						StatusCode: 200,
						Header: fhttp.Header{
							"X-Goog-Upload-Status": []string{"active"},
							"X-Goog-Upload-Url":    []string{"https://push.clients6.google.com/upload/?upload_id=TEST_UP_1&upload_protocol=resumable"},
						},
						Body: io.NopCloser(strings.NewReader("")),
					}, nil
				}
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{"X-Goog-Upload-Status": []string{"final"}},
					Body:       io.NopCloser(strings.NewReader("/contrib_service/ttl_1d/wc_uploaded_img_1")),
				}, nil
			case strings.Contains(u, "content-push.googleapis.com"):
				mu.Lock()
				sawUpload = true
				mu.Unlock()
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader("/contrib_service/ttl_1d/fallback_1"))}, nil
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"QrtxK":"0","d2zJAe":"AIzaE2EKey","PI9WOb":"SrvE2ETok","cfb2h":"boq_e2e","FdrFJe":"555","SNlM0e":"at_e2e"}`)),
				}, nil
			case strings.Contains(u, "StreamGenerate"):
				mu.Lock()
				sawStreamGenerate = true
				mu.Unlock()
				inner := `[null,["c_sg","r_sg"],null,null,[["rc_sg",["StreamGenerate reply"],null,null,null,null,null,null,[2]]],{"40":"56fdd199312815e2","43":"Helium"}]`
				esc, _ := marshalJSONString(inner)
				body := ")]}'\n\n" + `[["wrb.fr",null,` + esc + `]]` + "\n"
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			case strings.Contains(u, "/v1/processSession"):
				mu.Lock()
				sawProcessSession = true
				mu.Unlock()
				switch {
				case q.Get("CVER") == "22":
					hh := q.Get("$httpHeaders")
					if strings.Contains(hh, "Authorization:SAPISIDHASH ") &&
						strings.Contains(hh, "X-Goog-Api-Key:AIzaE2EKey") &&
						strings.Contains(hh, "X-Server-Token:SrvE2ETok") &&
						strings.Contains(hh, "X-Goog-AuthUser:0") {
						mu.Lock()
						sawAuthHeaders = true
						mu.Unlock()
					}
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-E2E"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-E2E"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					mu.Lock()
					turnCounter++
					curTurn := turnCounter
					mu.Unlock()
					var body string
					if curTurn == 1 {
						f1 := b64(encodeTestWebChannelPayload("c_wc1", "r_wc1", "rc_wc1", "WebChannel turn 1", "Thought 1", "Aw_TOK_1", "", "56fdd199312815e2", "Helium", 2, false, nil))
						body = wrapWebChannelFrame(1, f1)
					} else {
						replayed := b64(encodeTestWebChannelPayload("c_wc1", "r_wc1", "rc_wc1", "WebChannel turn 1", "", "", "", "", "", 2, false, nil))
						f2 := b64(encodeTestWebChannelPayload("c_wc1", "r_wc2", "rc_wc2", "WebChannel turn 2", "", "Aw_TOK_2", "", "e6fa609c3fa255c0", "Neon", 2, false, nil))
						body = wrapWebChannelFrame(1, replayed) + wrapWebChannelFrame(2, f2)
					}
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
				case strings.Contains(bodyStr, "ofs=0"):
					vals, _ := url.ParseQuery(bodyStr)
					cfgRaw, _ := base64.StdEncoding.DecodeString(vals.Get("req0___data__"))
					if top, err := proto.Decode(cfgRaw); err == nil {
						if f1, ok, _ := proto.SubMessage(top, 1); ok {
							if f8, ok, _ := proto.SubMessage(f1, 8); ok {
								if f5, ok, _ := proto.SubMessage(f8, 5); ok {
									if leaves, ok, _ := proto.SubMessage(f5, 1); ok {
										if f72, ok, _ := proto.SubMessage(leaves, 72); ok {
											c1, _ := proto.Get(f72, 1)
											c8, _ := proto.Get(f72, 8)
											if string(c1.Bytes) == "c_wc1" && string(c8.Bytes) == "Aw_TOK_1" {
												mu.Lock()
												sawF72Continuation = true
												mu.Unlock()
											}
										}
									}
								}
							}
						}
					}
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			default:
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		},
	}

	pool := transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 2})
	defer pool.Reset()

	ac := NewAccountClient("e2e_acct", "", "", pool, cookies.NewRotator())
	ac.SetTransportOptions("webchannel", proofSrv.URL, "external")

	// 1. UploadFile in webchannel mode uses Scotty resumable upload and returns /contrib_service/... path.
	uploaded, upErr := ac.UploadFile(context.Background(), []byte("png-bytes"), "a.png", "image/png")
	if upErr != nil {
		t.Fatalf("expected UploadFile to succeed on webchannel via Scotty, got %v", upErr)
	}
	if !sawUpload || uploaded.Path != "/contrib_service/ttl_1d/wc_uploaded_img_1" || uploaded.MimeType != "image/png" {
		t.Fatalf("unexpected uploaded file: %+v sawUpload=%v", uploaded, sawUpload)
	}

	// 2. Turn 1 over WebChannel (with uploaded attachment).
	model := &ModelInfo{ModelID: "56fdd199312815e2", ModelName: "gemini-helium", ModelNumber: 1, Capacity: 2}
	var turn1Tok string
	resp1, err := ac.StreamGenerateLive(context.Background(), "hello turn 1", StreamOptions{
		Model:         model,
		ThinkingLevel: 4,
		Files:         []UploadedFile{uploaded},
	}, func(u *LineParseResult) error {
		if u.ContextToken != "" {
			turn1Tok = u.ContextToken
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Turn 1 StreamGenerateLive failed: %v", err)
	}
	if !sawProcessSession || !sawAuthHeaders || resp1.Body != "WebChannel turn 1" || resp1.CID != "c_wc1" || resp1.RID != "r_wc1" || turn1Tok != "Aw_TOK_1" {
		t.Fatalf("unexpected Turn 1 result: resp=%+v tok=%q ps=%v auth=%v", resp1, turn1Tok, sawProcessSession, sawAuthHeaders)
	}

	// 3. Turn 2 continuation + RefreshProof=true.
	resp2, err := ac.StreamGenerateLive(context.Background(), "hello turn 2", StreamOptions{
		Model:         &ModelInfo{ModelID: "e6fa609c3fa255c0", ModelName: "gemini-neon", ModelNumber: 3, Capacity: 2},
		ThinkingLevel: 2,
		Metadata:      BuildContinuationMetadata(resp1.CID, resp1.RID, "rc_wc1", turn1Tok),
		Turn:          1,
		RefreshProof:  true,
	}, nil)
	if err != nil {
		t.Fatalf("Turn 2 StreamGenerateLive failed: %v", err)
	}
	if !sawF72Continuation || resp2.Body != "WebChannel turn 2" || resp2.RID != "r_wc2" {
		t.Fatalf("unexpected Turn 2 result: resp=%+v f72=%v", resp2, sawF72Continuation)
	}
	mu.Lock()
	if len(proofReqs) != 2 || proofReqs[0].Refresh || !proofReqs[1].Refresh {
		t.Fatalf("expected proofReqs[0].Refresh=false and proofReqs[1].Refresh=true, got %+v", proofReqs)
	}
	mu.Unlock()

	// 4. Toggle back to streamgenerate -> routes to StreamGenerate endpoint.
	ac.SetTransportOptions("streamgenerate", "", "gsb")
	var sgText string
	respSG, err := ac.StreamGenerateLive(context.Background(), "hello sg", StreamOptions{Model: model}, func(u *LineParseResult) error {
		for _, f := range u.Frames {
			if f.Text != "" {
				sgText = f.Text
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("StreamGenerate fallback failed: %v", err)
	}
	if !sawStreamGenerate || respSG.Status != 200 || sgText != "StreamGenerate reply" {
		t.Fatalf("expected StreamGenerate route, got resp=%+v sgText=%q sawSG=%v", respSG, sgText, sawStreamGenerate)
	}

	// 5. WebChannel mode with no proof URL -> 503 proof_unavailable.
	var ue *transport.UpstreamError
	ac.SetTransportOptions("webchannel", "", "gsb")
	_, noProofErr := ac.StreamGenerateLive(context.Background(), "hello", StreamOptions{Model: model}, nil)
	if !errors.As(noProofErr, &ue) || ue.StatusCode != 503 || ue.Code != "proof_unavailable" {
		t.Fatalf("expected 503 proof_unavailable when proofClient==nil, got %v", noProofErr)
	}
}
