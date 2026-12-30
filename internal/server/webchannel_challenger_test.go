package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

func TestWebChannelCookieOwnerMismatchMidFlightOnDiskAccount(t *testing.T) {
	var bridgeSAPISID atomic.Value
	bridgeSAPISID.Store("sap_disk_owner")

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cookies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: bridgeSAPISID.Load().(string), Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_1", Domain: ".google.com", Path: "/"},
				},
			})
		case "/proof":
			_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "!p", Salt: "0123456789abcdef0123456789abcdef", Text: "hi"})
		}
	}))
	defer proofSrv.Close()

	b64 := base64.StdEncoding.EncodeToString
	doer := &stubServerDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			q := req.URL.Query()
			switch {
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"QrtxK":"0","d2zJAe":"AIzaM","PI9WOb":"SrvM","cfb2h":"boq_m","FdrFJe":"1","SNlM0e":"at_m"}`)),
				}, nil
			case strings.Contains(u, "otAQ7b"):
				inner := `[1,null,false,null,null,null,true,null,null,null,null,null,false,false,null,[["56fdd199312815e2","Helium","Helium",null,2,null,null,true,"Helium4p0",20,"Helium","Everyday help","4 Hydrogen",null,null,true,"Helium4p0",1]],[8],[2]]`
				esc, _ := json.Marshal(inner)
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(")]}'\n\n" + `[["wrb.fr","otAQ7b",` + string(esc) + `]]` + "\n"))}, nil
			case strings.Contains(u, "/v1/processSession"):
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-M"}},
						Body:       io.NopCloser(strings.NewReader(wrapWCFrame(0, "c", "SID-M"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					pl := b64(encodeWCTestPayload("c_m", "r_m", "rc_m", "ok", "", "Aw_M", "", "56fdd199312815e2", "Helium", true))
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(wrapWCFrame(1, pl)))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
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

	acctPath := filepath.Join(cfg.AccountsDir, "disk1.json")
	if _, err := cookies.SaveCredentialFile(acctPath, cookies.CredentialFile{
		Name: "disk1", Email: "disk1@example.com",
		Cookies: "SAPISID=sap_disk_owner; __Secure-1PSID=psid_1",
	}); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg)
	srv.Pool = transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 2})
	t.Cleanup(func() {
		srv.FlushSessionCacheNow()
		srv.Pool.Reset()
	})
	if n := srv.LoadCredentials(); n != 1 {
		t.Fatalf("expected 1 loaded account, got %d", n)
	}

	// Turn 1 succeeds with matching SAPISID.
	rec1 := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model":    "gemini-4-hydrogen",
		"messages": []any{map[string]any{"role": "user", "content": "turn 1"}},
	})
	if rec1.Code != 200 {
		t.Fatalf("turn 1 failed: %d %s", rec1.Code, rec1.Body.String())
	}

	// Bridge switches to a different Google account's SAPISID mid-flight -> must reject with cookie_owner_mismatch
	// and never overwrite disk1's SAPISID.
	bridgeSAPISID.Store("sap_foreign_account")
	rec2 := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
		"model":    "gemini-4-hydrogen",
		"messages": []any{map[string]any{"role": "user", "content": "turn 2"}},
	})
	if rec2.Code != 401 || !strings.Contains(rec2.Body.String(), "cookie_owner_mismatch") {
		t.Fatalf("expected 401 cookie_owner_mismatch, got %d %s", rec2.Code, rec2.Body.String())
	}
	ac := srv.findAccountByID("disk1").Client.(*gemini.AccountClient)
	if cookies.ExtractSAPISID(ac.CookieHeader()) != "sap_disk_owner" {
		t.Fatalf("account SAPISID corrupted on mismatch: %q", ac.CookieHeader())
	}
}

func TestWebChannelConcurrentChatPatchSchedulerAndZeroRotateCookies(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	var googleRotateCalls atomic.Int32

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cookies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_race", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_race", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_race", Domain: ".google.com", Path: "/"},
				},
			})
		case "/proof":
			_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "!p_race", Salt: "0123456789abcdef0123456789abcdef", Text: "hi"})
		}
	}))
	defer proofSrv.Close()

	doer := &stubServerDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			q := req.URL.Query()
			switch {
			case strings.Contains(u, "RotateCookies"):
				googleRotateCalls.Add(1)
				return &fhttp.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("must not be called"))}, nil
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"QrtxK":"0","d2zJAe":"AIzaR","PI9WOb":"SrvR","cfb2h":"boq_r","FdrFJe":"1","SNlM0e":"at_r"}`)),
				}, nil
			case strings.Contains(u, "otAQ7b"):
				inner := `[1,null,false,null,null,null,true,null,null,null,null,null,false,false,null,[["56fdd199312815e2","Helium","Helium",null,2,null,null,true,"Helium4p0",20,"Helium","Everyday help","4 Hydrogen",null,null,true,"Helium4p0",1]],[8],[2]]`
				esc, _ := json.Marshal(inner)
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(")]}'\n\n" + `[["wrb.fr","otAQ7b",` + string(esc) + `]]` + "\n"))}, nil
			case strings.Contains(u, "/v1/processSession"):
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-R"}},
						Body:       io.NopCloser(strings.NewReader(wrapWCFrame(0, "c", "SID-R"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					pl := b64(encodeWCTestPayload("c_r", "r_r", "rc_r", "ok", "", "Aw_R", "", "56fdd199312815e2", "Helium", true))
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(wrapWCFrame(1, pl)))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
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
	cfg.MaxConcurrentPerAccount = 0
	cfg.MaxRPMPerAccount = 0
	cfg.RotateCookiesEvery = time.Minute

	if _, err := cookies.SaveCredentialFile(filepath.Join(cfg.AccountsDir, "wc_conc.json"), cookies.CredentialFile{
		Name: "wc_conc", Email: "wc_conc@example.com",
		Cookies: "SAPISID=sap_race; __Secure-1PSID=psid_race",
	}); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg)
	srv.Pool = transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 4})
	t.Cleanup(func() {
		srv.FlushSessionCacheNow()
		srv.Pool.Reset()
	})
	if n := srv.LoadCredentials(); n != 1 {
		t.Fatalf("expected 1 loaded account, got %d", n)
	}
	acct := srv.findAccountByID("wc_conc")

	start := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent chat requests
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 5; j++ {
				rec := doJSONRequest(t, srv, http.MethodPost, "/v1/chat/completions", nil, map[string]any{
					"model":    "gemini-4-hydrogen",
					"messages": []any{map[string]any{"role": "user", "content": "hi"}},
				})
				if rec.Code != 200 {
					t.Errorf("concurrent chat failed: %d %s", rec.Code, rec.Body.String())
					return
				}
			}
		}()
	}
	// Concurrent PATCH /v1/admin/config
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for j := 0; j < 10; j++ {
			rec := doJSONRequest(t, srv, http.MethodPatch, "/v1/admin/config", nil, map[string]any{
				"transport":   "webchannel",
				"waaProofUrl": proofSrv.URL,
				"cookieOwner": "external",
				"persist":     false,
			})
			if rec.Code != 200 {
				t.Errorf("concurrent PATCH failed: %d %s", rec.Code, rec.Body.String())
				return
			}
		}
	}()
	// Concurrent RunSchedulerStep + RotateCookies
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		now := time.Now().Add(24 * time.Hour)
		for j := 0; j < 10; j++ {
			acct.mu.Lock()
			acct.NextRotateAt = now.Add(-time.Minute)
			acct.mu.Unlock()
			srv.RunSchedulerStep(context.Background(), now)
			_, _ = acct.Client.RotateCookies(context.Background())
		}
	}()
	// Concurrent /health and /v1/accounts readers
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for j := 0; j < 15; j++ {
			_ = doJSONRequest(t, srv, http.MethodGet, "/health", nil, nil)
			_ = doJSONRequest(t, srv, http.MethodGet, "/v1/accounts", nil, nil)
		}
	}()

	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("deadlock in concurrent server webchannel test")
	}

	if googleRotateCalls.Load() != 0 {
		t.Fatalf("accounts.google.com/RotateCookies called %d times under ExternalCookieOwner", googleRotateCalls.Load())
	}
}

