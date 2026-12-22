package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/bolha/ajuda/internal/relnotes"
)

func get(t *testing.T, c *http.Client, url string, header ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// Every response carries the security headers, errors, assets and the panel included.
func TestSecurityHeadersEverywhere(t *testing.T) {
	h := newHarness(t)
	c := h.client("", "")
	for _, path := range []string{"/", "/release-notes", "/release-notes.json", "/healthz", "/assets/style.css", "/nope", "/equipe", "/c/1"} {
		res, _ := get(t, c, h.app.URL+path)
		hd := res.Header
		if hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", path)
		}
		csp := hd.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe-inline") {
			t.Errorf("%s: weak CSP %q", path, csp)
		}
		if hd.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: no Referrer-Policy", path)
		}
	}
}

func TestFontsServed(t *testing.T) {
	h := newHarness(t)
	res, body := get(t, h.client("", ""), h.app.URL+"/assets/fonts/ubuntu-latin-400-normal.woff2")
	if res.StatusCode != 200 || len(body) == 0 || res.Header.Get("Content-Type") != "font/woff2" {
		t.Fatalf("font: %d, %d bytes, %q", res.StatusCode, len(body), res.Header.Get("Content-Type"))
	}
}

// The strict CSP only works if no page has inline scripts, styles or event handlers; that
// includes the panel showing an e-mail that carried a <script>.
func TestPagesHaveNothingInline(t *testing.T) {
	h := newHarness(t)
	id := h.fs.add(mbGeneral, "pedido por e-mail")
	c := h.client("ana", "Protetores")
	for _, path := range []string{"/", "/release-notes", "/nope", "/equipe", "/equipe/preferencias", "/c/" + itoa(id)} {
		res, body := get(t, c, h.app.URL+path)
		if res.StatusCode != 200 && res.StatusCode != 404 {
			t.Errorf("%s: %d", path, res.StatusCode)
		}
		for _, bad := range []string{"<script", "<style", " style=", " onclick=", " onload="} {
			if strings.Contains(body, bad) {
				t.Errorf("%s has inline %q", path, bad)
			}
		}
	}
}

func TestPages(t *testing.T) {
	h := newHarness(t)
	c := h.client("", "")
	if res, body := get(t, c, h.app.URL+"/"); res.StatusCode != 200 || !strings.Contains(body, `name="category"`) {
		t.Fatalf("/: %d", res.StatusCode)
	}
	if res, body := get(t, c, h.app.URL+"/healthz"); res.StatusCode != 200 || !strings.HasPrefix(body, "ok\n") || !strings.Contains(body, "db ok") {
		t.Fatalf("/healthz: %d %q", res.StatusCode, body)
	}
	if res, body := get(t, c, h.app.URL+"/no/such/page"); res.StatusCode != 404 || !strings.Contains(body, "Página não encontrada") {
		t.Fatalf("404 page: %d", res.StatusCode)
	}
	// the panel needs a sign-in
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if res, _ := get(t, &nc, h.app.URL+"/equipe"); res.StatusCode != http.StatusFound && res.StatusCode != http.StatusSeeOther {
		t.Fatalf("/equipe without sign-in: %d", res.StatusCode)
	}
}

func TestReleaseNotes(t *testing.T) {
	h := newHarness(t)
	c := h.client("", "")
	if res, body := get(t, c, h.app.URL+"/release-notes"); res.StatusCode != 200 || !strings.Contains(body, `id="v`+releases[0].Version+`"`) {
		t.Fatalf("/release-notes: %d", res.StatusCode)
	}
	if res, body := get(t, c, h.app.URL+"/release-notes.json"); res.StatusCode != 200 || !strings.Contains(body, `"app": "ajuda"`) {
		t.Fatalf("/release-notes.json: %d %s", res.StatusCode, body)
	}
}

func TestChangelogHasVersion(t *testing.T) {
	if err := relnotes.Check(changelog, versionFile); err != nil {
		t.Fatal(err)
	}
}

