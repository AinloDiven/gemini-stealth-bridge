package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/config"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

func postChatWithSession(t *testing.T, srv *Server, token, sessionID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set("X-GSB-Session", sessionID)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

func emitSingleTurn(cid, rid, rcid, ctxTok, reply string) func(context.Context, string, gemini.StreamOptions, func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
	return func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
		_ = onFrame(&gemini.LineParseResult{
			CID:             cid,
			RID:             rid,
			ContextToken:    ctxTok,
			AnsweredModelID: opts.Model.ModelID,
			Frames: []gemini.Frame{
				{RCID: rcid, Text: reply, Done: true, AnsweredModelID: opts.Model.ModelID},
			},
		})
		return &gemini.StreamResponse{Status: 200, CID: cid, RID: rid}, nil
	}
}

func TestSessionBindingHeaderValidation(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	acct.Client = &mockUpstream{streamFn: emitSingleTurn("c_1", "r_1", "rc_1", "ctx_1", "ok")}

	w := postChatWithSession(t, srv, "audit", "bad session id!", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid X-GSB-Session, got %d: %s", w.Code, w.Body.String())
	}
}

func TestSessionBindingSingleTurnAndTurnIncrement(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	var seenOpts []gemini.StreamOptions
	var seenPrompts []string
	turn := 0
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			turn++
			seenOpts = append(seenOpts, opts)
			seenPrompts = append(seenPrompts, promptText)
			return emitSingleTurn("c_chat", "r_"+string(rune('0'+turn)), "rc_"+string(rune('0'+turn)), "ctx_"+string(rune('0'+turn)), "reply")(ctx, promptText, opts, onFrame)
		},
	}

	// Turn 0: fresh bound session.
	w1 := postChatWithSession(t, srv, "audit", "tg_1001_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "first"}},
	})
	if w1.Code != 200 {
		t.Fatalf("turn 0 failed: %d %s", w1.Code, w1.Body.String())
	}

	// Turn 1: single-turn payload (eksie_bot style) reuses binding + Turn=1.
	w2 := postChatWithSession(t, srv, "audit", "tg_1001_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "second"}},
	})
	if w2.Code != 200 {
		t.Fatalf("turn 1 failed: %d %s", w2.Code, w2.Body.String())
	}

	// Turn 2: increments Turn=2 and advances metadata.
	w3 := postChatWithSession(t, srv, "audit", "tg_1001_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "third"}},
	})
	if w3.Code != 200 {
		t.Fatalf("turn 2 failed: %d %s", w3.Code, w3.Body.String())
	}

	if len(seenOpts) != 3 {
		t.Fatalf("expected 3 upstream calls, got %d", len(seenOpts))
	}
	if len(seenOpts[0].Metadata) != 0 || seenOpts[0].Turn != 0 {
		t.Fatalf("turn 0 should have empty metadata and turn 0, got meta=%v turn=%d", seenOpts[0].Metadata, seenOpts[0].Turn)
	}
	if len(seenOpts[1].Metadata) < 10 || seenOpts[1].Metadata[0] != "c_chat" || seenOpts[1].Metadata[9] != "ctx_1" || seenOpts[1].Turn != 1 {
		t.Fatalf("turn 1 mismatch: meta=%v turn=%d", seenOpts[1].Metadata, seenOpts[1].Turn)
	}
	if len(seenOpts[2].Metadata) < 10 || seenOpts[2].Metadata[0] != "c_chat" || seenOpts[2].Metadata[9] != "ctx_2" || seenOpts[2].Turn != 2 {
		t.Fatalf("turn 2 mismatch: meta=%v turn=%d", seenOpts[2].Metadata, seenOpts[2].Turn)
	}
	if w2.Header().Get("X-GSB-Cache-Hit") != "true" {
		t.Fatalf("expected X-GSB-Cache-Hit=true on bound continuation, got %q", w2.Header().Get("X-GSB-Cache-Hit"))
	}
	if seenPrompts[1] == "" {
		t.Fatalf("expected non-empty prompt on turn 1")
	}
}

