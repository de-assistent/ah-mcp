package server_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fedorov-xyz/ah-mcp/internal/account"
	"github.com/fedorov-xyz/ah-mcp/internal/ah"
	"github.com/fedorov-xyz/ah-mcp/internal/ahlogin"
	"github.com/fedorov-xyz/ah-mcp/internal/cache"
	"github.com/fedorov-xyz/ah-mcp/internal/config"
	"github.com/fedorov-xyz/ah-mcp/internal/server"
	"github.com/fedorov-xyz/ah-mcp/internal/testutil/fakeah"
	"github.com/fedorov-xyz/ah-mcp/internal/tools"
)

const relayToken = "relay-token-0123456789-0123456789-0123456789"

func newAccountStack(t *testing.T) (*stack, string) {
	t.Helper()
	s := &stack{t: t, fake: fakeah.New(t), logs: &bytes.Buffer{}, client: &http.Client{}}
	var h http.Handler
	s.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(s.ts.Close)
	s.cfg = &config.Config{BaseURL: s.ts.URL, AllowedOrigins: []string{s.ts.URL}}
	logger := slog.New(slog.NewJSONHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	path := filepath.Join(t.TempDir(), "account.json")
	deps := &tools.Deps{AH: ah.NewFactory(s.fake.URL()), Cache: cache.New(100), Version: "e2e", Started: time.Now(), Logger: logger,
		NoSession: "sign-in missing: run ah-mcp login"}
	h = server.New(server.Options{Config: s.cfg, Tools: deps, Logger: logger,
		Account: account.Open(path, ahlogin.New(s.fake.URL(), s.fake.URL(), nil), nil), Token: relayToken})
	return s, path
}

func TestAccountModeBearer(t *testing.T) {
	s, _ := newAccountStack(t)
	for _, tok := range []string{"", "wrong", relayToken + "x", strings.ToUpper(relayToken)} {
		c := &rpcClient{s: s, token: tok}
		if resp, _ := c.send("initialize", map[string]any{}, false); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: status %d", tok, resp.StatusCode)
		}
	}
	// Only /healthz and /mcp exist: no OAuth, no login proxy.
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/oauth/register", "/login"} {
		if resp := s.get(p); resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if resp := s.get("/healthz"); resp.StatusCode != 200 {
		t.Errorf("healthz: %d", resp.StatusCode)
	}
}

func TestAccountModeBeforeAndAfterSignIn(t *testing.T) {
	s, path := newAccountStack(t)
	c := &rpcClient{s: s, token: relayToken}
	_, init := c.send("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "e2e", "version": "1"}}, false)
	if init["result"] == nil {
		t.Fatalf("initialize without a sign-in: %v", init)
	}
	c.send("notifications/initialized", nil, true)

	// No sign-in yet: the tool says what to do.
	_, call := c.send("tools/call", map[string]any{"name": "ah_whoami", "arguments": map[string]any{}}, false)
	res := call["result"].(map[string]any)
	if res["isError"] != true || !strings.Contains(fmt.Sprint(res["content"]), "run ah-mcp login") {
		t.Fatalf("without sign-in: %v", call)
	}

	// `ah-mcp login` writes the file; the next request uses it.
	tok, err := ahlogin.New(s.fake.URL(), s.fake.URL(), nil).Exchange(context.Background(), fakeah.LoginCode)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.Save(path, tok, ahlogin.Member{ID: fakeah.MemberID, Email: "test.user@example.com"}); err != nil {
		t.Fatal(err)
	}
	_, call = c.send("tools/call", map[string]any{"name": "ah_whoami", "arguments": map[string]any{}}, false)
	res = call["result"].(map[string]any)
	if res["isError"] == true || !strings.Contains(fmt.Sprint(res["structuredContent"]), "*********0017") {
		t.Fatalf("after sign-in: %v", call)
	}
	if strings.Contains(s.logs.String(), relayToken) || strings.Contains(s.logs.String(), tok.AccessToken) {
		t.Error("logs leak a token")
	}
}
