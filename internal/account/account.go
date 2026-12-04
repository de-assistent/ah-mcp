// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package account keeps the one Albert Heijn sign-in of account mode: a
// server behind a relay (De Assistent) that acts for one AH account for
// everyone who uses it. The AH tokens live in a file only the server's user
// can read; the server refreshes them itself and writes the rotated pair
// back, so only this process may use the file.
package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fedorov-xyz/ah-mcp/internal/ahlogin"
	"github.com/fedorov-xyz/ah-mcp/internal/session"
)

// refreshMargin refreshes the AH access token this long before it expires.
const refreshMargin = 2 * time.Minute

// ErrSignInNeeded means there is no usable sign-in: run `ah-mcp login`.
var ErrSignInNeeded = errors.New("account: Albert Heijn sign-in missing or expired; run `ah-mcp login` on this machine")

// Refresher renews AH tokens (implemented by *ahlogin.Client).
type Refresher interface {
	Refresh(ctx context.Context, refreshToken string) (ahlogin.Tokens, error)
}

// file is the on-disk form. It holds secrets: never log it.
type file struct {
	V            int       `json:"v"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	MemberID     string    `json:"member_id"`
	Email        string    `json:"email"`
}

// ErrNotSaved wraps a failure to write the rotated tokens back. The session
// that comes with it still works: AH has already rotated the refresh token,
// so the new pair lives in memory until the next successful write.
var ErrNotSaved = errors.New("account: refreshed tokens not saved")

// Store is the signed-in account. It reads the file again when it changes on
// disk (a new `ah-mcp login` while the server runs), so the server never
// writes an older sign-in over a newer one.
type Store struct {
	path string
	auth Refresher
	now  func() time.Time

	mu      sync.Mutex
	data    file
	modTime time.Time
}

// Open returns the store for path. The file may not exist yet: until it
// does, Session returns ErrSignInNeeded.
func Open(path string, auth Refresher, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{path: path, auth: auth, now: now}
}

// reload reads the file when its modification time differs from the one
// last read or written.
func (s *Store) reload() error {
	st, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.data, s.modTime = file{}, time.Time{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("account: read %s: %w", s.path, err)
	}
	if st.ModTime().Equal(s.modTime) && s.data.RefreshToken != "" {
		return nil
	}
	b, err := os.ReadFile(s.path) //nolint:gosec // operator-configured path
	if err != nil {
		return fmt.Errorf("account: read %s: %w", s.path, err)
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("account: %s is not a valid account file", s.path)
	}
	s.data, s.modTime = f, st.ModTime()
	return nil
}

// Session returns the account's session, refreshing the AH tokens first
// when they are about to expire. A failed refresh means the sign-in is gone
// (AH revoked it, or another process used the refresh token).
func (s *Store) Session(ctx context.Context) (session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reload(); err != nil {
		return session.Session{}, err
	}
	if s.data.RefreshToken == "" || s.data.MemberID == "" {
		return session.Session{}, ErrSignInNeeded
	}
	var saveErr error
	if s.data.AccessToken == "" || !s.now().Add(refreshMargin).Before(s.data.ExpiresAt) {
		t, err := s.auth.Refresh(ctx, s.data.RefreshToken)
		if err != nil {
			return session.Session{}, ErrSignInNeeded
		}
		next := s.data
		next.AccessToken, next.RefreshToken, next.ExpiresAt = t.AccessToken, t.RefreshToken, t.ExpiresAt
		// AH has already rotated the refresh token: keep the new pair in
		// memory even if writing fails.
		s.data = next
		if err := write(s.path, next); err != nil {
			saveErr = fmt.Errorf("%w: %w", ErrNotSaved, err)
		} else if st, err := os.Stat(s.path); err == nil {
			s.modTime = st.ModTime()
		}
	}
	return session.Session{
		MemberID: s.data.MemberID, Email: s.data.Email,
		AHAccessToken: s.data.AccessToken, AHExpiresAt: s.data.ExpiresAt, ClientHash: "account",
	}, saveErr
}

// Save writes a fresh sign-in.
func Save(path string, t ahlogin.Tokens, m ahlogin.Member) error {
	return write(path, file{V: 1, AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, ExpiresAt: t.ExpiresAt, MemberID: m.ID, Email: m.Email})
}

// write replaces the file atomically, readable only by its owner.
func write(path string, f file) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("account: create folder: %w", err)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".account-*")
	if err != nil {
		return fmt.Errorf("account: write: %w", err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("account: write: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("account: write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("account: write: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("account: write: %w", err)
	}
	return nil
}

// ReadToken reads the static bearer token the relay sends. It must be at
// least 32 characters.
func ReadToken(path string) (string, error) {
	if path == "" {
		return "", errors.New("account: no token file")
	}
	b, err := os.ReadFile(path) //nolint:gosec // operator-configured path
	if err != nil {
		return "", fmt.Errorf("account: read token file: %w", err)
	}
	tok := string(bytes.TrimSpace(b))
	if len(tok) < 32 {
		return "", errors.New("account: the token in the token file must be at least 32 characters")
	}
	return tok, nil
}

// NewToken returns a random bearer token (256 bits, base64url).
func NewToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(b)
}

// EnsureToken creates the token file with a random token if it does not
// exist yet, readable only by its owner.
func EnsureToken(path string, random func() string) (created bool, err error) {
	if random == nil {
		random = NewToken
	}
	if _, err := os.Stat(path); err == nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // operator-configured path
	if err != nil {
		return false, err
	}
	if _, err := f.WriteString(random() + "\n"); err != nil {
		_ = f.Close()
		return false, err
	}
	return true, f.Close()
}
