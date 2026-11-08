// bolha-ajuda: help request form for the bolhaverse (ajuda.bolha.us / help.bolha.us).
// One page, no JavaScript. Each request is logged and sent to every configured channel
// (e-mail, Mattermost, Mastodon DM) in parallel; it counts as delivered if any channel works.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gitlab.gutocarvalho.net/open/bolha/ajuda/internal/relnotes"
)

//go:embed templates static
var assets embed.FS

type Config struct {
	Listen   string
	Secret   []byte
	DataDir  string
	EnHosts  []string
	Notifier []Notifier
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadConfig() Config {
	c := Config{
		Listen:  env("AJUDA_LISTEN", "127.0.0.1:8095"),
		DataDir: env("AJUDA_DATA_DIR", "/var/lib/bolha-ajuda"),
		EnHosts: strings.Split(env("AJUDA_EN_HOSTS", "help.bolha.us"), ","),
	}
	if s := os.Getenv("AJUDA_SECRET"); s != "" {
		c.Secret = []byte(s)
	} else {
		c.Secret = make([]byte, 32) // tokens just won't survive a restart
		rand.Read(c.Secret)
		log.Print("AJUDA_SECRET not set; using a random one")
	}
	if h := os.Getenv("AJUDA_SMTP_HOST"); h != "" {
		c.Notifier = append(c.Notifier, &EmailNotifier{
			Host: h, Port: env("AJUDA_SMTP_PORT", "587"),
			User: os.Getenv("AJUDA_SMTP_USER"), Password: os.Getenv("AJUDA_SMTP_PASSWORD"),
			From: env("AJUDA_SMTP_FROM", os.Getenv("AJUDA_SMTP_USER")), To: os.Getenv("AJUDA_SMTP_TO"),
		})
	}
	if w := os.Getenv("AJUDA_MATTERMOST_WEBHOOK"); w != "" {
		c.Notifier = append(c.Notifier, &MattermostNotifier{Webhook: w})
	}
	if t := os.Getenv("AJUDA_MASTODON_TOKEN"); t != "" {
		c.Notifier = append(c.Notifier, &MastodonNotifier{
			Instance: env("AJUDA_MASTODON_INSTANCE", "https://bolha.us"), Token: t,
			Mention: env("AJUDA_MASTODON_MENTION", "@gutocarvalho"),
		})
	}
	return c
}

type App struct {
	cfg   Config
	tmpl  *template.Template
	limit *limiter
	// global caps notifications for everyone, so a botnet can't flood the channels
	global *limiter
	// alerted: at most one "high volume" alert per window
	alerted *limiter
	// stored: hard ceiling on overflow requests kept on disk per window
	stored *limiter
	logMu  sync.Mutex
}

type Form struct {
	Category, Service, Message, Name, Email, Mastodon, WhatsApp, From string
}

type page struct {
	Version string
	T       texts
	Lang    string
	Cats    []Category
	F       Form
	Errors  map[string]string
	Token   string
	State   string // "form" | "ok" | "fail" | "notes"
	Notes   template.HTML
	ID      string
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-version" {
		fmt.Println(version)
		return
	}
	cfg := loadConfig()
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	names := []string{}
	for _, n := range cfg.Notifier {
		names = append(names, n.Name())
	}
	log.Printf("bolha-ajuda %s on %s, channels: %v", version, cfg.Listen, names)

	app := &App{
		cfg:     cfg,
		tmpl:    template.Must(template.New("page.html").Funcs(template.FuncMap{"raw": func(s string) template.HTML { return template.HTML(s) }}).ParseFS(assets, "templates/page.html")),
		limit:   newLimiter(5, time.Hour),
		global:  newLimiter(60, time.Hour),
		alerted: newLimiter(1, time.Hour),
		stored:  newLimiter(1000, time.Hour),
	}
	static, _ := fs.Sub(assets, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheFor(http.FileServerFS(static), time.Hour)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /{$}", app.form)
	mux.HandleFunc("GET /release-notes", app.notes)
	mux.Handle("GET /release-notes.json", relnotes.JSONHandler("bolha-ajuda", version, releases))
	mux.HandleFunc("POST /{$}", app.submit)
	srv := &http.Server{
		Addr: cfg.Listen, Handler: secure(mux),
		ReadTimeout: 15 * time.Second, WriteTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	log.Fatal(srv.ListenAndServe())
}

func cacheFor(h http.Handler, d time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(d.Seconds())))
		h.ServeHTTP(w, r)
	})
}