func TestLanguage(t *testing.T) {
	h := newHarness(t)
	c := h.client("", "")
	if _, body := get(t, c, h.app.URL+"/", "Accept-Language", "en"); !strings.Contains(body, `lang="en"`) || !strings.Contains(body, "Release notes") {
		t.Fatal("Accept-Language en did not give English")
	}
	if _, body := get(t, c, h.app.URL+"/", "Accept-Language", "de"); !strings.Contains(body, `lang="pt-BR"`) {
		t.Fatal("unknown language did not fall back to AJUDA_LANG")
	}
	req, _ := http.NewRequest("GET", h.app.URL+"/", nil)
	req.Host = "help.bolha.us"
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(b), `lang="en"`) {
		t.Fatal("help.bolha.us is not English")
	}
}

func TestTextsInBothLanguages(t *testing.T) {
	for key := range translations["en"] {
		if translations["pt"][key] == "" {
			t.Errorf("%q missing in pt", key)
		}
	}
	for key := range translations["pt"] {
		if translations["en"][key] == "" {
			t.Errorf("%q missing in en", key)
		}
	}
	for _, c := range categories {
		for _, k := range []string{"cat_" + c.Key, "cat_" + c.Key + "_d"} {
			if translations["pt"][k] == "" {
				t.Errorf("%q missing", k)
			}
		}
	}
}

func TestPanicIsContained(t *testing.T) {
	hd := recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret detail") }))
	rec := httptest.NewRecorder()
	hd.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("panic: %d %q", rec.Code, rec.Body.String())
	}
}

func TestHealthURL(t *testing.T) {
	for listen, want := range map[string]string{
		":8080":          "http://127.0.0.1:8080/healthz",
		"0.0.0.0:9000":   "http://127.0.0.1:9000/healthz",
		"[::]:9000":      "http://127.0.0.1:9000/healthz",
		"127.0.0.1:7000": "http://127.0.0.1:7000/healthz",
		"[::1]:7000":     "http://[::1]:7000/healthz",
	} {
		got, err := healthURL(listen)
		if err != nil || got != want {
			t.Errorf("healthURL(%q) = %q, %v; want %q", listen, got, err, want)
		}
	}
	if _, err := healthURL("8080"); err == nil {
		t.Error("a bare port without ':' must be rejected")
	}
}

