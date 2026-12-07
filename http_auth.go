package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultSessionCookieName = "kachingo_session"
	defaultCSRFCookieName    = "kachingo_csrf"
	csrfHeaderName           = "X-CSRF-Token"
	cookieAuthHeaderName     = "X-Kachingo-Auth"
)

type authCookieConfig struct {
	sessionName  string
	csrfName     string
	secure       bool
	publicOrigin string
}

type authSessionContext struct {
	digest string
	cookie bool
}

type authSessionContextKey struct{}

var errInvalidCookieCSRF = errors.New("invalid CSRF token")

func newCSRFToken() (string, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	return token, tokenDigest(token), nil
}

func defaultAuthCookieConfig(secure bool) authCookieConfig {
	return authCookieConfig{sessionName: defaultSessionCookieName, csrfName: defaultCSRFCookieName, secure: secure}
}

func (config authCookieConfig) normalized() authCookieConfig {
	if config.sessionName == "" {
		config.sessionName = defaultSessionCookieName
	}
	if config.csrfName == "" {
		config.csrfName = defaultCSRFCookieName
	}
	return config
}

func parseAuthCookieConfig(secureValue, publicOrigin string) (authCookieConfig, error) {
	secure := true
	switch strings.TrimSpace(strings.ToLower(secureValue)) {
	case "", "true":
	case "false":
		secure = false
	default:
		return authCookieConfig{}, errors.New("COOKIE_SECURE must be true or false")
	}
	config := defaultAuthCookieConfig(secure)
	config.publicOrigin = strings.TrimRight(strings.TrimSpace(publicOrigin), "/")
	if config.publicOrigin != "" {
		parsed, err := url.Parse(config.publicOrigin)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
			return authCookieConfig{}, errors.New("PUBLIC_ORIGIN must be an absolute origin without path")
		}
		if parsed.Scheme != "https" && parsed.Scheme != "http" {
			return authCookieConfig{}, errors.New("PUBLIC_ORIGIN scheme must be http or https")
		}
		if parsed.Scheme == "https" && !secure {
			return authCookieConfig{}, errors.New("COOKIE_SECURE cannot be false with an https PUBLIC_ORIGIN")
		}
	}
	return config, nil
}

func requestOrigin(r *http.Request, config authCookieConfig) string {
	if config.publicOrigin != "" {
		return config.publicOrigin
	}
	return normalizedRequestOrigin(r)
}

func canonicalOrigin(value string) (string, bool) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" && parsed.Path != "/" {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host, true
}

func sameOriginRequest(r *http.Request, config authCookieConfig) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || strings.EqualFold(origin, "null") {
		return false
	}
	request, requestOK := canonicalOrigin(requestOrigin(r, config))
	provided, providedOK := canonicalOrigin(origin)
	return requestOK && providedOK && subtle.ConstantTimeCompare([]byte(request), []byte(provided)) == 1
}

func safeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

func validCSRFRequest(r *http.Request, config authCookieConfig, expectedHash string) bool {
	config = config.normalized()
	if !sameOriginRequest(r, config) {
		return false
	}
	cookie, err := r.Cookie(config.csrfName)
	if err != nil || cookie.Value == "" {
		return false
	}
	header := r.Header.Get(csrfHeaderName)
	if header == "" || len(header) != len(cookie.Value) || subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) != 1 {
		return false
	}
	hash := tokenDigest(cookie.Value)
	return len(hash) == len(expectedHash) && subtle.ConstantTimeCompare([]byte(hash), []byte(expectedHash)) == 1
}

func authSessionFromRequest(r *http.Request) (authSessionContext, bool) {
	session, ok := r.Context().Value(authSessionContextKey{}).(authSessionContext)
	return session, ok
}

func withAuthSession(r *http.Request, session authSessionContext) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authSessionContextKey{}, session))
}

func cookieSessionToken(r *http.Request, config authCookieConfig) (string, bool) {
	cookie, err := r.Cookie(config.normalized().sessionName)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return cookie.Value, true
}

func writeAuthCookies(w http.ResponseWriter, config authCookieConfig, sessionToken, csrfToken string, expiresAt time.Time) {
	config = config.normalized()
	maxAge := int(time.Until(expiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{Name: config.sessionName, Value: sessionToken, Path: "/api/v1", Expires: expiresAt.UTC(), MaxAge: maxAge, HttpOnly: true, Secure: config.secure, SameSite: http.SameSiteStrictMode})
	http.SetCookie(w, &http.Cookie{Name: config.csrfName, Value: csrfToken, Path: "/", Expires: expiresAt.UTC(), MaxAge: maxAge, HttpOnly: false, Secure: config.secure, SameSite: http.SameSiteStrictMode})
}

func clearAuthCookies(w http.ResponseWriter, config authCookieConfig) {
	config = config.normalized()
	http.SetCookie(w, &http.Cookie{Name: config.sessionName, Value: "", Path: "/api/v1", MaxAge: -1, HttpOnly: true, Secure: config.secure, SameSite: http.SameSiteStrictMode})
	http.SetCookie(w, &http.Cookie{Name: config.csrfName, Value: "", Path: "/", MaxAge: -1, HttpOnly: false, Secure: config.secure, SameSite: http.SameSiteStrictMode})
}

func normalizedRequestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
