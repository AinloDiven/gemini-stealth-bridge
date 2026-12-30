package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestConfigCloneDeepCopiesReferenceFields(t *testing.T) {
	orig := Config{
		Host:                "127.0.0.1",
		Port:                20133,
		AccountTokens:       map[string]string{"tok1": "acct1"},
		GroupTokens:         map[string]string{"grp1": "team1"},
		AccountGroups:       map[string]string{"acct1": "team1"},
		AccountPriority:     []string{"acct1", "acct2"},
		EgressPerAccount:    map[string]string{"acct1": "socks5://127.0.0.1:1080"},
		TransportPerAccount: map[string]string{"acct1": "webchannel"},
		WaaProofURLs:        map[string]string{"acct1": "http://127.0.0.1:20136"},
		FieldSources:        map[string]string{"BRIDGE_ACCOUNT_STRATEGY": "env"},
		Warnings:            []string{"warn1"},
	}

	cloned := orig.Clone()

	cloned.AccountTokens["tok2"] = "acct2"
	cloned.GroupTokens["grp2"] = "team2"
	cloned.AccountGroups["acct2"] = "team2"
	cloned.AccountPriority[0] = "acct99"
	cloned.EgressPerAccount["acct2"] = "http://proxy:8080"
	cloned.TransportPerAccount["acct2"] = "streamgenerate"
	cloned.WaaProofURLs["acct2"] = "http://127.0.0.1:20137"
	cloned.FieldSources["BRIDGE_ACCOUNT_STRATEGY"] = "file"
	cloned.Warnings[0] = "mutated"

	if len(orig.AccountTokens) != 1 || orig.AccountTokens["tok1"] != "acct1" {
		t.Fatalf("AccountTokens mutated on original: %+v", orig.AccountTokens)
	}
	if len(orig.GroupTokens) != 1 || orig.GroupTokens["grp1"] != "team1" {
		t.Fatalf("GroupTokens mutated on original: %+v", orig.GroupTokens)
	}
	if len(orig.AccountGroups) != 1 || orig.AccountGroups["acct1"] != "team1" {
		t.Fatalf("AccountGroups mutated on original: %+v", orig.AccountGroups)
	}
	if orig.AccountPriority[0] != "acct1" {
		t.Fatalf("AccountPriority mutated on original: %+v", orig.AccountPriority)
	}
	if len(orig.EgressPerAccount) != 1 || orig.EgressPerAccount["acct1"] != "socks5://127.0.0.1:1080" {
		t.Fatalf("EgressPerAccount mutated on original: %+v", orig.EgressPerAccount)
	}
	if len(orig.TransportPerAccount) != 1 || orig.TransportPerAccount["acct1"] != "webchannel" {
		t.Fatalf("TransportPerAccount mutated on original: %+v", orig.TransportPerAccount)
	}
	if len(orig.WaaProofURLs) != 1 || orig.WaaProofURLs["acct1"] != "http://127.0.0.1:20136" {
		t.Fatalf("WaaProofURLs mutated on original: %+v", orig.WaaProofURLs)
	}
	if orig.FieldSources["BRIDGE_ACCOUNT_STRATEGY"] != "env" {
		t.Fatalf("FieldSources mutated on original: %+v", orig.FieldSources)
	}
	if orig.Warnings[0] != "warn1" {
		t.Fatalf("Warnings mutated on original: %+v", orig.Warnings)
	}
}