// TestConfig: what is required is refused when missing, with a message that says it. The
// settings go in by their variable names, the way fileSettings.over hands them to loadConfigFrom.
func TestConfig(t *testing.T) {
	base := map[string]string{
		"AJUDA_SECRET": strings.Repeat("s", 40), "AJUDA_DB": "postgres://x@y/z", "AJUDA_FREESCOUT_KEY": "k",
		"AJUDA_MAILBOX_GENERAL": "1", "AJUDA_MAILBOX_COUNCIL": "2", "AJUDA_MAILBOX_FOUNDER": "3",
		"AJUDA_LOOKUP_TOKEN": "t", "AJUDA_BASE_URL": "https://ajuda.example", "AJUDA_INSTANCE": "https://bolha.us",
		"AJUDA_CLIENT_ID": "id", "AJUDA_CLIENT_SECRET": "sec", "AJUDA_ROLES": "Protetores=editor",
	}
	with := func(kv ...string) func(string) string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return mapEnv(m)
	}
	c, err := loadConfigFrom(with())
	if err != nil || c.lang != "pt" || c.listen != ":8080" || c.autocloseDays != 14 || c.retentionDays != 365 {
		t.Fatalf("defaults: %v %+v", err, c)
	}
	// logout and removed members' sessions survive a restart: the list lives in the data dir
	if c.dataDir != "/data" || c.auth.SessionsFile != "/data/sessions.json" {
		t.Errorf("sessions file: %q in %q", c.auth.SessionsFile, c.dataDir)
	}
	if c, _ := loadConfigFrom(with("AJUDA_DATA_DIR", "/srv/ajuda")); c.auth.SessionsFile != "/srv/ajuda/sessions.json" {
		t.Errorf("sessions file follows AJUDA_DATA_DIR: %q", c.auth.SessionsFile)
	}
	// goweb's sign-in variables have no key in ajuda.yaml and still pass through from the
	// environment (decision 0012), past fileSettings.over
	f, err := parseConfigFile([]byte(sameFileYAML))
	if err != nil {
		t.Fatal(err)
	}
	env := secretsOnly()
	env["AJUDA_SESSIONS_FILE"] = "/elsewhere/s.json"
	if c, err := f.check(mapEnv(env)); err != nil || c.auth.SessionsFile != "/elsewhere/s.json" {
		t.Errorf("AJUDA_SESSIONS_FILE: %q %v", c.auth.SessionsFile, err)
	}
	for k, v := range map[string]string{
		"AJUDA_SECRET": "short", "AJUDA_DB": "", "AJUDA_FREESCOUT_KEY": "", "AJUDA_MAILBOX_GENERAL": "",
		"AJUDA_MAILBOX_COUNCIL": "x", "AJUDA_MAILBOX_FOUNDER": "", "AJUDA_LOOKUP_TOKEN": "", "AJUDA_LANG": "fr", "AJUDA_LISTEN": "8080", "AJUDA_FAMILY": "x",
		"AJUDA_AUTOCLOSE_DAYS": "-1", "AJUDA_STAFF_ROLE_IDS": "a",
	} {
		if _, err := loadConfigFrom(with(k, v)); err == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
	// one mailbox in two boxes
	if _, err := loadConfigFrom(with("AJUDA_MAILBOX_FOUNDER", "1")); err == nil {
		t.Error("the same mailbox for two boxes accepted")
	}
	// team notices must never come from the ajuda@ mailbox
	if _, err := loadConfigFrom(with("AJUDA_SMTP_HOST", "smtp.example", "AJUDA_SMTP_FROM", "ajuda@bolha.us")); err == nil {
		t.Error("AJUDA_SMTP_FROM=ajuda@ accepted")
	}
}

// TestFamily: the look follows AJUDA_FAMILY (VISUAL.md): the accent and the "part of" link, on
// the form and on an error page; a family that isn't bolha or gcn is refused at start.
func TestFamily(t *testing.T) {
	for fam, link := range map[string]string{"bolha": "https://bolha.io", "gcn": "https://gutocarvalho.net"} {
		h := newHarnessWith(t, func(c *config) { c.family = fam })
		c := h.client("", "")
		for _, path := range []string{"/", "/no/such/page"} {
			_, body := get(t, c, h.app.URL+path)
			for _, want := range []string{`data-family="` + fam + `"`, `href="` + link + `"`} {
				if !strings.Contains(body, want) {
					t.Errorf("%s %s: page lacks %q", fam, path, want)
				}
			}
		}
	}
	env := map[string]string{
		"AJUDA_SECRET": strings.Repeat("s", 40), "AJUDA_DB": "postgres://x@y/z", "AJUDA_FREESCOUT_KEY": "k",
		"AJUDA_MAILBOX_GENERAL": "1", "AJUDA_MAILBOX_COUNCIL": "2", "AJUDA_MAILBOX_FOUNDER": "3",
		"AJUDA_LOOKUP_TOKEN": "t", "AJUDA_BASE_URL": "https://ajuda.example", "AJUDA_INSTANCE": "https://bolha.us",
		"AJUDA_CLIENT_ID": "id", "AJUDA_CLIENT_SECRET": "sec", "AJUDA_ROLES": "Protetores=editor",
	}
	if c, err := loadConfigFrom(mapEnv(env)); err != nil || c.family != "bolha" {
		t.Errorf("default family: %q %v", c.family, err)
	}
	env["AJUDA_FAMILY"] = "gcn"
	if c, err := loadConfigFrom(mapEnv(env)); err != nil || c.family != "gcn" {
		t.Errorf("family gcn: %q %v", c.family, err)
	}
	env["AJUDA_FAMILY"] = "blue"
	if _, err := loadConfigFrom(mapEnv(env)); err == nil {
		t.Error("family blue accepted")
	}
}