func TestSessionBindingTemporarySkipsReuseAndWrite(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	var seenOpts []gemini.StreamOptions
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, promptText string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			seenOpts = append(seenOpts, opts)
			return emitSingleTurn("c_1", "r_1", "rc_1", "ctx_1", "ok")(ctx, promptText, opts, onFrame)
		},
	}

	// Temporary request with X-GSB-Session must not create a binding.
	w1 := postChatWithSession(t, srv, "audit", "tg_temp_0", map[string]any{
		"model":     testModel.ModelName,
		"temporary": true,
		"messages":  []any{map[string]any{"role": "user", "content": "one-shot"}},
	})
	if w1.Code != 200 {
		t.Fatalf("temp turn failed: %d %s", w1.Code, w1.Body.String())
	}
	if srv.sessionBindingLen() != 0 {
		t.Fatalf("expected 0 bindings after temporary request, got %d", srv.sessionBindingLen())
	}

	// Normal request creates binding.
	w2 := postChatWithSession(t, srv, "audit", "tg_temp_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "persist"}},
	})
	if w2.Code != 200 || srv.sessionBindingLen() != 1 {
		t.Fatalf("expected 1 binding after normal request, code=%d len=%d", w2.Code, srv.sessionBindingLen())
	}

	// Subsequent temporary request must not reuse or overwrite the binding.
	w3 := postChatWithSession(t, srv, "audit", "tg_temp_0", map[string]any{
		"model":     testModel.ModelName,
		"temporary": true,
		"messages":  []any{map[string]any{"role": "user", "content": "temp again"}},
	})
	if w3.Code != 200 {
		t.Fatalf("second temp turn failed: %d", w3.Code)
	}
	if len(seenOpts[2].Metadata) != 0 || !seenOpts[2].Temporary {
		t.Fatalf("temporary request should not reuse metadata: meta=%v temp=%v", seenOpts[2].Metadata, seenOpts[2].Temporary)
	}
}

func TestSessionBindingIsolationPersistenceAndEviction(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	cfg := config.Load()
	cfg.HomeDir = home
	cfg.APIKey = "pool-secret"
	cfg.AccountTokens = map[string]string{"tok-a": "acctA", "tok-b": "acctB"}
	cfg.SessionBindingTTL = time.Hour
	cfg.SessionBindingMax = 2

	srv := New(cfg)
	srv.clock = func() time.Time { return now }
	t.Cleanup(srv.FlushSessionCacheNow)

	keyA := sessionBindingKey(AuthScope{OK: true, AccountID: "acctA", Token: "tok-a"}, "shared-sid")
	keyB := sessionBindingKey(AuthScope{OK: true, AccountID: "acctB", Token: "tok-b"}, "shared-sid")
	if keyA == keyB {
		t.Fatalf("different auth scopes must not share binding keys")
	}
	// Pool scope key stays stable whether pool has 1 account or N accounts.
	poolOne := sessionBindingKey(AuthScope{OK: true, AccountID: "acctA", Token: "pool-secret", Pool: true}, "tg_1_0")
	poolMany := sessionBindingKey(AuthScope{OK: true, Admin: true, Token: "pool-secret", Pool: true}, "tg_1_0")
	if poolOne != poolMany {
		t.Fatalf("pool binding key changed across pool size: %q vs %q", poolOne, poolMany)
	}

	// Fill past max=2 -> oldest evicted.
	srv.putSessionBinding(sessionBinding{Key: "k1", AccountID: "acctA", Meta: []any{"c1"}, Turn: 1})
	now = now.Add(time.Minute)
	srv.putSessionBinding(sessionBinding{Key: "k2", AccountID: "acctA", Meta: []any{"c2"}, Turn: 2})
	now = now.Add(time.Minute)
	srv.putSessionBinding(sessionBinding{Key: "k3", AccountID: "acctB", Meta: []any{"c3"}, Turn: 3})

	if srv.getSessionBinding("k1") != nil {
		t.Fatalf("expected oldest binding k1 to be evicted")
	}
	if b := srv.getSessionBinding("k2"); b == nil || b.Turn != 2 {
		t.Fatalf("expected k2 to survive with Turn=2, got %+v", b)
	}

	// Flush and reload in a fresh Server instance.
	srv.FlushSessionCacheNow()
	srv2 := New(cfg)
	srv2.clock = func() time.Time { return now }
	srv2.loadSessionBindingsFromDisk()
	if srv2.sessionBindingLen() != 2 {
		t.Fatalf("expected 2 reloaded bindings, got %d", srv2.sessionBindingLen())
	}
	if b := srv2.getSessionBinding("k3"); b == nil || b.AccountID != "acctB" || b.Turn != 3 {
		t.Fatalf("reloaded k3 mismatch: %+v", b)
	}

	// TTL expiry.
	now = now.Add(2 * time.Hour)
	if srv2.getSessionBinding("k3") != nil {
		t.Fatalf("expected k3 to expire after TTL")
	}
}