func TestSaveEnvFileMergesConcurrentUpdates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.env")
	legacyTemp := path + ".tmp"
	if err := os.WriteFile(legacyTemp, []byte("keep sibling"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveEnvFile(path, map[string]string{"EXISTING": "keep"}); err != nil {
		t.Fatal(err)
	}
	const writers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			key := fmt.Sprintf("KEY_%d", i)
			if err := SaveEnvFile(path, map[string]string{key: "saved"}); err != nil {
				t.Errorf("save %s: %v", key, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	values := LoadEnvFile(path)
	if len(values) != writers+1 || values["EXISTING"] != "keep" {
		t.Fatalf("concurrent saves lost updates: %v", values)
	}
	for i := range writers {
		key := fmt.Sprintf("KEY_%d", i)
		if values[key] != "saved" {
			t.Errorf("%s = %q, want saved", key, values[key])
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("file mode = %04o, want 0600", got)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Errorf("expected only config.env and existing sibling, got %v, %v", entries, err)
	}
	if got, err := os.ReadFile(legacyTemp); err != nil || string(got) != "keep sibling" {
		t.Errorf("existing sibling changed: %q, %v", got, err)
	}
}

func TestSaveEnvFileCleansTempOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.env")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SaveEnvFile(path, map[string]string{"KEY": "value"}); err == nil {
		t.Fatal("expected saving over a directory to fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("expected only original directory after failed rename, got %v, %v", entries, err)
	}
}

func TestWebChannelTransportConfigDefaultsAndOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BRIDGE_HOME", home)
	t.Setenv("BRIDGE_TRANSPORT", "")
	t.Setenv("BRIDGE_TRANSPORT_PER_ACCOUNT", "")
	t.Setenv("BRIDGE_WAA_PROOF_URL", "")
	t.Setenv("BRIDGE_WAA_PROOF_URLS", "")
	t.Setenv("BRIDGE_COOKIE_OWNER", "")

	// 1. Defaults
	def := Load()
	if err := def.Validate(); err != nil {
		t.Fatalf("default config Validate failed: %v", err)
	}
	if def.Transport != "streamgenerate" {
		t.Fatalf("default Transport = %q, want streamgenerate", def.Transport)
	}
	if def.CookieOwner != "auto" {
		t.Fatalf("default CookieOwner = %q, want auto", def.CookieOwner)
	}
	if def.WaaProofURL != "" || len(def.TransportPerAccount) != 0 || len(def.WaaProofURLs) != 0 {
		t.Fatalf("expected empty proof URL and maps by default, got url=%q tpa=%v urls=%v", def.WaaProofURL, def.TransportPerAccount, def.WaaProofURLs)
	}
	for _, k := range []string{"BRIDGE_TRANSPORT", "BRIDGE_TRANSPORT_PER_ACCOUNT", "BRIDGE_WAA_PROOF_URL", "BRIDGE_WAA_PROOF_URLS", "BRIDGE_COOKIE_OWNER"} {
		if def.FieldSources[k] != "default" {
			t.Fatalf("FieldSources[%s] = %q, want default", k, def.FieldSources[k])
		}
	}

	// 2. config.env file overrides, then process env override precedence
	if err := SaveEnvFile(filepath.Join(home, "config.env"), map[string]string{
		"BRIDGE_TRANSPORT":             "webchannel",
		"BRIDGE_WAA_PROOF_URL":         "http://127.0.0.1:20136",
		"BRIDGE_COOKIE_OWNER":          "external",
		"BRIDGE_TRANSPORT_PER_ACCOUNT": "acct1:streamgenerate,acct2:WebChannel",
		"BRIDGE_WAA_PROOF_URLS":        "acct2:https://127.0.0.1:20137",
	}); err != nil {
		t.Fatalf("SaveEnvFile: %v", err)
	}
	fromFile := Load()
	if err := fromFile.Validate(); err != nil {
		t.Fatalf("fromFile Validate failed: %v", err)
	}
	if fromFile.Transport != "webchannel" || fromFile.WaaProofURL != "http://127.0.0.1:20136" || fromFile.CookieOwner != "external" {
		t.Fatalf("unexpected file config: %+v", fromFile)
	}
	if fromFile.TransportPerAccount["acct1"] != "streamgenerate" || fromFile.TransportPerAccount["acct2"] != "webchannel" {
		t.Fatalf("unexpected TransportPerAccount: %+v", fromFile.TransportPerAccount)
	}
	if fromFile.WaaProofURLs["acct2"] != "https://127.0.0.1:20137" {
		t.Fatalf("unexpected WaaProofURLs: %+v", fromFile.WaaProofURLs)
	}
	if fromFile.FieldSources["BRIDGE_TRANSPORT"] != "file" || fromFile.FieldSources["BRIDGE_WAA_PROOF_URL"] != "file" {
		t.Fatalf("expected file sources, got %+v", fromFile.FieldSources)
	}

	t.Setenv("BRIDGE_TRANSPORT", "streamgenerate")
	t.Setenv("BRIDGE_COOKIE_OWNER", "gsb")
	fromEnv := Load()
	if fromEnv.Transport != "streamgenerate" || fromEnv.CookieOwner != "gsb" {
		t.Fatalf("env should override file: transport=%q owner=%q", fromEnv.Transport, fromEnv.CookieOwner)
	}
	if fromEnv.FieldSources["BRIDGE_TRANSPORT"] != "env" || fromEnv.FieldSources["BRIDGE_WAA_PROOF_URL"] != "file" {
		t.Fatalf("unexpected mixed FieldSources: %+v", fromEnv.FieldSources)
	}
}

func TestWebChannelTransportConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantSub string
	}{
		{
			name:    "invalid_transport",
			env:     map[string]string{"BRIDGE_TRANSPORT": "grpc"},
			wantSub: "BRIDGE_TRANSPORT",
		},
		{
			name:    "invalid_per_account_transport",
			env:     map[string]string{"BRIDGE_TRANSPORT_PER_ACCOUNT": "acct1:invalid"},
			wantSub: "BRIDGE_TRANSPORT_PER_ACCOUNT",
		},
		{
			name:    "invalid_cookie_owner",
			env:     map[string]string{"BRIDGE_COOKIE_OWNER": "browser"},
			wantSub: "BRIDGE_COOKIE_OWNER",
		},
		{
			name:    "invalid_proof_url_scheme",
			env:     map[string]string{"BRIDGE_WAA_PROOF_URL": "ftp://127.0.0.1:20136"},
			wantSub: "BRIDGE_WAA_PROOF_URL",
		},
		{
			name:    "invalid_proof_url_missing_scheme",
			env:     map[string]string{"BRIDGE_WAA_PROOF_URL": "127.0.0.1:20136"},
			wantSub: "BRIDGE_WAA_PROOF_URL",
		},
		{
			name:    "invalid_per_account_proof_url",
			env:     map[string]string{"BRIDGE_WAA_PROOF_URLS": "acct1:not-a-url"},
			wantSub: "BRIDGE_WAA_PROOF_URLS",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BRIDGE_HOME", t.TempDir())
			for _, k := range []string{"BRIDGE_TRANSPORT", "BRIDGE_TRANSPORT_PER_ACCOUNT", "BRIDGE_WAA_PROOF_URL", "BRIDGE_WAA_PROOF_URLS", "BRIDGE_COOKIE_OWNER"} {
				t.Setenv(k, tc.env[k])
			}
			cfg := Load()
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Validate() = %v, want substring %q", err, tc.wantSub)
			}
		})
	}

	// Direct struct validation without FromEnv()
	direct := Config{
		Transport:           "bogus",
		TransportPerAccount: map[string]string{"a1": "bad"},
		CookieOwner:         "someone",
		WaaProofURL:         "ws://127.0.0.1:20136",
		WaaProofURLs:        map[string]string{"a1": "http://"},
	}
	err := direct.Validate()
	if err == nil {
		t.Fatal("expected direct Config.Validate() error")
	}
	for _, want := range []string{"BRIDGE_TRANSPORT", "BRIDGE_TRANSPORT_PER_ACCOUNT", "BRIDGE_COOKIE_OWNER", "BRIDGE_WAA_PROOF_URL", "BRIDGE_WAA_PROOF_URLS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("direct Validate() error %q missing %q", err.Error(), want)
		}
	}
}

