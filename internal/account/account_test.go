package account_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fedorov-xyz/ah-mcp/internal/account"
	"github.com/fedorov-xyz/ah-mcp/internal/ahlogin"
	"github.com/fedorov-xyz/ah-mcp/internal/testutil/fakeah"
)

func signIn(t *testing.T, f *fakeah.Fake, path string) ahlogin.Tokens {
	t.Helper()
	c := ahlogin.New(f.URL(), f.URL(), nil)
	tok, err := c.Exchange(context.Background(), fakeah.LoginCode)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.Save(path, tok, ahlogin.Member{ID: fakeah.MemberID, Email: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestNoFileMeansSignInNeeded(t *testing.T) {
	f := fakeah.New(t)
	s := account.Open(filepath.Join(t.TempDir(), "account.json"), ahlogin.New(f.URL(), f.URL(), nil), nil)
	if _, err := s.Session(context.Background()); !errors.Is(err, account.ErrSignInNeeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionRefreshesAndSavesTheRotatedPair(t *testing.T) {
	f := fakeah.New(t)
	path := filepath.Join(t.TempDir(), "sub", "account.json")
	first := signIn(t, f, path)
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode().Perm())
	}

	now := time.Now()
	clock := func() time.Time { return now }
	s := account.Open(path, ahlogin.New(f.URL(), f.URL(), nil), clock)
	sess, err := s.Session(context.Background())
	if err != nil || sess.AHAccessToken != first.AccessToken || sess.MemberID != fakeah.MemberID || f.RefreshCalls.Load() != 0 {
		t.Fatalf("fresh token: %v %+v %d", err, sess, f.RefreshCalls.Load())
	}

	// Close to expiry: refresh once, keep the new pair in memory and on disk.
	now = first.ExpiresAt.Add(-time.Minute)
	sess, err = s.Session(context.Background())
	if err != nil || sess.AHAccessToken == first.AccessToken || f.RefreshCalls.Load() != 1 {
		t.Fatalf("refresh: %v %+v %d", err, sess, f.RefreshCalls.Load())
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), first.RefreshToken) || !strings.Contains(string(b), sess.AHAccessToken) {
		t.Fatal("rotated pair not written")
	}
	// A second store (a restart) uses the saved pair.
	now = time.Now()
	again, err := account.Open(path, ahlogin.New(f.URL(), f.URL(), nil), clock).Session(context.Background())
	if err != nil || again.AHAccessToken != sess.AHAccessToken {
		t.Fatalf("restart: %v", err)
	}
}

func TestRejectedRefreshMeansSignInNeeded(t *testing.T) {
	f := fakeah.New(t)
	path := filepath.Join(t.TempDir(), "account.json")
	tok := signIn(t, f, path)
	f.RejectRefreshes()
	s := account.Open(path, ahlogin.New(f.URL(), f.URL(), nil), func() time.Time { return tok.ExpiresAt })
	if _, err := s.Session(context.Background()); !errors.Is(err, account.ErrSignInNeeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestANewLoginReplacesTheOneInMemory(t *testing.T) {
	f := fakeah.New(t)
	path := filepath.Join(t.TempDir(), "account.json")
	signIn(t, f, path)
	s := account.Open(path, ahlogin.New(f.URL(), f.URL(), nil), nil)
	if _, err := s.Session(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // a distinct modification time
	second := signIn(t, f, path)
	sess, err := s.Session(context.Background())
	if err != nil || sess.AHAccessToken != second.AccessToken {
		t.Fatalf("still the old sign-in: %v", err)
	}
}

func TestTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d", "token")
	created, err := account.EnsureToken(path, nil)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	tok, err := account.ReadToken(path)
	if err != nil || len(tok) < 43 {
		t.Fatalf("read: %q %v", tok, err)
	}
	if created, err := account.EnsureToken(path, func() string { return "other" }); err != nil || created {
		t.Fatal("an existing token file was replaced")
	}
	if again, _ := account.ReadToken(path); again != tok {
		t.Fatal("token changed")
	}
	short := filepath.Join(t.TempDir(), "short")
	_ = os.WriteFile(short, []byte("too-short\n"), 0o600)
	if _, err := account.ReadToken(short); err == nil {
		t.Fatal("short token accepted")
	}
	if account.NewToken() == account.NewToken() {
		t.Fatal("tokens repeat")
	}
}
