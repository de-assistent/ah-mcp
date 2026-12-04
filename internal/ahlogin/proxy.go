// Copyright (C) the gwillem/appie-go contributors
// Copyright (C) the mrserzhan/ah-mcp and Jelle7/ah-mcp contributors
// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Adapted from github.com/Jelle7/ah-mcp/auth.go @ 9ee133696d52ceeb689c3cde1d07eb8a1e0a7019 (AGPL-3.0)
// (itself derived from github.com/mrserzhan/ah-mcp/auth.go @ d10ddf8e554f9c52a796cd1bd7bd295cddb7e70e)
// and github.com/gwillem/appie-go/login.go @ 65f41abdeaffb4b990cc35525cc0f20837102e1c (AGPL-3.0).
//
// Changes: served from the main port (selected per sign-in by a one-time
// cookie) instead of a dedicated listener; works for any target scheme;
// cookies are sanitised on the final app redirect too; the selection cookie
// is never forwarded upstream.

package ahlogin

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
)

// maxRewriteBody bounds the size of a response body the proxy rewrites.
const maxRewriteBody = 8 << 20

// NewProxy returns a reverse proxy to the AH login host target, mounted at
// the root of publicOrigin (our AH_MCP_BASE_URL). The AH login page is a
// Next.js app whose runtime only recognises its own root-relative asset
// paths (/login/_next/...), so it cannot live under a path prefix; the
// caller decides which requests belong to a sign-in (see oauth's login
// cookie). The AH app redirect appie://login-exit is rewritten to
// callbackURL.
//
// Verified against the real login.ah.nl on 2026-10-01 (password, hCaptcha
// and 2FA (MFA) through to the callback).
func NewProxy(target *url.URL, publicOrigin, callbackURL string, logger *slog.Logger) http.Handler {
	publicOrigin = strings.TrimSuffix(publicOrigin, "/")
	insecure := strings.HasPrefix(strings.ToLower(publicOrigin), "http://")
	targetOrigin := target.Scheme + "://" + target.Host
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			pr.Out.Header.Del("Accept-Encoding")
			// Never forward client identity or our own credentials upstream.
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-Forwarded-For")
			pr.Out.Header.Del("Forwarded")
			pr.Out.Header.Del("Cookie")
			for _, c := range pr.In.Cookies() {
				if c.Name != LoginCookie {
					pr.Out.AddCookie(c)
				}
			}
			// AH may reject requests whose Origin/Referer name our host.
			if pr.In.Header.Get("Origin") != "" {
				pr.Out.Header.Set("Origin", targetOrigin)
			}
			if ref := pr.In.Header.Get("Referer"); ref != "" {
				pr.Out.Header.Set("Referer", strings.Replace(ref, publicOrigin, targetOrigin, 1))
			}
			// The page may send back a redirect URI we rewrote in an
			// earlier response: AH must see its own app redirect again.
			back := restoreForms(callbackURL)
			pr.Out.URL.RawQuery = replaceForms(pr.Out.URL.RawQuery, back)
			restoreRequestBody(pr.Out, back)
		},
		ModifyResponse: func(resp *http.Response) error {
			if err := rewriteResponse(resp, publicOrigin, callbackURL, targetOrigin, insecure); err != nil {
				return err
			}
			logAppRedirect(logger, resp)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Warn("login proxy upstream error", "method", r.Method, "err", err)
			http.Error(w, "Albert Heijn login is unreachable, try again later", http.StatusBadGateway)
		},
	}
}

// LoginCookie names the cookie that ties a browser to a pending sign-in.
// It is never forwarded to AH.
const LoginCookie = "ahmcp_login"

// redirectForms are the spellings of the app redirect a response may carry:
// plain, with JSON-escaped slashes, and URL-encoded.
func redirectForms(callbackURL string) [][2]string {
	return [][2]string{
		{AppRedirect, callbackURL},
		{strings.ReplaceAll(AppRedirect, "/", `\/`), strings.ReplaceAll(callbackURL, "/", `\/`)},
		{url.QueryEscape(AppRedirect), url.QueryEscape(callbackURL)},
	}
}

// restoreForms is redirectForms the other way round.
func restoreForms(callbackURL string) [][2]string {
	f := redirectForms(callbackURL)
	for i := range f {
		f[i][0], f[i][1] = f[i][1], f[i][0]
	}
	return f
}

func replaceForms(s string, forms [][2]string) string {
	for _, f := range forms {
		s = strings.ReplaceAll(s, f[0], f[1])
	}
	return s
}

// isText reports whether a response or request body may be rewritten:
// HTML, JavaScript, JSON, Next.js server-component payloads and other text.
func isText(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.HasPrefix(ct, "text/") || strings.Contains(ct, "javascript") || strings.Contains(ct, "json") ||
		strings.Contains(ct, "x-component") || strings.Contains(ct, "x-www-form-urlencoded") || strings.HasPrefix(ct, "multipart/form-data")
}

// restoreRequestBody puts AH's own app redirect back in a text request body
// (a form post or a Next.js server action) that carries our callback.
func restoreRequestBody(out *http.Request, back [][2]string) {
	if out.Body == nil || out.Body == http.NoBody || !isText(out.Header.Get("Content-Type")) {
		return
	}
	data, err := io.ReadAll(io.LimitReader(out.Body, maxRewriteBody+1))
	_ = out.Body.Close()
	if err != nil || len(data) > maxRewriteBody {
		out.Body = io.NopCloser(bytes.NewReader(nil))
		out.ContentLength = 0
		return
	}
	data = []byte(replaceForms(string(data), back))
	out.Body = io.NopCloser(bytes.NewReader(data))
	out.ContentLength = int64(len(data))
	out.Header.Set("Content-Length", strconv.Itoa(len(data)))
}

