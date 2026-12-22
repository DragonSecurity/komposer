package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/DragonSecurity/komposer/internal/console"
	"github.com/DragonSecurity/komposer/internal/stacks"
)

// Only the console WebSocket skips the bearer token; it checks a ticket
// itself. Everything near it still needs the token.
func TestRequireTokenConsoleExemption(t *testing.T) {
	reached := false
	h := RequireToken("0123456789abcdef", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	for path, want := range map[string]bool{
		"/api/console":                true,
		"/api/console/":               false,
		"/api/consolex":               false,
		"/api/stacks/blog/console":    false,
		"/api/console?x=/api/console": true, // the query is not part of the path
		"/api/stacks":                 false,
	} {
		reached = false
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if reached != want {
			t.Errorf("%s: reached handler = %v, want %v (status %d)", path, reached, want, rec.Code)
		}
		if !want && rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", path, rec.Code)
		}
	}
}

func TestMapConsoleErr(t *testing.T) {
	for err, want := range map[error]int{
		console.ErrNotFound:   http.StatusNotFound,
		console.ErrNotRunning: http.StatusConflict,
		console.ErrBusy:       http.StatusTooManyRequests,
		console.ErrNoShell:    http.StatusUnprocessableEntity,
		fmt.Errorf("%w: bad quoting", console.ErrInvalid): http.StatusUnprocessableEntity,
		stacks.ErrNotFound: http.StatusNotFound,
	} {
		var se huma.StatusError
		if !errors.As(mapConsoleErr(err), &se) || se.GetStatus() != want {
			t.Errorf("%v: got %v, want status %d", err, mapConsoleErr(err), want)
		}
	}
}
