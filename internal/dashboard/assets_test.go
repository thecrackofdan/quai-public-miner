// SPDX-License-Identifier: GPL-3.0-only
package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSceneAsset(t *testing.T) {
	serve := func(method, path, host string) *httptest.ResponseRecorder {
		d := &dashboard{}
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		d.serve(w, r)
		return w
	}

	t.Run("served with asset security headers", func(t *testing.T) {
		w := serve("GET", "/scene.js", "localhost:8080")
		if w.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", w.Code)
		}
		for name, want := range map[string]string{
			"Content-Type":            "text/javascript; charset=utf-8",
			"Cache-Control":           "no-store",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'",
		} {
			if got := w.Header().Get(name); got != want {
				t.Fatalf("%s = %q, want %q", name, got, want)
			}
		}
		body := w.Body.String()
		if len(body) == 0 {
			t.Fatal("empty scene bundle")
		}
		if strings.Contains(body, "unsafe-inline") {
			t.Fatal("bundle text trips the no unsafe-inline policy")
		}
	})

	t.Run("foreign Host is refused", func(t *testing.T) {
		if w := serve("GET", "/scene.js", "miner.example"); w.Code != http.StatusForbidden {
			t.Fatalf("status %d, want 403", w.Code)
		}
	})

	t.Run("write methods are refused", func(t *testing.T) {
		w := serve("POST", "/scene.js", "localhost")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status %d, want 405", w.Code)
		}
		if got := w.Header().Get("Allow"); got != "GET, HEAD" {
			t.Fatalf("Allow = %q, want %q", got, "GET, HEAD")
		}
	})

	t.Run("API listener serves only telemetry", func(t *testing.T) {
		d := &dashboard{}
		r := httptest.NewRequest("GET", "/scene.js", nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		d.serveAPI(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("status %d, want 404", w.Code)
		}
	})

	t.Run("unknown asset is a 404", func(t *testing.T) {
		if w := serve("GET", "/missing.js", "localhost"); w.Code != http.StatusNotFound {
			t.Fatalf("status %d, want 404", w.Code)
		}
	})
}