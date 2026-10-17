package main

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeNotifier struct {
	name string
	fail bool
	mu   sync.Mutex
	got  []Request
}

func (f *fakeNotifier) Name() string { return f.name }
func (f *fakeNotifier) Send(_ context.Context, r Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	if f.fail {
		return errors.New("boom")
	}
	return nil
}

func testApp(t *testing.T, ns ...Notifier) *App {
	t.Helper()
	return &App{
		cfg:   Config{Secret: []byte("s"), DataDir: t.TempDir(), EnHosts: []string{"help.bolha.us"}, Notifier: ns},
		tmpl:  template.Must(template.New("page.html").Funcs(template.FuncMap{"raw": func(s string) template.HTML { return template.HTML(s) }}).ParseFS(assets, "templates/page.html")),
		limit: newLimiter(5, time.Hour),
	}
}

func validForm(a *App) url.Values {
	return url.Values{
		"t": {a.token(time.Now().Add(-time.Minute))}, "category": {"down"}, "message": {"bolha.photos não abre @channel"},
		"name": {"Ana"}, "email": {"ana@example.org"}, "mastodon": {"ana@bolha.us"}, "whatsapp": {"+55 (11) 91234-5678"},
	}
}

func post(a *App, host string, v url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/", strings.NewReader(v.Encode()))
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.submit(w, req)
	return w
}

func TestSubmitFansOut(t *testing.T) {
	ok, bad := &fakeNotifier{name: "ok"}, &fakeNotifier{name: "bad", fail: true}
	a := testApp(t, ok, bad)
	w := post(a, "ajuda.bolha.us", validForm(a))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Pedido <em>enviado</em>") {
		t.Fatalf("code %d body %s", w.Code, w.Body.String())
	}
	if len(ok.got) != 1 || len(bad.got) != 1 {
		t.Fatal("every channel must be tried")
	}
	r := ok.got[0]
	if r.WhatsApp != "5511912345678" || r.Mastodon != "@ana@bolha.us" || r.Lang != "pt" {
		t.Fatalf("normalisation: %+v", r)
	}
}

func TestAllChannelsDown(t *testing.T) {
	a := testApp(t, &fakeNotifier{name: "x", fail: true})
	if w := post(a, "ajuda.bolha.us", validForm(a)); w.Code != http.StatusBadGateway {
		t.Fatalf("want 502, got %d", w.Code)
	}
}

func TestValidation(t *testing.T) {
	n := &fakeNotifier{name: "n"}
	a := testApp(t, n)
	v := validForm(a)
	v.Set("email", "nope")
	v.Set("category", "")
	v.Set("whatsapp", "12")
	w := post(a, "help.bolha.us", v)
	b := w.Body.String()
	if w.Code != 422 || !strings.Contains(b, "valid e-mail") || !strings.Contains(b, "Choose what") || !strings.Contains(b, "Digits only") {
		t.Fatalf("code %d", w.Code)
	}
	if len(n.got) != 0 {
		t.Fatal("invalid form must not notify")
	}
	if !strings.Contains(b, `value="Ana"`) {
		t.Fatal("form must keep what the user typed")
	}
}

func TestHoneypotAndTiming(t *testing.T) {
	n := &fakeNotifier{name: "n"}
	a := testApp(t, n)
	v := validForm(a)
	v.Set("website", "http://spam")
	if w := post(a, "ajuda.bolha.us", v); w.Code != 200 || len(n.got) != 0 {
		t.Fatal("honeypot must look fine and send nothing")
	}
	v = validForm(a)
	v.Set("t", a.token(time.Now()))
	if w := post(a, "ajuda.bolha.us", v); w.Code != 422 || len(n.got) != 0 {
		t.Fatal("too fast must be refused")
	}
	v.Set("t", "123.forged")
	if w := post(a, "ajuda.bolha.us", v); w.Code != 422 {
		t.Fatal("forged token must be refused")
	}
}

func TestRateLimit(t *testing.T) {
	a := testApp(t, &fakeNotifier{name: "n"})
	for i := 0; i < 5; i++ {
		post(a, "ajuda.bolha.us", validForm(a))
	}
	if w := post(a, "ajuda.bolha.us", validForm(a)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("6th request: %d", w.Code)
	}
}

func TestLanguage(t *testing.T) {
	en := []string{"help.bolha.us"}
	if pickLang("help.bolha.us", "", en) != "en" || pickLang("ajuda.bolha.us", "", en) != "pt" || pickLang("help.bolha.us", "pt", en) != "pt" {
		t.Fatal("pickLang")
	}
	for k := range i18n["pt"] {
		if _, ok := i18n["en"][k]; !ok {
			t.Errorf("missing en text %q", k)
		}
	}
}

func TestDefang(t *testing.T) {
	if s := defang("oi @channel e @gutocarvalho"); strings.Contains(s, "@channel") || strings.Contains(s, "@gutocarvalho") {
		t.Fatal(s)
	}
	if mdEscape("[x](http://e)") != `\[x\]\(http://e\)` {
		t.Fatal(mdEscape("[x](http://e)"))
	}
}

func TestFormPrefill(t *testing.T) {
	a := testApp(t)
	req := httptest.NewRequest("GET", "/?from=https://pixelfed.bolha.photos/x&c=down", nil)
	req.Host = "ajuda.bolha.us"
	w := httptest.NewRecorder()
	a.form(w, req)
	b := w.Body.String()
	if !strings.Contains(b, `value="pixelfed.bolha.photos"`) || !strings.Contains(b, `value="down" required checked`) {
		t.Fatal("prefill from bolha-bar link")
	}
}
