package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every text exists, non-empty, in both languages (TestLanguage only checks pt -> en).
func TestTextsInBothLanguages(t *testing.T) {
	for _, pair := range [][2]string{{"pt", "en"}, {"en", "pt"}} {
		for k, v := range i18n[pair[0]] {
			if v == "" {
				t.Errorf("empty %s text %q", pair[0], k)
			}
			if _, ok := i18n[pair[1]][k]; !ok {
				t.Errorf("%q is in %s but missing in %s", k, pair[0], pair[1])
			}
		}
	}
}

// The page has no JavaScript and no inline style: the CSP forbids both, and the template must not need them.
func TestStrictCSP(t *testing.T) {
	a := testApp(t)
	w := httptest.NewRecorder()
	secure(http.HandlerFunc(a.form)).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "form-action 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-") {
		t.Errorf("CSP must not allow unsafe-*: %s", csp)
	}
	body := w.Body.String()
	for _, bad := range []string{"<script", "style=", "<style"} {
		if strings.Contains(body, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("form pages carry a token: Cache-Control must be no-store")
	}
}
