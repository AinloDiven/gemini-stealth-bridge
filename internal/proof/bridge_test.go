package proof

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientHealthAndRotate(t *testing.T) {
	var healthCalled, rotateCalled int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			healthCalled++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/rotate":
			rotateCalled++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":200,"wrote":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer srv.Close()

	// Trailing slash in baseURL must be normalized.
	client := NewClient(srv.URL + "/")
	if client.BaseURL != srv.URL {
		t.Fatalf("BaseURL = %q, want %q", client.BaseURL, srv.URL)
	}

	if err := client.Health(context.Background()); err != nil {
		t.Fatalf("Health: %v", err)
	}
	if err := client.Rotate(context.Background()); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if healthCalled != 1 || rotateCalled != 1 {
		t.Fatalf("unexpected call counts: health=%d rotate=%d", healthCalled, rotateCalled)
	}
}

func TestClientProofAndRefreshPayload(t *testing.T) {
	var gotReqs []ProofRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/proof" {
			http.Error(w, "wrong route", http.StatusNotFound)
			return
		}
		var req ProofRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotReqs = append(gotReqs, req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Proof{
			Proof:         "!proof_token_abc",
			Salt:          "0123456789abcdef0123456789abcdef",
			Text:          req.Prompt,
			QH:            "deadbeef",
			Len:           16,
			ChallengeHash: "hash123",
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)

	p1, err := client.Proof(context.Background(), "hello world", "", false)
	if err != nil {
		t.Fatalf("Proof 1: %v", err)
	}
	if p1.Proof != "!proof_token_abc" || p1.Salt != "0123456789abcdef0123456789abcdef" || p1.ChallengeHash != "hash123" {
		t.Fatalf("unexpected Proof 1: %+v", p1)
	}

	p2, err := client.Proof(context.Background(), "retry prompt", "customsalt", true)
	if err != nil {
		t.Fatalf("Proof 2 (refresh): %v", err)
	}
	if p2.Text != "retry prompt" {
		t.Fatalf("unexpected Proof 2 text: %q", p2.Text)
	}

	if len(gotReqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(gotReqs))
	}
	if gotReqs[0].Refresh || gotReqs[0].Salt != "" || gotReqs[0].Prompt != "hello world" {
		t.Fatalf("unexpected req 0: %+v", gotReqs[0])
	}
	if !gotReqs[1].Refresh || gotReqs[1].Salt != "customsalt" || gotReqs[1].Prompt != "retry prompt" {
		t.Fatalf("expected refresh=true and salt=customsalt on req 1, got %+v", gotReqs[1])
	}
}

func TestClientCookiesCanonicalHeaderAndFiltering(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/cookies" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"cookies": []Cookie{
				{Name: "__Secure-1PSID", Value: "psid_val", Domain: ".google.com", Path: "/", Secure: true, HTTPOnly: true},
				{Name: "SAPISID", Value: "evil_sap", Domain: ".notgoogle.com", Path: "/"},
				{Name: "SAPISID", Value: "sub_sap", Domain: "accounts.google.com", Path: "/"},
				{Name: "SAPISID", Value: "root_sap", Domain: ".google.com", Path: "/"},
				{Name: "OSID", Value: "root_osid", Domain: ".google.com", Path: "/"},
				{Name: "OSID", Value: "gem_osid", Domain: "gemini.google.com", Path: "/"},
				{Name: "SID", Value: "sid_val", Domain: ".google.com", Path: "/"},
				{Name: "__Secure-1PSIDTS", Value: "deleted", Domain: ".google.com", Path: "/"},
				{Name: "PREF", Value: "pref_val", Domain: ".google.com", Path: "/"},
			},
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	rawCookies, header, err := client.Cookies(context.Background())
	if err != nil {
		t.Fatalf("Cookies: %v", err)
	}
	if len(rawCookies) != 9 {
		t.Fatalf("expected 9 raw cookies, got %d", len(rawCookies))
	}
	wantHeader := "SID=sid_val; SAPISID=root_sap; OSID=gem_osid; __Secure-1PSID=psid_val; PREF=pref_val"
	if header != wantHeader {
		t.Fatalf("header = %q, want %q", header, wantHeader)
	}
}