func TestSessionBindingAccountAffinityFallbackAndPurge(t *testing.T) {
	cfg := config.Load()
	cfg.HomeDir = t.TempDir()
	cfg.APIKey = "pool-key"
	cfg.AccountStrategy = "rotate"
	cfg.RejectDowngrade = false

	srv := New(cfg)
	t.Cleanup(srv.FlushSessionCacheNow)

	var callsA, callsB int
	var lastMetaB []any
	acctA := &AccountState{
		ID: "acctA", Email: "a@example.com", Models: []gemini.ModelInfo{testModel}, Capacity: 2, ModelsAt: time.Now(),
		Client: &mockUpstream{streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			callsA++
			return emitSingleTurn("c_a", "r_a", "rc_a", "ctx_a", "from-a")(ctx, p, opts, onFrame)
		}},
	}
	acctB := &AccountState{
		ID: "acctB", Email: "b@example.com", Models: []gemini.ModelInfo{testModel}, Capacity: 2, ModelsAt: time.Now(),
		Client: &mockUpstream{streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			callsB++
			lastMetaB = opts.Metadata
			return emitSingleTurn("c_b", "r_b", "rc_b", "ctx_b", "from-b")(ctx, p, opts, onFrame)
		}},
	}
	srv.SetAccounts([]*AccountState{acctA, acctB})

	// Turn 0 binds to acctA (first in pool).
	w1 := postChatWithSession(t, srv, "pool-key", "tg_42_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
	})
	if w1.Code != 200 || callsA != 1 {
		t.Fatalf("turn 0 expected acctA, code=%d callsA=%d", w1.Code, callsA)
	}

	// Turn 1 sticks to acctA despite rotate strategy.
	w2 := postChatWithSession(t, srv, "pool-key", "tg_42_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "follow-up"}},
	})
	if w2.Code != 200 || callsA != 2 || callsB != 0 {
		t.Fatalf("turn 1 expected sticky acctA, code=%d callsA=%d callsB=%d", w2.Code, callsA, callsB)
	}

	// Disable acctA -> falls back to acctB with clean metadata.
	acctA.mu.Lock()
	acctA.Disabled = true
	acctA.mu.Unlock()

	w3 := postChatWithSession(t, srv, "pool-key", "tg_42_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "after disable"}},
	})
	if w3.Code != 200 || callsB != 1 || len(lastMetaB) != 0 {
		t.Fatalf("expected clean fallback to acctB, code=%d callsB=%d meta=%v", w3.Code, callsB, lastMetaB)
	}

	// Deleting acctB purges its bindings.
	srv.purgeAccountSessionBindings("acctB")
	if srv.sessionBindingLen() != 0 {
		t.Fatalf("expected bindings purged after account delete, got %d", srv.sessionBindingLen())
	}
}

func TestSessionBindingInterruptsInFlightTurnAndPreservesContext(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	var calls atomic.Int32
	turn1Started := make(chan struct{})
	turn1Cancelled := make(chan struct{})
	var turn2CID atomic.Value

	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			n := calls.Add(1)
			switch n {
			case 1:
				return emitSingleTurn("c_live", "r_1", "rc_1", "ctx_1", "ok")(ctx, p, opts, onFrame)
			case 2:
				close(turn1Started)
				<-ctx.Done()
				close(turn1Cancelled)
				return nil, transport.NewUpstreamError("request cancelled", 499, "client_cancelled", nil, context.Canceled)
			default:
				if len(opts.Metadata) > 0 {
					if cid, ok := opts.Metadata[0].(string); ok {
						turn2CID.Store(cid)
					}
				}
				return emitSingleTurn("c_live", "r_2", "rc_2", "ctx_2", "re-sent cleanly")(ctx, p, opts, onFrame)
			}
		},
	}

	if w := postChatWithSession(t, srv, "audit", "tg_interrupt_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "turn 0"}},
	}); w.Code != 200 {
		t.Fatalf("turn 0 failed: %d", w.Code)
	}
	if srv.sessionBindingLen() != 1 {
		t.Fatalf("expected 1 binding after turn 0")
	}

	turn1Done := make(chan int, 1)
	go func() {
		w1 := postChatWithSession(t, srv, "audit", "tg_interrupt_0", map[string]any{
			"model":    testModel.ModelName,
			"messages": []any{map[string]any{"role": "user", "content": "slow turn"}},
		})
		turn1Done <- w1.Code
	}()

	<-turn1Started

	w2 := postChatWithSession(t, srv, "audit", "tg_interrupt_0", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "new interrupting message"}},
	})
	if w2.Code != 200 {
		t.Fatalf("expected interrupting turn 2 to succeed, got %d: %s", w2.Code, w2.Body.String())
	}
	select {
	case <-turn1Cancelled:
	case <-time.After(time.Second):
		t.Fatal("expected in-flight turn 1 upstream context to be cancelled by turn 2")
	}
	<-turn1Done
	if got, _ := turn2CID.Load().(string); got != "c_live" {
		t.Fatalf("expected interrupting turn 2 to reuse bound CID c_live, got %q", got)
	}
	if srv.sessionBindingLen() != 1 {
		t.Fatalf("expected binding preserved after interrupt, got %d", srv.sessionBindingLen())
	}
}

