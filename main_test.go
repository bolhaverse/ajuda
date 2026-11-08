package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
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
		cfg:     Config{Secret: []byte("s"), DataDir: t.TempDir(), EnHosts: []string{"help.bolha.us"}, Notifier: ns},
		tmpl:    template.Must(template.New("page.html").Funcs(template.FuncMap{"raw": func(s string) template.HTML { return template.HTML(s) }}).ParseFS(assets, "templates/page.html")),
		limit:   newLimiter(5, time.Hour),
		global:  newLimiter(60, time.Hour),
		alerted: newLimiter(1, time.Hour),
		stored:  newLimiter(1000, time.Hour),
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
	for _, bad := range []string{"x.@channel", "-@all", "/@here", "a@@channel", "@gutocarvalho"} {
		if strings.Contains(defang(bad), "@c") || strings.Contains(defang(bad), "@a") || strings.Contains(defang(bad), "@h") || strings.Contains(defang(bad), "@g") {
			t.Fatalf("defang let a mention through: %q", defang(bad))
		}
	}
	r := Request{Name: "Ana @channel", Email: "ana@example.org", Mastodon: "@ana@bolha.us"}
	mast := strings.Join(contactLines(r, defang, plain), "\n")
	if strings.Contains(mast, "@channel") || strings.Contains(mast, " @ana") || !strings.Contains(mast, "ana@example.org") || !strings.Contains(mast, "https://bolha.us/@ana") {
		t.Fatalf("mastodon contact block: %q", mast)
	}
	mm := strings.Join(contactLines(r, mdEscape, mdCode), "\n")
	if strings.Contains(mm, "@channel") || !strings.Contains(mm, "`ana@example.org`") {
		t.Fatalf("mattermost contact block: %q", mm)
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

func TestHeaderAndBodySafety(t *testing.T) {
	got := (&mail.Address{Name: `x <evil@example.com>, y`, Address: "ana@example.org"}).String()
	if a, err := mail.ParseAddressList(got); err != nil || len(a) != 1 || a[0].Address != "ana@example.org" {
		t.Fatalf("Reply-To must stay a single address: %q", got)
	}
	body := qp("linha\r.\rQUIT\r\nfim\n")
	if strings.Contains(strings.ReplaceAll(body, "\r\n", ""), "\r") || strings.Contains(strings.ReplaceAll(body, "\r\n", ""), "\n") {
		t.Fatalf("bare CR/LF in body: %q", body)
	}
	if normalizeNL("a\rb\r\nc") != "a\nb\nc" {
		t.Fatal("normalizeNL")
	}
}

func TestLimiterKeysAndEviction(t *testing.T) {
	if limitKey("2001:db8:1:2:aaaa::1") != limitKey("2001:db8:1:2:bbbb::9") || limitKey("1.2.3.4") != "1.2.3.4" {
		t.Fatal("IPv6 must be grouped by /64")
	}
	l := newLimiter(1, time.Hour)
	l.allow("busy")
	for i := 0; i < 10001; i++ {
		l.hits[fmt.Sprint("old", i)] = []time.Time{time.Now().Add(-2 * time.Hour)}
	}
	l.allow("trigger")
	if l.allow("busy") {
		t.Fatal("eviction must not reset live entries")
	}
	full := newLimiter(1, time.Hour)
	for i := 0; i < maxKeys; i++ {
		full.allow(fmt.Sprint("live", i))
	}
	if full.allow("newcomer") || len(full.hits) > maxKeys {
		t.Fatal("hard cap must refuse new keys while full of live entries")
	}
}

func TestGlobalOverflowStillAccepts(t *testing.T) {
	n := &fakeNotifier{name: "n"}
	a := testApp(t, n)
	a.global = newLimiter(1, time.Hour)
	post(a, "ajuda.bolha.us", validForm(a)) // uses the budget
	w := post(a, "ajuda.bolha.us", validForm(a))
	if w.Code != 200 {
		t.Fatalf("over the global budget the request must still be accepted, got %d", w.Code)
	}
	if len(n.got) != 2 || n.got[1].Name != "bolha-ajuda" {
		t.Fatalf("expected 1 normal + 1 high-volume alert, got %d", len(n.got))
	}
	// the alert points at the configured data dir, not at a path or host baked into the code
	if msg := n.got[1].Message; !strings.Contains(msg, a.deferredPath()) || strings.Contains(msg, "/var/lib/") || strings.Contains(msg, "kuma") {
		t.Fatalf("alert must name the configured deferred file and no fixed host: %q", msg)
	}
	post(a, "ajuda.bolha.us", validForm(a))
	if len(n.got) != 2 {
		t.Fatal("only one high-volume alert per window")
	}
}

func TestOverflowCeiling(t *testing.T) {
	a := testApp(t, &fakeNotifier{name: "n"})
	a.global = newLimiter(0, time.Hour)
	a.stored = newLimiter(1, time.Hour)
	if w := post(a, "ajuda.bolha.us", validForm(a)); w.Code != 200 {
		t.Fatal("first overflow request is stored")
	}
	if w := post(a, "ajuda.bolha.us", validForm(a)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("past the storage ceiling: want 429, got %d", w.Code)
	}
}

func TestLogRotation(t *testing.T) {
	a := testApp(t, &fakeNotifier{name: "n"})
	dir := a.cfg.DataDir
	big := strings.Repeat("x", maxLogBytes)
	for i := 0; i < keepLogs+2; i++ {
		os.WriteFile(filepath.Join(dir, "requests.jsonl"), []byte(big), 0o600)
		a.appendLog(Request{ID: fmt.Sprint(i)}, nil)
	}
	old, _ := filepath.Glob(filepath.Join(dir, "requests-*.jsonl"))
	if len(old) != keepLogs {
		t.Fatalf("want %d rotated logs, got %d", keepLogs, len(old))
	}
	if st, _ := os.Stat(filepath.Join(dir, "requests.jsonl")); st.Size() >= maxLogBytes {
		t.Fatal("current log must be fresh after rotation")
	}
}

func TestDeferredNeverPrunedAndBounded(t *testing.T) {
	a := testApp(t, &fakeNotifier{name: "n"})
	a.global = newLimiter(0, time.Hour)
	if w := post(a, "ajuda.bolha.us", validForm(a)); w.Code != 200 {
		t.Fatal("overflow request must be stored")
	}
	b, _ := os.ReadFile(a.deferredPath())
	if !strings.Contains(string(b), "ana@example.org") {
		t.Fatal("deferred request must be in deferred.jsonl")
	}
	os.WriteFile(a.deferredPath(), []byte(strings.Repeat("x", maxDeferredBytes)), 0o600)
	if w := post(a, "ajuda.bolha.us", validForm(a)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("deferred file at its cap: want 429, got %d", w.Code)
	}
	if st, _ := os.Stat(a.deferredPath()); st.Size() != maxDeferredBytes {
		t.Fatal("deferred.jsonl must never be rotated or truncated")
	}
}

func TestAccountNeedsService(t *testing.T) {
	n := &fakeNotifier{name: "n"}
	a := testApp(t, n)
	v := validForm(a)
	v.Set("category", "account")
	v.Set("service", "")
	if w := post(a, "ajuda.bolha.us", v); w.Code != 422 || !strings.Contains(w.Body.String(), "qual serviço você quer a conta") {
		t.Fatalf("account without service must be refused, got %d", w.Code)
	}
	v.Set("service", "bolha.tube")
	if w := post(a, "ajuda.bolha.us", v); w.Code != 200 || len(n.got) != 1 || n.got[0].Category != "account" {
		t.Fatal("account request with service must go through")
	}
}

func TestIdeaCategories(t *testing.T) {
	for _, c := range []string{"idea", "newservice"} {
		n := &fakeNotifier{name: "n"}
		a := testApp(t, n)
		v := validForm(a)
		v.Set("category", c)
		v.Set("service", "")
		if w := post(a, "help.bolha.us", v); w.Code != 200 || len(n.got) != 1 {
			t.Fatalf("%s: got %d", c, w.Code)
		}
		if categoryLabel(c) == c {
			t.Fatalf("%s has no label", c)
		}
	}
}