func TestClientErrorCasesAndNoCookieLeakage(t *testing.T) {
	t.Run("502_error_with_snippet_and_redaction", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream failed with SAPISID=secret_sap_value __Secure-1PSID=secret_psid_value"}`))
		}))
		defer srv.Close()

		c := NewClient(srv.URL)
		if _, err := c.Proof(context.Background(), "hi", "", false); err == nil || !strings.Contains(err.Error(), "http 502") {
			t.Fatalf("expected http 502 error from Proof, got %v", err)
		}
		if _, _, err := c.Cookies(context.Background()); err == nil || !strings.Contains(err.Error(), "http 502") || strings.Contains(err.Error(), "secret_sap_value") || strings.Contains(err.Error(), "secret_psid_value") {
			t.Fatalf("expected redacted http 502 error from Cookies, got %v", err)
		}
		if err := c.Rotate(context.Background()); err == nil || !strings.Contains(err.Error(), "http 502") {
			t.Fatalf("expected http 502 error from Rotate, got %v", err)
		}
		if err := c.Health(context.Background()); err == nil || !strings.Contains(err.Error(), "http 502") {
			t.Fatalf("expected http 502 error from Health, got %v", err)
		}
	})

	t.Run("404_error", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()
		c := NewClient(srv.URL)
		if err := c.Rotate(context.Background()); err == nil || !strings.Contains(err.Error(), "http 404") {
			t.Fatalf("expected http 404 error, got %v", err)
		}
	})

	t.Run("invalid_json_and_empty_fields", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/proof":
				_, _ = w.Write([]byte(`{not-json`))
			case "/cookies":
				_, _ = w.Write([]byte(`{"cookies":[{"name":"SAPISID","value":"super_secret_cookie_val"}]`)) // truncated invalid JSON
			case "/proof-empty":
				_, _ = w.Write([]byte(`{"proof":"","salt":""}`))
			}
		}))
		defer srv.Close()

		c := NewClient(srv.URL)
		if _, err := c.Proof(context.Background(), "hi", "", false); err == nil || !strings.Contains(err.Error(), "decode response") {
			t.Fatalf("expected decode error from Proof, got %v", err)
		}
		_, _, err := c.Cookies(context.Background())
		if err == nil || !strings.Contains(err.Error(), "decode response") || strings.Contains(err.Error(), "super_secret_cookie_val") {
			t.Fatalf("Cookies decode error must not leak cookie body, got %v", err)
		}

		// Empty cookies list
		srvEmpty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cookies":
				_, _ = w.Write([]byte(`{"cookies":[]}`))
			case "/proof":
				_, _ = w.Write([]byte(`{"proof":"","salt":""}`))
			}
		}))
		defer srvEmpty.Close()
		ce := NewClient(srvEmpty.URL)
		if _, _, err := ce.Cookies(context.Background()); err == nil || !strings.Contains(err.Error(), "no cookies") {
			t.Fatalf("expected no cookies error, got %v", err)
		}
		if _, err := ce.Proof(context.Background(), "hi", "", false); err == nil || !strings.Contains(err.Error(), "empty proof or salt") {
			t.Fatalf("expected empty proof or salt error, got %v", err)
		}
	})

	t.Run("timeout_and_cancel", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(release)
			srv.Close()
		}()

		c := NewClient(srv.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		if _, err := c.Proof(ctx, "slow", "", false); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}

		ctx2, cancel2 := context.WithCancel(context.Background())
		cancel2()
		if err := c.Health(ctx2); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected Canceled, got %v", err)
		}
	})

	t.Run("empty_base_url", func(t *testing.T) {
		var nilClient *Client
		if err := nilClient.Health(context.Background()); err == nil {
			t.Fatal("expected error for nil Client")
		}
		if _, _, err := NewClient("").Cookies(context.Background()); err == nil {
			t.Fatal("expected error for empty BaseURL")
		}
	})
}

func TestClientBearerTokenAuthAndRedaction(t *testing.T) {
	const secretTok = "loopback_secret_token_987654"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretTok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad Authorization: Bearer ` + secretTok + `"}`))
			return
		}
		switch r.URL.Path {
		case "/cookies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []Cookie{{Name: "SAPISID", Value: "sap_val", Domain: ".google.com", Path: "/"}},
			})
		case "/proof":
			_ = json.NewEncoder(w).Encode(Proof{Proof: "!ok", Salt: "salt1", Text: "hi", QH: "aa"})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}
	}))
	defer srv.Close()

	unauth := NewClient(srv.URL)
	if _, _, err := unauth.Cookies(context.Background()); err == nil || !strings.Contains(err.Error(), "http 401") || strings.Contains(err.Error(), secretTok) {
		t.Fatalf("expected redacted 401 error without token, got %v", err)
	}

	auth := NewClientWithToken(srv.URL, secretTok)
	if _, hdr, err := auth.Cookies(context.Background()); err != nil || hdr != "SAPISID=sap_val" {
		t.Fatalf("authenticated Cookies failed: hdr=%q err=%v", hdr, err)
	}
	if p, err := auth.Proof(context.Background(), "hi", "", false); err != nil || p.Proof != "!ok" {
		t.Fatalf("authenticated Proof failed: p=%+v err=%v", p, err)
	}
	if err := auth.Rotate(context.Background()); err != nil {
		t.Fatalf("authenticated Rotate failed: %v", err)
	}
}

func TestClientWakeAnd404Fallback(t *testing.T) {
	const tok = "wake_tok_123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wake" && r.Method == http.MethodPost {
			if r.Header.Get("Authorization") != "Bearer "+tok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(WakeResult{Woke: true, State: "active", Rotated: true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClientWithToken(srv.URL, tok)
	woke, err := c.Wake(context.Background())
	if err != nil || !woke {
		t.Fatalf("Wake = (%v, %v), want (true, nil)", woke, err)
	}

	// Older bridge without /wake returns 404 -> treated as (false, nil).
	srv404 := httptest.NewServer(http.NotFoundHandler())
	defer srv404.Close()
	woke404, err404 := NewClient(srv404.URL).Wake(context.Background())
	if err404 != nil || woke404 {
		t.Fatalf("Wake 404 fallback = (%v, %v), want (false, nil)", woke404, err404)
	}
}