func TestSessionBindingPreservedOnTransientErrorsUntilThreshold(t *testing.T) {
	srv, _ := newTestHarness(false, true)
	key := sessionBindingKey(AuthScope{OK: true, Token: "audit", Pool: true}, "tg_protect_0")
	seed := func() {
		srv.putSessionBinding(sessionBinding{
			Key:       key,
			AccountID: "acct1",
			Model:     testModel.ModelName,
			Meta:      gemini.BuildContinuationMetadata("c_long", "r_10", "rc_10", "ctx_10"),
			Turn:      10,
			NextLen:   2,
		})
	}
	seed()

	// client_cancelled and upstream_error_reply must never evict a bound session.
	for range 5 {
		if srv.handleSessionBindingError(key, "client_cancelled", 499) {
			t.Fatal("client_cancelled must not evict session binding")
		}
		if srv.handleSessionBindingError(key, "upstream_error_reply", 502) {
			t.Fatal("upstream_error_reply must not evict session binding")
		}
	}
	if srv.getSessionBinding(key) == nil {
		t.Fatal("expected binding preserved after client_cancelled and upstream_error_reply")
	}

	// 1-2 hard continuation errors keep the binding; a successful save resets FailCount.
	if srv.handleSessionBindingError(key, "upstream_stalled", 504) {
		t.Fatal("1st stall should not evict binding")
	}
	if srv.handleSessionBindingError(key, "empty_upstream_response", 502) {
		t.Fatal("2nd failure should not evict binding")
	}
	if b := srv.getSessionBinding(key); b == nil || b.FailCount != 2 {
		t.Fatalf("expected FailCount=2 before threshold, got %+v", b)
	}
	seed()
	if b := srv.getSessionBinding(key); b == nil || b.FailCount != 0 {
		t.Fatalf("expected FailCount reset to 0 after success, got %+v", b)
	}

	// 3 consecutive hard continuation failures evict the binding.
	if srv.handleSessionBindingError(key, "upstream_stalled", 504) ||
		srv.handleSessionBindingError(key, "upstream_stalled", 504) ||
		!srv.handleSessionBindingError(key, "upstream_stalled", 504) {
		t.Fatal("expected eviction only on 3rd consecutive hard continuation failure")
	}
	if srv.getSessionBinding(key) != nil {
		t.Fatal("expected binding evicted after 3 consecutive hard failures")
	}

	// Explicit 404/410 thread rejection evicts immediately.
	seed()
	if !srv.handleSessionBindingError(key, "upstream_http_error", http.StatusNotFound) {
		t.Fatal("expected 404 thread rejection to evict binding immediately")
	}
	if srv.getSessionBinding(key) != nil {
		t.Fatal("expected binding gone after 404 eviction")
	}
}

