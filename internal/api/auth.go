package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// RequireToken guards every /api/ route except the OpenAPI document and docs
// with a bearer token.
//
// The API runs docker compose, which is root on the host, so it is never
// served unauthenticated — not even on loopback, where any web page the
// operator visits could otherwise reach it via DNS rebinding.
func RequireToken(token string, next http.Handler) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The console WebSocket authenticates with a ticket, minted with the
		// token, since browsers cannot set this header on a WebSocket.
		if !strings.HasPrefix(r.URL.Path, "/api/") || publicPath(r.URL.Path) || r.URL.Path == ConsolePath {
			next.ServeHTTP(w, r)
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="komposer"`)
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"title":"Unauthorized","status":401,"detail":"missing or invalid bearer token"}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func publicPath(p string) bool {
	return strings.HasPrefix(p, "/api/openapi") || p == "/api/docs" || strings.HasPrefix(p, "/api/schemas/")
}

// LoadOrCreateToken returns the token from the file at path, generating and
// saving a random one (mode 0600) on first run.
func LoadOrCreateToken(path string) (token string, created bool, err error) {
	b, err := os.ReadFile(path)
	if err == nil {
		t := strings.TrimSpace(string(b))
		if len(t) < 16 {
			return "", false, fmt.Errorf("token in %s is shorter than 16 characters", path)
		}
		return t, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", false, err
	}
	t := hex.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", false, err
	}
	if err := os.WriteFile(path, []byte(t+"\n"), 0o600); err != nil {
		return "", false, err
	}
	return t, true, nil
}