// logAppRedirect logs, at debug level, where an AH response still names the
// app (after rewriting), so a changed AH login flow can be found with
// `ah-mcp login --debug`. Only header names and the path are logged, never
// values: the app redirect carries the sign-in code.
func logAppRedirect(logger *slog.Logger, resp *http.Response) {
	if logger == nil || !logger.Enabled(resp.Request.Context(), slog.LevelDebug) {
		return
	}
	var where []string
	for k, vs := range resp.Header {
		for _, v := range vs {
			if strings.Contains(strings.ToLower(v), "appie:") {
				where = append(where, "header "+k)
			}
		}
	}
	if isText(resp.Header.Get("Content-Type")) && resp.Body != nil {
		data, _ := io.ReadAll(resp.Body)
		resp.Body = io.NopCloser(bytes.NewReader(data))
		if bytes.Contains(bytes.ToLower(data), []byte("appie:")) {
			where = append(where, "body")
		}
	}
	logger.Debug("login proxy response", "method", resp.Request.Method, "path", resp.Request.URL.Path,
		"status", resp.StatusCode, "content_type", resp.Header.Get("Content-Type"), "appie_left_in", strings.Join(where, ","))
}

// rewriteResponse intercepts AH login responses:
//   - rewrites appie:// Location redirects to callbackURL
//   - rewrites Location headers pointing at the login host to our origin
//   - strips security headers that block the proxy
//   - sanitises cookies
//   - replaces appie:// and login-host URLs in HTML/JS/JSON bodies
func rewriteResponse(resp *http.Response, publicOrigin, callbackURL, targetOrigin string, insecure bool) error {
	appRedirect := false
	if loc := resp.Header.Get("Location"); loc != "" {
		switch {
		case strings.HasPrefix(loc, "appie://"):
			u, err := url.Parse(loc)
			if err != nil {
				return fmt.Errorf("parse app redirect: %w", err)
			}
			resp.Header.Set("Location", callbackURL+"?"+u.Query().Encode())
			appRedirect = true
		case strings.HasPrefix(loc, targetOrigin):
			resp.Header.Set("Location", publicOrigin+strings.TrimPrefix(loc, targetOrigin))
		}
	}

	// Headers and cookies are rewritten on every response, including the
	// final app redirect (the upstream code returned early there and let
	// AH's Domain/SameSite attributes through).
	resp.Header.Del("Content-Security-Policy")
	resp.Header.Del("Content-Security-Policy-Report-Only")
	resp.Header.Del("Strict-Transport-Security")
	resp.Header.Del("X-Frame-Options")

	// Other headers may carry the app redirect too, such as Next.js's
	// x-action-redirect after a server action.
	for k, vs := range resp.Header {
		if k == "Location" || k == "Set-Cookie" {
			continue
		}
		for i, v := range vs {
			vs[i] = replaceForms(v, redirectForms(callbackURL))
		}
	}

	if cookies := resp.Header.Values("Set-Cookie"); len(cookies) > 0 {
		resp.Header.Del("Set-Cookie")
		for _, c := range cookies {
			resp.Header.Add("Set-Cookie", SanitizeCookie(c, insecure))
		}
	}

	if appRedirect {
		return nil
	}
	if !isText(resp.Header.Get("Content-Type")) {
		return nil
	}
	body, err := readBody(resp)
	if err != nil {
		return err
	}
	body = []byte(replaceForms(string(body), redirectForms(callbackURL)))
	body = bytes.ReplaceAll(body, []byte(targetOrigin), []byte(publicOrigin))
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	resp.Header.Del("Content-Encoding")
	return nil
}

// SanitizeCookie strips Domain (it names the AH host, not ours) and
// SameSite from a Set-Cookie value, and Secure too when the browser reaches
// us over plain HTTP (local development only).
func SanitizeCookie(cookie string, insecure bool) string {
	parts := strings.Split(cookie, ";")
	out := parts[:1]
	for _, p := range parts[1:] {
		attr := strings.ToLower(strings.TrimSpace(p))
		switch {
		case attr == "secure":
			if !insecure {
				out = append(out, p)
			}
		case strings.HasPrefix(attr, "samesite"), strings.HasPrefix(attr, "domain"):
		default:
			out = append(out, p)
		}
	}
	return strings.Join(out, ";")
}

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	var r io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	data, err := io.ReadAll(io.LimitReader(r, maxRewriteBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRewriteBody {
		return nil, fmt.Errorf("login page response too large")
	}
	return data, nil
}

// IsRouterFetch reports whether r is a Next.js client-router fetch (the
// AH login page following a redirect to our callback in the background).
// Such a fetch must not spend the one-time sign-in code: the browser opens
// the URL as a page right after.
func IsRouterFetch(r *http.Request) bool {
	return r.Header.Get("RSC") != "" || r.Header.Get("Next-Router-State-Tree") != ""
}

// DeclineRouterFetch answers a router fetch with a plain response, which
// makes Next.js open the URL as a full page instead.
func DeclineRouterFetch(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