func TestBoundSingleTurnRetryDoesNotForkBlankConversation(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	calls := 0
	var retryCID string
	var retryFreshSocket bool
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			calls++
			switch calls {
			case 1:
				return emitSingleTurn("c_bound", "r_1", "rc_1", "ctx_1", "turn 1 ok")(ctx, p, opts, onFrame)
			case 2:
				return nil, transport.NewUpstreamError("upstream HTTPS first-byte timeout", 504, "upstream_connect_timeout", nil, nil)
			default:
				if len(opts.Metadata) > 0 {
					retryCID, _ = opts.Metadata[0].(string)
				}
				retryFreshSocket = opts.FreshSocket
				return emitSingleTurn("c_bound", "r_2", "rc_2", "ctx_2", "recovered in same thread")(ctx, p, opts, onFrame)
			}
		},
	}

	if w := postChatWithSession(t, srv, "audit", "tg_bound_retry", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "turn 1"}},
	}); w.Code != 200 {
		t.Fatalf("turn 1 failed: %d", w.Code)
	}

	w2 := postChatWithSession(t, srv, "audit", "tg_bound_retry", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "continue"}},
	})
	if w2.Code != 200 {
		t.Fatalf("expected turn 2 connect-timeout retry to succeed, got %d: %s", w2.Code, w2.Body.String())
	}
	if retryCID != "c_bound" || !retryFreshSocket {
		t.Fatalf("expected single-turn bound retry to keep CID c_bound with FreshSocket=true, got cid=%q fresh=%v", retryCID, retryFreshSocket)
	}
}

func TestBoundSingleTurnStallDoesNotMaskWithSameThreadRetry(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	turn2Calls := 0
	calls := 0
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			calls++
			if calls == 1 {
				return emitSingleTurn("c_bound_stall", "r_1", "rc_1", "ctx_1", "turn 1 ok")(ctx, p, opts, onFrame)
			}
			turn2Calls++
			return nil, transport.NewUpstreamError("upstream stalled", 504, "upstream_stalled", nil, nil)
		},
	}

	if w := postChatWithSession(t, srv, "audit", "tg_bound_stall", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "turn 1"}},
	}); w.Code != 200 {
		t.Fatalf("turn 1 failed: %d", w.Code)
	}

	w2 := postChatWithSession(t, srv, "audit", "tg_bound_stall", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "turn 2"}},
	})
	if w2.Code != 504 {
		t.Fatalf("expected 504 on stalled bound thread without masking retry, got %d: %s", w2.Code, w2.Body.String())
	}
	if turn2Calls != 1 {
		t.Fatalf("expected exactly 1 attempt on stalled bound thread, got %d", turn2Calls)
	}
	key := sessionBindingKey(AuthScope{OK: true, Token: "audit", AccountID: "acct"}, "tg_bound_stall")
	if b := srv.getSessionBinding(key); b == nil || b.FailCount != 1 {
		t.Fatalf("expected binding preserved with FailCount=1, got %+v", b)
	}
}

func TestBoundSingleTurnFailedRetriesIncrementFailCountOnce(t *testing.T) {
	srv, acct := newTestHarness(false, true)
	turn2Calls := 0
	calls := 0
	acct.Client = &mockUpstream{
		streamFn: func(ctx context.Context, p string, opts gemini.StreamOptions, onFrame func(*gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			calls++
			if calls == 1 {
				return emitSingleTurn("c_bound_once", "r_1", "rc_1", "ctx_1", "turn 1 ok")(ctx, p, opts, onFrame)
			}
			turn2Calls++
			return nil, transport.NewUpstreamError("upstream ended early", 502, "incomplete_upstream_response", nil, nil)
		},
	}

	if w := postChatWithSession(t, srv, "public", "tg_bound_once", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "turn 1"}},
	}); w.Code != 200 {
		t.Fatalf("turn 1 failed: %d", w.Code)
	}

	w2 := postChatWithSession(t, srv, "public", "tg_bound_once", map[string]any{
		"model":    testModel.ModelName,
		"messages": []any{map[string]any{"role": "user", "content": "turn 2"}},
	})
	if w2.Code != 502 {
		t.Fatalf("expected 502 after bounded transport retry, got %d: %s", w2.Code, w2.Body.String())
	}
	if turn2Calls != 2 {
		t.Fatalf("expected at most 1 same-account retry (2 attempts total) on bound thread, got %d", turn2Calls)
	}
	key := sessionBindingKey(AuthScope{OK: true, Token: "public", Pool: true}, "tg_bound_once")
	if b := srv.getSessionBinding(key); b == nil || b.FailCount != 1 {
		t.Fatalf("expected FailCount=1 for single failed request (not inflated by retry), got %+v", b)
	}
}
