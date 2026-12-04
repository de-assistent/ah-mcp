// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/fedorov-xyz/ah-mcp/internal/account"
	"github.com/fedorov-xyz/ah-mcp/internal/ahlogin"
	"github.com/fedorov-xyz/ah-mcp/internal/config"
	"github.com/fedorov-xyz/ah-mcp/internal/logx"
)

// Paths of the one-off sign-in server. Everything else is the AH login page,
// relayed (its Next.js app needs the root).
const (
	loginStartPath    = "/ah-mcp/start"
	loginCallbackPath = "/ah-mcp/callback"
	loginTimeout      = 10 * time.Minute
	defaultLoginPort  = 8091
)

// newLoginClient talks to AH (tests point it at a fake).
var newLoginClient = func() *ahlogin.Client { return ahlogin.New("", "", nil) }

// login signs the server's one AH account in for account mode: it serves the
// AH login page on http://127.0.0.1:<port> (hCaptcha rejects "localhost"),
// takes the code AH hands back, and saves the tokens to AH_MCP_ACCOUNT_FILE.
// It also creates AH_MCP_TOKEN_FILE, the relay's bearer, when missing.
func login(args []string, getenv config.Getenv, stdout, stderr io.Writer, browse func(string) error) int {
	fs := flag.NewFlagSet("ah-mcp login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	port := fs.Int("port", defaultLoginPort, "local port for the sign-in page")
	noBrowser := fs.Bool("no-browser", false, "print the sign-in address instead of opening a browser")
	debug := fs.Bool("debug", false, "log each relayed AH response (paths and content types, never values)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	accountFile, tokenFile := getenv("AH_MCP_ACCOUNT_FILE"), getenv("AH_MCP_TOKEN_FILE")
	if accountFile == "" || tokenFile == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			fmt.Fprintf(stderr, "ah-mcp login: set AH_MCP_ACCOUNT_FILE and AH_MCP_TOKEN_FILE (%v)\n", err)
			return 1
		}
		if accountFile == "" {
			accountFile = filepath.Join(dir, "ah-mcp", "account.json")
		}
		if tokenFile == "" {
			tokenFile = filepath.Join(dir, "ah-mcp", "token")
		}
	}
	level := slog.LevelWarn
	if *debug {
		level = slog.LevelDebug
	}
	logger := logx.New(stderr, level)

	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		fmt.Fprintf(stderr, "ah-mcp login: %v (pick another --port)\n", err)
		return 1
	}
	base := "http://" + ln.Addr().String()
	ahAuth := newLoginClient()
	target, err := url.Parse(ahAuth.LoginBase)
	if err != nil {
		fmt.Fprintf(stderr, "ah-mcp login: %v\n", err)
		return 1
	}

	done := make(chan ahlogin.Member, 1)
	failed := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+loginStartPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, ahlogin.LoginPath(), http.StatusFound)
	})
	var (
		mu       sync.Mutex
		signedIn *ahlogin.Member
	)
	mux.HandleFunc("GET "+loginCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if ahlogin.IsRouterFetch(r) {
			ahlogin.DeclineRouterFetch(w)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if signedIn != nil { // a second visit: the code is spent already
			loginPage(w, http.StatusOK, "Signed in", "ah-mcp now acts for "+signedIn.Email+". You can close this window.")
			return
		}
		m, err := finishLogin(r.Context(), ahAuth, r.URL.Query().Get("code"), accountFile)
		if err != nil {
			loginPage(w, http.StatusBadGateway, "Sign-in failed", "Sign-in failed: "+err.Error()+". Run ah-mcp login again.")
			select {
			case failed <- err:
			default:
			}
			return
		}
		signedIn = &m
		loginPage(w, http.StatusOK, "Signed in", "ah-mcp now acts for "+m.Email+". You can close this window.")
		select {
		case done <- m:
		default:
		}
	})
	mux.Handle("/", ahlogin.NewProxy(target, base, base+loginCallbackPath, logger))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	start := base + loginStartPath
	if *noBrowser || browse == nil || browse(start) != nil {
		fmt.Fprintf(stdout, "Open %s in a browser on this machine and sign in to Albert Heijn.\n", start)
	} else {
		fmt.Fprintf(stdout, "Sign in to Albert Heijn in the browser window that opened (%s).\n", start)
	}

	select {
	case m := <-done:
		fmt.Fprintf(stdout, "Signed in as %s. Saved to %s.\n", m.Email, accountFile)
	case err := <-failed:
		fmt.Fprintf(stderr, "ah-mcp login: %v\n", err)
		return 1
	case <-time.After(loginTimeout):
		fmt.Fprintln(stderr, "ah-mcp login: timed out waiting for the sign-in")
		return 1
	}

	created, err := account.EnsureToken(tokenFile, nil)
	if err != nil {
		fmt.Fprintf(stderr, "ah-mcp login: token file: %v\n", err)
		return 1
	}
	if created {
		fmt.Fprintf(stdout, "Created the relay token in %s (readable by you only). Point the relay route's token at that file.\n", tokenFile)
	}
	fmt.Fprintln(stdout, "A running server picks up the new sign-in on its next request.")
	return 0
}

// finishLogin trades the code for tokens and saves them.
func finishLogin(ctx context.Context, ahAuth *ahlogin.Client, code, accountFile string) (ahlogin.Member, error) {
	if code == "" {
		return ahlogin.Member{}, errors.New("the Albert Heijn sign-in was not completed")
	}
	t, err := ahAuth.Exchange(ctx, code)
	if err != nil {
		return ahlogin.Member{}, errors.New("the sign-in code was not accepted by Albert Heijn")
	}
	m, err := ahAuth.Member(ctx, t.AccessToken)
	if err != nil {
		return ahlogin.Member{}, errors.New("could not read the Albert Heijn account")
	}
	if err := account.Save(accountFile, t, m); err != nil {
		return ahlogin.Member{}, fmt.Errorf("could not save the sign-in: %w", err)
	}
	return m, nil
}

func loginPage(w http.ResponseWriter, status int, title, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>%s</title><body style="font-family:system-ui;max-width:32rem;margin:4rem auto"><h1>%s</h1><p>%s</p>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(msg))
}

// openBrowser opens url in the default browser (macOS and Linux desktops).
func openBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start() //nolint:gosec // our own loopback URL
	case "linux":
		return exec.Command("xdg-open", u).Start() //nolint:gosec // our own loopback URL
	default:
		return errors.New("no browser opener")
	}
}
