package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"log"
	"sync"
	"time"
)

type cachedSession struct {
	session   Session
	expiresAt time.Time
}

const sessionCacheTTL = 5 * time.Minute

type SessionStore struct {
	db    *PGDB
	mu    sync.RWMutex
	cache map[string]cachedSession
	// revoked: when DeleteUserSessions last ran for a user. A session read
	// from the database before then is never cached afterwards.
	revoked map[string]time.Time
}

// NewSessionStore takes the PGDB wrapper, never the raw connection: its queries
// use `?` placeholders, which only the wrapper converts for PostgreSQL.
func NewSessionStore(db *PGDB) *SessionStore {
	return &SessionStore{db: db, cache: make(map[string]cachedSession), revoked: make(map[string]time.Time)}
}

// CreateSession generates a random 64-char hex token, stores the session
// in the sessions table, and returns the token.
// Sessions expire after 30 days.
func (s *SessionStore) CreateSession(userID string, phone string, authMethod string) (string, error) {
	b := make([]byte, 32) // 32 bytes = 256 bits of randomness
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)

	now := time.Now().UTC()
	expiresAt := now.Add(sessionDuration)

	_, err := s.db.Exec(
		"INSERT INTO sessions (token, phone, user_id, role, created_at, last_used, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		token, phone, userID, "user", now, now, expiresAt,
	)
	if err != nil {
		return "", err
	}
	s.recordActivityDay(userID, now)

	return token, nil
}

// recordActivityDay notes that userID was active on t's UTC day. One row per
// user per day: repeats are no-ops. Errors are logged, never returned, so a
// metrics write can never break sign-in or a request.
func (s *SessionStore) recordActivityDay(userID string, t time.Time) {
	if userID == "" {
		return
	}
	if _, err := s.db.Exec(
		"INSERT INTO user_activity_days (user_id, day) VALUES (?, CAST(? AS DATE)) ON CONFLICT DO NOTHING",
		userID, t.UTC().Format("2006-01-02"),
	); err != nil {
		log.Printf("[warn] failed to record activity day: %v", err)
	}
}

func (s *SessionStore) GetSession(token string) (Session, bool) {
	// Check in-memory cache first
	s.mu.RLock()
	if cached, ok := s.cache[token]; ok && time.Now().Before(cached.expiresAt) {
		s.mu.RUnlock()
		return cached.session, true
	}
	s.mu.RUnlock()

	var session Session
	var phone sql.NullString
	var userID sql.NullString
	var displayName sql.NullString
	var email sql.NullString
	readAt := time.Now()
	// Join with users to get display_name and email. A deleted account has no
	// sessions, even one a sign-in wrote while the delete ran.
	err := s.db.QueryRow(
		`SELECT s.user_id, s.phone, s.role, s.created_at, u.display_name, u.email
		 FROM sessions s
		 LEFT JOIN users u ON s.user_id = u.id
		 WHERE s.token = ? AND s.expires_at > ?
		   AND NOT EXISTS (SELECT 1 FROM account_deletions d WHERE d.user_id = s.user_id)`,
		token, time.Now().UTC(),
	).Scan(&userID, &phone, &session.AuthMethod, &session.CreatedAt, &displayName, &email)
	if err != nil {
		return Session{}, false
	}
	session.PhoneNumber = phone.String
	session.UserID = userID.String
	_ = displayName
	_ = email
	if session.AuthMethod == "" {
		session.AuthMethod = "phone"
	}

	// Update last_used and record today's activity day (fire-and-forget).
	// This runs on a cache miss, so at least once per sessionCacheTTL of use.
	activeUserID := session.UserID
	go func() {
		defer recoverBackground("sessionLastUsed")
		now := time.Now().UTC()
		_, _ = s.db.Exec("UPDATE sessions SET last_used = ? WHERE token = ?", now, token)
		s.recordActivityDay(activeUserID, now)
	}()

	s.remember(token, session, readAt)
	return session, true
}

// remember caches a session read from the database at readAt, unless the
// user's sessions were revoked after that read: a lookup that raced
// DeleteUserSessions must not put a revoked session back in the cache.
func (s *SessionStore) remember(token string, session Session, readAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.revoked[session.UserID]; ok && !readAt.After(t) {
		return
	}
	s.cache[token] = cachedSession{session: session, expiresAt: time.Now().Add(sessionCacheTTL)}
	// Evict expired entries if cache grows large
	if len(s.cache) > 256 {
		now := time.Now()
		for k, v := range s.cache {
			if now.After(v.expiresAt) {
				delete(s.cache, k)
			}
		}
		for u, t := range s.revoked {
			if now.Sub(t) > sessionCacheTTL {
				delete(s.revoked, u)
			}
		}
	}
}

// DeleteUserSessions removes all sessions for a user (e.g. after password reset).
func (s *SessionStore) DeleteUserSessions(userID string) {
	s.ForgetCachedUser(userID)
	if _, err := s.db.Exec("DELETE FROM sessions WHERE user_id = ?", userID); err != nil {
		log.Printf("[warn] failed to delete sessions for user %s: %v", userID, err)
	}
}

// ForgetCachedUser drops userID's cached sessions, and keeps any lookup
// already in flight from caching one again, without touching the database:
// the next request reads the sessions table, which has the last word.
func (s *SessionStore) ForgetCachedUser(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked[userID] = time.Now()
	for k, v := range s.cache {
		if v.session.UserID == userID {
			delete(s.cache, k)
		}
	}
}

func (s *SessionStore) DeleteSession(token string) {
	s.mu.Lock()
	delete(s.cache, token)
	s.mu.Unlock()
	if _, err := s.db.Exec("DELETE FROM sessions WHERE token = ?", token); err != nil {
		log.Printf("[warn] failed to delete session: %v", err)
	}
}

// cleanExpiredBrandSessions removes brand portal sessions that can no longer
// authenticate. Called periodically next to SessionStore.CleanExpired.
func cleanExpiredBrandSessions(db dbExecer) {
	if _, err := db.Exec("DELETE FROM brand_sessions WHERE expires_at <= ?", time.Now().UTC()); err != nil {
		log.Printf("[warn] failed to clean expired brand sessions: %v", err)
	}
}

// CleanExpired removes expired sessions. Called periodically.
func (s *SessionStore) CleanExpired() {
	if _, err := s.db.Exec("DELETE FROM sessions WHERE expires_at <= ?", time.Now().UTC()); err != nil {
		log.Printf("[warn] failed to clean expired sessions: %v", err)
	}
}