// secure: strict headers. script-src 'self' only so the bolha-bar (served from /__bolha/) can load.
func secure(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self' data:; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}

func (a *App) render(w http.ResponseWriter, p page, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := a.tmpl.Execute(w, p); err != nil {
		log.Print("template: ", err)
	}
}

func (a *App) newPage(r *http.Request) page {
	lang := pickLang(r.Host, r.URL.Query().Get("lang"), a.cfg.EnHosts)
	if v := r.PostFormValue("lang"); v == "pt" || v == "en" {
		lang = v
	}
	return page{Version: version, T: i18n[lang], Lang: lang, Cats: categories, State: "form", Errors: map[string]string{}, Token: a.token(time.Now())}
}

// notes is the release notes page, built from CHANGELOG.md.
func (a *App) notes(w http.ResponseWriter, r *http.Request) {
	p := a.newPage(r)
	p.State, p.Notes = "notes", relnotes.HTML(releases)
	a.render(w, p, http.StatusOK)
}

func (a *App) form(w http.ResponseWriter, r *http.Request) {
	p := a.newPage(r)
	q := r.URL.Query()
	p.F.From = clean(q.Get("from"), 200)
	p.F.Service = clean(q.Get("service"), 100)
	if p.F.Service == "" && p.F.From != "" {
		p.F.Service = strings.TrimPrefix(hostOf(p.F.From), "www.")
	}
	if c := q.Get("c"); validCat(c) {
		p.F.Category = c
	}
	a.render(w, p, http.StatusOK)
}

func hostOf(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	return strings.SplitN(s, "/", 2)[0]
}

func validCat(c string) bool {
	for _, k := range categories {
		if k.Key == c {
			return true
		}
	}
	return false
}

var (
	// plain local@domain.tld only (no quotes, spaces, backticks, extra @): it is shown unescaped
	emailRe    = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}$`)
	mastodonRe = regexp.MustCompile(`^@?[A-Za-z0-9_]{1,30}@[A-Za-z0-9.-]{3,253}\.[A-Za-z]{2,}$`)
	nonDigit   = regexp.MustCompile(`\D`)
	ctrlRe     = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
)

// clean trims, drops control chars (keeps \n and \t) and caps the length in runes.
func clean(s string, max int) string {
	s = strings.TrimSpace(ctrlRe.ReplaceAllString(s, ""))
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// normalizeNL turns CRLF and lone CR into LF (no bare CR ever reaches a notification).
func normalizeNL(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func oneLine(s string, max int) string {
	return clean(strings.Join(strings.Fields(s), " "), max)
}

func (a *App) submit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	p := a.newPage(r)
	p.F = Form{
		Category: r.PostFormValue("category"),
		Service:  oneLine(r.PostFormValue("service"), 100),
		Message:  clean(normalizeNL(r.PostFormValue("message")), 4000),
		Name:     oneLine(r.PostFormValue("name"), 100),
		Email:    oneLine(r.PostFormValue("email"), 200),
		Mastodon: oneLine(r.PostFormValue("mastodon"), 120),
		WhatsApp: oneLine(r.PostFormValue("whatsapp"), 40),
		From:     oneLine(r.PostFormValue("from"), 200),
	}
	T := p.T
	ip := clientIP(r)

	// honeypot: humans never see the "website" field
	if r.PostFormValue("website") != "" {
		log.Printf("honeypot hit from %s", ip)
		p.State, p.ID = "ok", newID() // look successful, send nothing
		a.render(w, p, http.StatusOK)
		return
	}
	switch a.checkToken(r.PostFormValue("t"), time.Now()) {
	case "fast":
		p.Errors["form"] = T["err.toofast"]
	case "bad":
		p.Errors["form"] = T["err.expired"]
	}
	if !validCat(p.F.Category) {
		p.Errors["category"] = T["err.cat"]
	}
	if p.F.Category == "account" && p.F.Service == "" {
		p.Errors["service"] = T["err.service"]
	}
	if p.F.Message == "" {
		p.Errors["message"] = T["err.message"]
	}
	if p.F.Name == "" {
		p.Errors["name"] = T["err.name"]
	}
	if addr, err := mail.ParseAddress(p.F.Email); err != nil || addr.Address != p.F.Email || !emailRe.MatchString(p.F.Email) {
		p.Errors["email"] = T["err.email"]
	}
	if p.F.Mastodon != "" {
		if !mastodonRe.MatchString(p.F.Mastodon) {
			p.Errors["mastodon"] = T["err.mastodon"]
		} else if !strings.HasPrefix(p.F.Mastodon, "@") {
			p.F.Mastodon = "@" + p.F.Mastodon
		}
	}
	wa := nonDigit.ReplaceAllString(p.F.WhatsApp, "")
	if p.F.WhatsApp != "" && (len(wa) < 8 || len(wa) > 15) {
		p.Errors["whatsapp"] = T["err.whatsapp"]
	}
	if len(p.Errors) > 0 {
		p.Token = a.token(time.Now().Add(-10 * time.Second)) // they already spent time on the form
		a.render(w, p, http.StatusUnprocessableEntity)
		return
	}
	if !a.limit.allow(limitKey(ip)) {
		p.Errors["form"] = T["err.rate"]
		a.render(w, p, http.StatusTooManyRequests)
		return
	}

	req := Request{
		ID: newID(), Time: time.Now(), Lang: p.Lang, Category: p.F.Category, Service: p.F.Service,
		Message: p.F.Message, Name: p.F.Name, Email: p.F.Email, Mastodon: p.F.Mastodon, WhatsApp: wa,
		IP: ip, From: p.F.From,
	}
	// Over the global budget (a flood, or a real outage with many people asking at once) the request
	// is still accepted and stored, but not fanned out; one "high volume" alert per window goes instead.
	var ok bool
	switch {
	case a.global.allow("*"):
		ok = a.dispatch(req)
	case !a.deferredFull() && a.stored.allow("*"):
		ok = a.overflow(req)
	default: // way past any plausible real demand: refuse instead of filling the disk
		p.Errors["form"] = T["err.rate"]
		a.render(w, p, http.StatusTooManyRequests)
		return
	}
	p.ID = req.ID
	if ok {
		p.State = "ok"
		a.render(w, p, http.StatusOK)
	} else {
		p.State = "fail"
		a.render(w, p, http.StatusBadGateway)
	}
}

// dispatch logs the request and fans it out; true if at least one channel delivered.
func (a *App) dispatch(req Request) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	type res struct {
		name string
		err  error
	}
	out := make(chan res, len(a.cfg.Notifier))
	for _, n := range a.cfg.Notifier {
		go func(n Notifier) { out <- res{n.Name(), n.Send(ctx, req)} }(n)
	}
	delivered := map[string]string{}
	okCount := 0
	for range a.cfg.Notifier {
		r := <-out
		if r.err != nil {
			delivered[r.name] = r.err.Error()
			log.Printf("%s: %s failed: %v", req.ID, r.name, r.err)
		} else {
			delivered[r.name] = "ok"
			okCount++
		}
	}
	a.appendLog(req, delivered)
	log.Printf("%s: %s from %s, delivered %d/%d", req.ID, req.Category, req.IP, okCount, len(a.cfg.Notifier))
	return okCount > 0
}

func (a *App) overflow(req Request) bool {
	if !a.appendDeferred(req) {
		return false
	}
	log.Printf("%s: over global limit, stored without notifying", req.ID)
	if !a.alerted.allow("*") {
		return true
	}
	alert := Request{
		ID: req.ID, Time: req.Time, Lang: "pt", Category: "down", Name: "bolha-ajuda", Email: "ajuda@bolha.us", IP: "-",
		Message: "Muitos pedidos de ajuda na última hora (limite global atingido). Os próximos ficam só gravados em " +
			"/var/lib/bolha-ajuda/deferred.jsonl no host kuma, sem aviso individual, até o volume baixar.",
	}
	a.dispatch(alert)
	return true
}

// Two files, two policies:
//   - requests.jsonl: requests that were delivered (they also live in e-mail/Mattermost/Mastodon).
//     Rotated at maxLogBytes, keepLogs rotated files kept: bounded disk, nothing undelivered lost.
//   - deferred.jsonl: requests stored WITHOUT notifying (over the global budget). Never rotated or
//     pruned. At maxDeferredBytes the overflow path answers 429 (normal, notified path keeps working).
const (
	maxLogBytes      = 20 << 20
	keepLogs         = 3
	maxDeferredBytes = 50 << 20
)

func (a *App) deferredPath() string { return filepath.Join(a.cfg.DataDir, "deferred.jsonl") }

func (a *App) deferredFull() bool {
	st, err := os.Stat(a.deferredPath())
	return err == nil && st.Size() >= maxDeferredBytes
}

// appendDeferred stores an undelivered request; false if it couldn't be written.
func (a *App) appendDeferred(req Request) bool {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	f, err := os.OpenFile(a.deferredPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Print("deferred: ", err)
		return false
	}
	defer f.Close()
	b, _ := json.Marshal(req)
	if _, err := f.Write(append(b, '\n')); err != nil {
		log.Print("deferred: ", err)
		return false
	}
	return true
}

func (a *App) rotateLog(path string) {
	st, err := os.Stat(path)
	if err != nil || st.Size() < maxLogBytes {
		return
	}
	// unique name (nanoseconds) and link+remove instead of rename: never overwrites an existing file
	rotated := filepath.Join(a.cfg.DataDir, "requests-"+time.Now().UTC().Format("20060102-150405.000000000")+".jsonl")
	if err := os.Link(path, rotated); err != nil {
		log.Print("rotate: ", err)
		return
	}
	if err := os.Remove(path); err != nil {
		log.Print("rotate: ", err)
		return
	}
	log.Printf("requests.jsonl rotated to %s", filepath.Base(rotated))
	old, _ := filepath.Glob(filepath.Join(a.cfg.DataDir, "requests-*.jsonl"))
	sort.Strings(old) // timestamped names sort by age
	for len(old) > keepLogs {
		log.Printf("dropping old request log %s", filepath.Base(old[0]))
		os.Remove(old[0])
		old = old[1:]
	}
}

func (a *App) appendLog(req Request, delivered map[string]string) {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	path := filepath.Join(a.cfg.DataDir, "requests.jsonl")
	a.rotateLog(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- fixed name under the operator's AJUDA_DATA_DIR
	if err != nil {
		log.Print("log: ", err)
		return
	}
	defer f.Close()
	b, _ := json.Marshal(struct {
		Request
		Delivered map[string]string `json:"delivered"`
	}{req, delivered})
	f.Write(append(b, '\n'))
}

// newID: short, readable, unique enough (date + 4 random bytes).
func newID() string {
	b := make([]byte, 3)
	rand.Read(b)
	return time.Now().Format("0601") + "-" + strings.ToUpper(hex.EncodeToString(b))
}

// clientIP trusts X-Real-IP only from the local reverse proxy.
func clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if x := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(x) != nil {
			return x
		}
	}
	return host
}

// ---- form token: signed timestamp (min fill time + expiry, no server state) ----

const (
	minFill = 3 * time.Second
	maxAge  = 6 * time.Hour
)

func (a *App) token(t time.Time) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	return ts + "." + a.sign(ts)
}

func (a *App) sign(s string) string {
	m := hmac.New(sha256.New, a.cfg.Secret)
	m.Write([]byte(s))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// checkToken returns "" if fine, "fast" if sent too quickly, "bad" if invalid or expired.
func (a *App) checkToken(tok string, now time.Time) string {
	ts, sig, ok := strings.Cut(tok, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(a.sign(ts))) {
		return "bad"
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return "bad"
	}
	age := now.Sub(time.Unix(n, 0))
	switch {
	case age < minFill:
		return "fast"
	case age > maxAge:
		return "bad"
	}
	return ""
}

// ---- rate limit: N accepted requests per IP per window, in memory ----

const maxKeys = 10000

type limiter struct {
	mu     sync.Mutex
	n      int
	window time.Duration
	hits   map[string][]time.Time
}

func newLimiter(n int, window time.Duration) *limiter {
	return &limiter{n: n, window: window, hits: map[string][]time.Time{}}
}

func (l *limiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	keep := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.n {
		l.hits[ip] = keep
		return false
	}
	if _, known := l.hits[ip]; !known && len(l.hits) >= maxKeys {
		l.evict(now)
		if len(l.hits) >= maxKeys {
			return false // hard cap: fail closed for new keys while the table is full of live entries
		}
	}
	l.hits[ip] = append(keep, now)
	return true
}

// evict drops keys whose hits are all outside the window (never resets live entries).
func (l *limiter) evict(now time.Time) {
	for k, ts := range l.hits {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.window {
			delete(l.hits, k)
		}
	}
}

// limitKey groups IPv6 clients by /64 (one host usually owns the whole prefix).
func limitKey(ip string) string {
	p := net.ParseIP(ip)
	if p == nil || p.To4() != nil {
		return ip
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}