func TestWebChannelConfigPrecedenceHelpers(t *testing.T) {
	cfg := Config{
		Transport:           "webchannel",
		TransportPerAccount: map[string]string{"a1": "streamgenerate"},
		WaaProofURL:         "http://127.0.0.1:20136",
		WaaProofURLs:        map[string]string{"a1": "http://127.0.0.1:20137"},
		WaaProofToken:       "global-tok",
		WaaProofTokens:      map[string]string{"a1": "acct-tok"},
		CookieOwner:         "auto",
	}

	// EffectiveTransport: env per-account -> account cred -> global config -> streamgenerate
	if got := cfg.EffectiveTransport("a1", "webchannel"); got != "streamgenerate" {
		t.Fatalf("EffectiveTransport(a1) = %q, want streamgenerate (per-account override)", got)
	}
	if got := cfg.EffectiveTransport("a2", "streamgenerate"); got != "streamgenerate" {
		t.Fatalf("EffectiveTransport(a2 with cred) = %q, want streamgenerate (cred override)", got)
	}
	if got := cfg.EffectiveTransport("a2", ""); got != "webchannel" {
		t.Fatalf("EffectiveTransport(a2 fallback) = %q, want webchannel (global config)", got)
	}
	if got := (Config{}).EffectiveTransport("a2", ""); got != "streamgenerate" {
		t.Fatalf("EffectiveTransport(empty config) = %q, want streamgenerate default", got)
	}

	// EffectiveWaaProofURL: env per-account -> account cred -> global config
	if got := cfg.EffectiveWaaProofURL("a1", "http://127.0.0.1:9999"); got != "http://127.0.0.1:20137" {
		t.Fatalf("EffectiveWaaProofURL(a1) = %q, want 20137", got)
	}
	if got := cfg.EffectiveWaaProofURL("a2", "http://127.0.0.1:9999"); got != "http://127.0.0.1:9999" {
		t.Fatalf("EffectiveWaaProofURL(a2 with cred) = %q, want 9999", got)
	}
	if got := cfg.EffectiveWaaProofURL("a2", ""); got != "http://127.0.0.1:20136" {
		t.Fatalf("EffectiveWaaProofURL(a2 fallback) = %q, want 20136", got)
	}

	// EffectiveWaaProofToken: env per-account -> account cred -> global config
	if got := cfg.EffectiveWaaProofToken("a1", "cred-tok"); got != "acct-tok" {
		t.Fatalf("EffectiveWaaProofToken(a1) = %q, want acct-tok", got)
	}
	if got := cfg.EffectiveWaaProofToken("a2", "cred-tok"); got != "cred-tok" {
		t.Fatalf("EffectiveWaaProofToken(a2 with cred) = %q, want cred-tok", got)
	}
	if got := cfg.EffectiveWaaProofToken("a2", ""); got != "global-tok" {
		t.Fatalf("EffectiveWaaProofToken(a2 fallback) = %q, want global-tok", got)
	}

	// EffectiveCookieOwner: explicit acct -> explicit global -> auto(proofURL != "" -> external, else gsb)
	if got := cfg.EffectiveCookieOwner("gsb", "http://127.0.0.1:20136"); got != "gsb" {
		t.Fatalf("explicit acct gsb = %q, want gsb", got)
	}
	if got := cfg.EffectiveCookieOwner("", "http://127.0.0.1:20136"); got != "external" {
		t.Fatalf("auto with proofURL = %q, want external", got)
	}
	if got := cfg.EffectiveCookieOwner("auto", ""); got != "gsb" {
		t.Fatalf("auto without proofURL = %q, want gsb", got)
	}
	forcedGlobal := Config{CookieOwner: "external"}
	if got := forcedGlobal.EffectiveCookieOwner("", ""); got != "external" {
		t.Fatalf("explicit global external = %q, want external", got)
	}
	if got := forcedGlobal.EffectiveCookieOwner("gsb", "http://127.0.0.1:20136"); got != "gsb" {
		t.Fatalf("explicit acct gsb overrides global external = %q, want gsb", got)
	}
}
