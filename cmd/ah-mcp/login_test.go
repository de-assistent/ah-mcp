package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fedorov-xyz/ah-mcp/internal/account"
	"github.com/fedorov-xyz/ah-mcp/internal/ahlogin"
	"github.com/fedorov-xyz/ah-mcp/internal/testutil/fakeah"
)

func TestLoginSavesTheAccountAndCreatesTheToken(t *testing.T) {
	f := fakeah.New(t)
	old := newLoginClient
	newLoginClient = func() *ahlogin.Client { return ahlogin.New(f.URL(), f.URL(), nil) }
	t.Cleanup(func() { newLoginClient = old })

	dir := t.TempDir()
	acct, tokFile := filepath.Join(dir, "account.json"), filepath.Join(dir, "token")
	env := envOf(map[string]string{"AH_MCP_ACCOUNT_FILE": acct, "AH_MCP_TOKEN_FILE": tokFile})

	page := make(chan string, 1)
	browse := func(u string) error {
		go func() {
			// The AH page's router first fetches the callback in the
			// background; that must not spend the code.
			cb := strings.Replace(u, loginStartPath, loginCallbackPath, 1) + "?code=" + fakeah.LoginCode
			rq, _ := http.NewRequest("GET", cb, nil)
			rq.Header.Set("RSC", "1")
			if resp, err := http.DefaultClient.Do(rq); err == nil {
				resp.Body.Close()
			}
			jar, _ := cookiejar.New(nil)
			resp, err := (&http.Client{Jar: jar}).Get(u) // start → AH login → callback
			if err != nil {
				page <- err.Error()
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			page <- string(b)
		}()
		return nil
	}
	var out, errb bytes.Buffer
	if code := login([]string{"--port", "0"}, env, &out, &errb, browse); code != 0 {
		t.Fatalf("login: %d %s", code, errb.String())
	}
	if p := <-page; !strings.Contains(p, "Signed in") || !strings.Contains(p, "test.user@example.com") {
		t.Fatalf("page: %s", p)
	}
	if f.ExchangeCalls.Load() != 1 {
		t.Fatalf("exchanges = %d", f.ExchangeCalls.Load())
	}
	if st, err := os.Stat(acct); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("account file: %v", err)
	}
	tok, err := account.ReadToken(tokFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String()+errb.String(), tok) {
		t.Fatal("the relay token was printed")
	}
	if !strings.Contains(out.String(), "Created the relay token") {
		t.Fatalf("out: %s", out.String())
	}
}

func TestAccountModeNeedsTheTokenFile(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	code := run(nil, envOf(map[string]string{"AH_MCP_ACCOUNT_FILE": filepath.Join(dir, "a.json"), "AH_MCP_TOKEN_FILE": filepath.Join(dir, "missing")}), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "ah-mcp login") {
		t.Fatalf("code=%d stderr=%s", code, errb.String())
	}
}