func TestWebChannelResponsesMixedPoolHistoryOffloadAndAttachments(t *testing.T) {
	srv, wcAcct, wcMock := newWebChannelTestHarness(t, "webchannel", "http://127.0.0.1:20136", "external")
	var wcFiles [][]gemini.UploadedFile
	wcMock.streamFn = func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		wcFiles = append(wcFiles, append([]gemini.UploadedFile(nil), opts.Files...))
		_ = onFrame(&gemini.LineParseResult{
			CID: "c_wc_r", RID: "r_wc_r", AnsweredModelID: "56fdd199312815e2",
			Frames: []gemini.Frame{{RCID: "rc_wc_r", Text: "wc responses ok", Done: true, AnsweredModelID: "56fdd199312815e2"}},
		})
		return &gemini.StreamResponse{Status: 200, CID: "c_wc_r", RID: "r_wc_r"}, nil
	}

	sgFailMock := &transportMockUpstream{transport: "streamgenerate", cookieOwner: "gsb"}
	sgFailMock.streamFn = func(context.Context, string, gemini.StreamOptions, func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		return nil, transport.NewUpstreamError("sg transient", 502, "upstream_transient", nil, nil)
	}
	sgAcct := &AccountState{
		ID:          "sg1",
		Email:       "sg1@example.com",
		Transport:   "streamgenerate",
		CookieOwner: "gsb",
		Models:      wcAcct.Models,
		ModelsAt:    time.Now(),
		Client:      sgFailMock,
	}
	srv.SetAccounts([]*AccountState{sgAcct, wcAcct})
	srv.UpdateCfg(func(c *config.Config) {
		c.MaxPromptChars = 210000
		c.HistoryOffload = true
	})

	bigInput := []any{
		map[string]any{"role": "user", "content": "opening turn"},
		map[string]any{"role": "assistant", "content": strings.Repeat("A", 120000)},
		map[string]any{"role": "user", "content": strings.Repeat("B", 120000)},
		map[string]any{"role": "assistant", "content": "mid ack"},
		map[string]any{"role": "user", "content": "mid question"},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "final question"},
	}

	// 1. Direct WebChannel /v1/responses HistoryOffload uploads overflow file and succeeds.
	srv.setRotateCursor("wc1")
	rec := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", nil, map[string]any{
		"model": "gemini-4-hydrogen",
		"input": bigInput,
	})
	if rec.Code != 200 || rec.Header().Get("X-GSB-Account") != "wc1" || len(wcFiles) != 1 || len(wcFiles[0]) == 0 {
		t.Fatalf("expected /v1/responses HistoryOffload to succeed on wc1 with overflow file, got code=%d acct=%q files=%v body=%s",
			rec.Code, rec.Header().Get("X-GSB-Account"), wcFiles, rec.Body.String())
	}

	// 2. If sg1 fails with overflowParts, failover seamlessly routes to wc1 with uploaded overflow file.
	srv.setRotateCursor("sg1")
	recFailover := doJSONRequest(t, srv, http.MethodPost, "/v1/responses", nil, map[string]any{
		"model": "gemini-4-hydrogen",
		"input": bigInput,
	})
	if recFailover.Code != 200 || recFailover.Header().Get("X-GSB-Account") != "wc1" || len(wcFiles) != 2 || len(wcFiles[1]) == 0 {
		t.Fatalf("expected /v1/responses overflow failover to succeed on wc1, got code=%d acct=%q files=%v body=%s",
			recFailover.Code, recFailover.Header().Get("X-GSB-Account"), wcFiles, recFailover.Body.String())
	}
}
