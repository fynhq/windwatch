package web

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
)

const (
	pushIPWindowDuration = time.Minute
	pushIPLimit          = 300
)

type pushLimiter struct {
	mu        sync.Mutex
	maxKeys   int
	last      map[string]time.Time
	lastPrune time.Time
	ip        *windowLimiter
}

func newPushLimiter() *pushLimiter {
	return &pushLimiter{
		maxKeys: maxLimiterKeys,
		last:    make(map[string]time.Time),
		ip:      newWindowLimiter(pushIPLimit, pushIPWindowDuration),
	}
}

func (l *pushLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if last, ok := l.last[key]; ok && now.Sub(last) < time.Second {
		return false
	}
	if _, exists := l.last[key]; !exists && len(l.last) >= l.maxKeys {
		l.pruneAllLocked(now)
		if len(l.last) >= l.maxKeys {
			return false
		}
	}
	l.last[key] = now
	return true
}

func (l *pushLimiter) allowIP(key string, now time.Time) bool {
	l.mu.Lock()
	if l.lastPrune.IsZero() || now.Sub(l.lastPrune) >= pushIPWindowDuration {
		l.lastPrune = now
		l.pruneAllLocked(now)
	}
	l.mu.Unlock()
	return l.ip.allow(key, now)
}

func (l *pushLimiter) pruneAllLocked(now time.Time) {
	for key, last := range l.last {
		if now.Sub(last) >= pushIPWindowDuration {
			delete(l.last, key)
		}
	}
}

func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	if !s.pushLimiter.allowIP(s.clientKey(r), now) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	token := r.PathValue("token")
	if token == "" || len(token) > 200 {
		http.NotFound(w, r)
		return
	}
	hash := secret.HashToken(token)
	if !s.pushLimiter.allow(hash, now) {
		http.Error(w, "too many heartbeats", http.StatusTooManyRequests)
		return
	}
	if err := s.store.RecordHeartbeatByTokenHash(r.Context(), hash, now.UTC()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintln(w, "ok")
}
