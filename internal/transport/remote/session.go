// Package remote exposes a versioned HTTPS boundary for the single-owner core.
package remote

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/platform/clock"
)

// Access is a snapshot of the explicitly provisioned server identities.
// The caller reloads it before each request, so rotation fences sessions too.
type Access struct {
	Epoch    int64 `json:"-"`
	ServerID string
	Owner    [sha256.Size]byte
	Reader   [sha256.Size]byte
}

type identity struct {
	access Access
	write  bool
}

const (
	sessionName = "__Host-taskline"
	sessionTTL  = 8 * time.Hour
	csrfHeader  = "X-Taskline-Csrf"
	maxSessions = 64
)

type session struct {
	identity
	csrf  string
	until time.Time
}

type sessions struct {
	mu      sync.Mutex
	clock   clock.Clock
	entries map[[sha256.Size]byte]session
}

func nonce() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func bearer(r *http.Request, a Access) (identity, bool) {
	if len(r.Header.Values("Authorization")) != 1 {
		return identity{}, false
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" {
		return identity{}, false
	}
	sum := sha256.Sum256([]byte(raw))
	owner := subtle.ConstantTimeCompare(sum[:], a.Owner[:])
	reader := subtle.ConstantTimeCompare(sum[:], a.Reader[:])
	return identity{access: a, write: owner == 1}, owner|reader == 1
}

func (s *sessions) start(w http.ResponseWriter, id identity) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	for k := range s.entries {
		v := s.entries[k]
		if !v.until.After(now) || v.access != id.access {
			delete(s.entries, k)
		}
	}
	if len(s.entries) >= maxSessions {
		return session{}, false
	}
	token := nonce()
	item := session{identity: id, csrf: nonce(), until: now.Add(sessionTTL)}
	s.entries[sha256.Sum256([]byte(token))] = item
	cookie(w, token, int(sessionTTL/time.Second))
	return item, true
}

func cookie(w http.ResponseWriter, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionName, Value: value, Path: "/", MaxAge: seconds,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

func (s *sessions) lookup(r *http.Request, a Access) (session, bool) {
	cookies := r.CookiesNamed(sessionName)
	if len(cookies) != 1 {
		return session{}, false
	}
	key := sha256.Sum256([]byte(cookies[0].Value))
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[key]
	if !ok || entry.access != a || !entry.until.After(s.clock.Now()) {
		delete(s.entries, key)
		return session{}, false
	}
	if r.Method != http.MethodGet {
		if len(r.Header.Values(csrfHeader)) != 1 || subtle.ConstantTimeCompare([]byte(entry.csrf), []byte(r.Header.Get(csrfHeader))) != 1 {
			return session{}, false
		}
		if r.Method == http.MethodDelete && r.URL.Path == sessionPath {
			delete(s.entries, key)
		}
	}
	return entry, true
}
