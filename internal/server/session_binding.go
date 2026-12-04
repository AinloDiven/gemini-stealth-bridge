package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/prompt"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/toolbridge"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

const (
	defaultSessionBindingTTL = 24 * time.Hour
	defaultSessionBindingMax = 1024
)

var reSessionID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

type sessionIDContextKey struct{}

func withSessionID(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionIDContextKey{}, sessionID)
}

func sessionIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(sessionIDContextKey{}).(string); ok {
		return v
	}
	return ""
}

func parseSessionHeader(r *http.Request) (string, error) {
	if r == nil {
		return "", nil
	}
	sid := strings.TrimSpace(r.Header.Get("X-GSB-Session"))
	if sid == "" {
		return "", nil
	}
	if !reSessionID.MatchString(sid) {
		return "", transport.NewUpstreamError(
			"invalid X-GSB-Session header: expected 1-128 chars matching [A-Za-z0-9._:-]",
			400,
			"invalid_request_error",
			nil,
			nil,
		)
	}
	return sid, nil
}

type sessionBinding struct {
	Key         string    `json:"key"`
	AccountID   string    `json:"account"`
	Model       string    `json:"model"`
	Meta        []any     `json:"meta"`
	Turn        int       `json:"turn,omitempty"`
	NextLen     int       `json:"nextLen"`
	HistoryHash string    `json:"historyHash"`
	At          time.Time `json:"at"`
}

func (s *Server) sessionBindingsDiskPath() string {
	homeDir := s.cfgSnapshot().HomeDir
	if homeDir == "" {
		return ""
	}
	if st, err := os.Stat(homeDir); err != nil || !st.IsDir() {
		return ""
	}
	return filepath.Join(homeDir, "session-bindings.json")
}

func (s *Server) sessionBindingTTL() time.Duration {
	if ttl := s.cfgSnapshot().SessionBindingTTL; ttl > 0 {
		return ttl
	}
	return defaultSessionBindingTTL
}

func (s *Server) sessionBindingMax() int {
	if max := s.cfgSnapshot().SessionBindingMax; max > 0 {
		return max
	}
	return defaultSessionBindingMax
}

func sessionBindingKey(scope AuthScope, sessionID string) string {
	tok, acct := scope.Token, scope.AccountID
	if scope.Pool {
		tok, acct = "pool", ""
	}
	sum := sha256.Sum256([]byte("gsb-session\x00" + tok + "\x00" + acct + "\x00" + scope.Group + "\x00" + sessionID))
	return "sid:" + hex.EncodeToString(sum[:16])
}

func (s *Server) sessionBindingLen() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.bindings)
}

func (s *Server) loadSessionBindingsFromDisk() {
	p := s.sessionBindingsDiskPath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		return
	}
	var entries []sessionBinding
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 {
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].At.After(entries[j].At) })
	now, ttl, max := s.now(), s.sessionBindingTTL(), s.sessionBindingMax()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range entries {
		if e.Key == "" || e.AccountID == "" || len(e.Meta) == 0 || now.Sub(e.At) >= ttl {
			continue
		}
		if len(s.bindings) >= max {
			break
		}
		s.bindings[e.Key] = e
	}
}

func (s *Server) getSessionBinding(key string) *sessionBinding {
	if key == "" {
		return nil
	}
	now := s.now()
	s.mu.RLock()
	b, ok := s.bindings[key]
	s.mu.RUnlock()
	if !ok || now.Sub(b.At) >= s.sessionBindingTTL() {
		return nil
	}
	b.Meta = append([]any(nil), b.Meta...)
	return &b
}

func (s *Server) putSessionBinding(b sessionBinding) {
	if b.Key == "" || b.AccountID == "" || len(b.Meta) == 0 {
		return
	}
	b.Meta = append([]any(nil), b.Meta...)
	b.At = s.now()
	ttl, max := s.sessionBindingTTL(), s.sessionBindingMax()
	s.mu.Lock()
	if s.bindings == nil {
		s.bindings = make(map[string]sessionBinding)
	}
	for k, existing := range s.bindings {
		if b.At.Sub(existing.At) >= ttl {
			delete(s.bindings, k)
		}
	}
	if _, exists := s.bindings[b.Key]; !exists {
		for len(s.bindings) >= max {
			oldestKey := ""
			var oldest time.Time
			for k, existing := range s.bindings {
				if oldestKey == "" || existing.At.Before(oldest) {
					oldestKey, oldest = k, existing.At
				}
			}
			if oldestKey == "" {
				break
			}
			delete(s.bindings, oldestKey)
		}
	}
	s.bindings[b.Key] = b
	s.mu.Unlock()
	s.flushSessionBindingsToDisk()
}

func (s *Server) deleteSessionBinding(key string) {
	if key == "" {
		return
	}
	s.mu.Lock()
	_, ok := s.bindings[key]
	delete(s.bindings, key)
	s.mu.Unlock()
	if ok {
		s.flushSessionBindingsToDisk()
	}
}

func (s *Server) purgeAccountSessionBindings(accountID string) {
	if accountID == "" {
		return
	}
	removed := false
	s.mu.Lock()
	for k, b := range s.bindings {
		if b.AccountID == accountID {
			delete(s.bindings, k)
			removed = true
		}
	}
	s.mu.Unlock()
	if removed {
		s.flushSessionBindingsToDisk()
	}
}

func (s *Server) flushSessionBindingsToDisk() {
	if s.sessionBindingsDiskPath() == "" {
		return
	}
	if !s.bindFlushPending.CompareAndSwap(false, true) {
		return
	}
	s.cacheFlushMu.Lock()
	if !s.bindFlushPending.Load() {
		s.cacheFlushMu.Unlock()
		return
	}
	s.cacheFlushWG.Add(1)
	s.cacheFlushMu.Unlock()
	go func() {
		defer s.cacheFlushWG.Done()
		s.flushSessionBindingsLocked()
	}()
}

func (s *Server) flushSessionBindingsLocked() {
	p := s.sessionBindingsDiskPath()
	if p == "" {
		return
	}
	s.cacheFlushMu.Lock()
	defer s.cacheFlushMu.Unlock()
	s.bindFlushPending.Store(false)

	now, ttl := s.now(), s.sessionBindingTTL()
	s.mu.RLock()
	entries := make([]sessionBinding, 0, len(s.bindings))
	for _, b := range s.bindings {
		if now.Sub(b.At) < ttl {
			b.Meta = append([]any(nil), b.Meta...)
			entries = append(entries, b)
		}
	}
	s.mu.RUnlock()
	sort.Slice(entries, func(i, j int) bool { return entries[i].At.After(entries[j].At) })
	writeJSONAtomically(p, entries)
}

func (s *Server) saveSessionBinding(
	bindKey string,
	accountID string,
	modelID string,
	messages []map[string]any,
	toolsRaw any,
	toolChoiceRaw any,
	content any,
	oaCalls []toolbridge.OpenAIToolCall,
	cid, rid, rcid, contextToken string,
	nextTurn int,
) {
	if bindKey == "" || accountID == "" || cid == "" || rid == "" || rcid == "" {
		return
	}
	nextHistory := appendAssistantReply(messages, content, oaCalls)
	s.putSessionBinding(sessionBinding{
		Key:         bindKey,
		AccountID:   accountID,
		Model:       modelID,
		Meta:        gemini.BuildContinuationMetadata(cid, rid, rcid, contextToken),
		Turn:        nextTurn,
		NextLen:     len(nextHistory),
		HistoryHash: prompt.HashHistoryWithTools(accountID, modelID, nextHistory, toolsRaw, toolChoiceRaw),
	})
}
