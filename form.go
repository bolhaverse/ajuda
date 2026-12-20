package main

// The public form (GET / and POST /). It must keep working when FreeScout or the database are
// down (decision 0002): a valid request is written to the spool on local disk first and the
// person gets their request number; spool.go delivers it to FreeScout, now or later.
// Anti-abuse, all without third parties: honeypot, signed time token, 5 per IP per hour
// (IPv6 by /64), a global budget per hour and a ceiling on what the spool keeps.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// category of a request. Keys are stable (stored with the request). The box says where it goes;
// "team" asks who the complaint is about and goes to the council or the founder.
type category struct {
	Key   string
	Emoji string
	Box   box
}

var categories = []category{
	{"signup", "🔑", boxGeneral},
	{"account", "👤", boxGeneral},
	{"report", "🚩", boxGeneral},
	{"problem", "🐞", boxGeneral},
	{"idea", "💡", boxGeneral},
	{"team", "⚖️", boxCouncil},
	{"other", "🙋", boxGeneral},
}

func categoryOf(key string) (category, bool) {
	for _, c := range categories {
		if c.Key == key {
			return c, true
		}
	}
	return category{}, false
}

// formRequest is one request as the form collected it (also the spool record).
type formRequest struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Lang     string    `json:"lang"`
	Category string    `json:"category"`
	About    string    `json:"about,omitempty"` // team: "team" (someone on the team) | "council"
	Service  string    `json:"service,omitempty"`
	Message  string    `json:"message"`
	Name     string    `json:"name"`
	Email    string    `json:"email"`
	Mastodon string    `json:"mastodon,omitempty"`
	WhatsApp string    `json:"whatsapp,omitempty"`
	IP       string    `json:"ip"`
	From     string    `json:"from,omitempty"`
}

// box of the request: complaints about the council go to the founder.
func (r formRequest) box() box {
	c, _ := categoryOf(r.Category)
	if c.Key == "team" && r.About == "council" {
		return boxFounder
	}
	if c.Box == "" {
		return boxGeneral
	}
	return c.Box
}

type formFields struct {
	Category, About, Service, Message, Name, Email, Mastodon, WhatsApp, From string
}

var (
	// plain local@domain.tld only (no quotes, spaces, backticks, extra @)
	emailRe    = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}$`)
	mastodonRe = regexp.MustCompile(`^@?[A-Za-z0-9_]{1,30}@[A-Za-z0-9.-]{3,253}\.[A-Za-z]{2,}$`)
	nonDigit   = regexp.MustCompile(`\D`)
	ctrlRe     = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
)

// clean trims, drops control characters (keeps \n and \t) and caps the length in runes.
func clean(s string, max int) string {
	s = strings.TrimSpace(ctrlRe.ReplaceAllString(s, ""))
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func normalizeNL(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func oneLine(s string, max int) string { return clean(strings.Join(strings.Fields(s), " "), max) }

func hostOf(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	return strings.SplitN(s, "/", 2)[0]
}

func (s *server) handleForm(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	q := r.URL.Query()
	p.F.From = oneLine(q.Get("from"), 200)
	p.F.Service = oneLine(q.Get("service"), 100)
	if p.F.Service == "" && p.F.From != "" {
		p.F.Service = strings.TrimPrefix(hostOf(p.F.From), "www.")
	}
	if c := q.Get("c"); c != "" {
		if _, ok := categoryOf(c); ok {
			p.F.Category = c
		}
	}
	p.Token = s.formToken(time.Now())
	s.render(w, http.StatusOK, "form.html", p)
}

func (s *server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest)
		return
	}
	p := s.newPage(w, r)
	p.Errors = map[string]string{}
	p.F = formFields{
		Category: r.PostFormValue("category"),
		About:    r.PostFormValue("about"),
		Service:  oneLine(r.PostFormValue("service"), 100),
		Message:  clean(normalizeNL(r.PostFormValue("message")), 4000),
		Name:     oneLine(r.PostFormValue("name"), 100),
		Email:    oneLine(r.PostFormValue("email"), 200),
		Mastodon: oneLine(r.PostFormValue("mastodon"), 120),
		WhatsApp: oneLine(r.PostFormValue("whatsapp"), 40),
		From:     oneLine(r.PostFormValue("from"), 200),
	}
	T := p.T
	ip := s.clientIP(r)

	// honeypot: people never see the "website" field
	if r.PostFormValue("website") != "" {
		log.Printf("form: honeypot hit from %s", ip)
		p.ID = newID() // looks successful, nothing is kept
		s.render(w, http.StatusOK, "sent.html", p)
		return
	}
	switch s.checkFormToken(r.PostFormValue("t"), time.Now()) {
	case "fast":
		p.Errors["form"] = T["err_toofast"]
	case "bad":
		p.Errors["form"] = T["err_expired"]
	}
	cat, ok := categoryOf(p.F.Category)
	if !ok {
		p.Errors["category"] = T["err_cat"]
	}
	if cat.Key == "team" && p.F.About != "team" && p.F.About != "council" {
		p.Errors["about"] = T["err_about"]
	}
	if cat.Key != "team" {
		p.F.About = ""
	}
	if p.F.Message == "" {
		p.Errors["message"] = T["err_message"]
	}
	if p.F.Name == "" {
		p.Errors["name"] = T["err_name"]
	}
	if addr, err := mail.ParseAddress(p.F.Email); err != nil || addr.Address != p.F.Email || !emailRe.MatchString(p.F.Email) {
		p.Errors["email"] = T["err_email"]
	}
	if p.F.Mastodon != "" {
		if !mastodonRe.MatchString(p.F.Mastodon) {
			p.Errors["mastodon"] = T["err_mastodon"]
		} else if !strings.HasPrefix(p.F.Mastodon, "@") {
			p.F.Mastodon = "@" + p.F.Mastodon
		}
	}
	wa := nonDigit.ReplaceAllString(p.F.WhatsApp, "")
	if p.F.WhatsApp != "" && (len(wa) < 8 || len(wa) > 15) {
		p.Errors["whatsapp"] = T["err_whatsapp"]
	}
	if len(p.Errors) > 0 {
		p.Token = s.formToken(time.Now().Add(-10 * time.Second)) // they already spent time on the form
		s.render(w, http.StatusUnprocessableEntity, "form.html", p)
		return
	}
	expired := func() {
		p.Errors["form"] = T["err_expired"]
		p.Token = s.formToken(time.Now().Add(-10 * time.Second))
		s.render(w, http.StatusUnprocessableEntity, "form.html", p)
	}
	// A token already spent is refused before the per-IP limiter: one valid token replayed from
	// many addresses must not take a place in the limiter's table for each of them.
	if s.tokenSpent(r.PostFormValue("t")) {
		expired()
		return
	}
	key := limitKey(ip)
	if !s.perIP.allow(key) {
		p.Errors["form"] = T["err_rate"]
		p.Token = s.formToken(time.Now().Add(-10 * time.Second))
		s.render(w, http.StatusTooManyRequests, "form.html", p)
		return
	}
	// spent only once the request is otherwise accepted: past the per-IP limit, so one client
	// can't spend tokens faster than it can send requests. Losing the race to a concurrent
	// replay gives the limiter's place back.
	if !s.spendToken(r.PostFormValue("t"), time.Now()) {
		s.perIP.undo(key)
		expired()
		return
	}
	req := formRequest{
		ID: newID(), Time: time.Now().UTC(), Lang: p.Lang, Category: cat.Key, About: p.F.About,
		Service: p.F.Service, Message: p.F.Message, Name: p.F.Name, Email: p.F.Email,
		Mastodon: p.F.Mastodon, WhatsApp: wa, IP: ip, From: p.F.From,
	}
	// Over the global budget (a flood, or a real outage with many people asking at once) the
	// request is still kept, but held: it reaches FreeScout, and so the team's inboxes, only when
	// someone releases it (spool.go). One alert per hour says so.
	held := !s.global.allow("*")
	if err := s.spool.put(req, held); err != nil {
		log.Printf("form: %s not kept: %v", req.ID, err)
		if errors.Is(err, errHeldFull) {
			s.alertHeldFull()
		}
		p.Errors["form"] = T["err_rate"]
		p.Token = s.formToken(time.Now().Add(-10 * time.Second))
		s.render(w, http.StatusServiceUnavailable, "form.html", p)
		return
	}
	if held {
		s.alertHeld()
	} else {
		s.kickDelivery()
	}
	log.Printf("form: %s %s from %s kept (held=%v)", req.ID, req.Category, ip, held)
	p.ID = req.ID
	s.render(w, http.StatusOK, "sent.html", p)
}

func newID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("0102") + "-" + strings.ToUpper(hex.EncodeToString(b))
}

// clientIP: the peer, unless it is a trusted proxy (AJUDA_TRUSTED_PROXIES), then the
// right-most X-Forwarded-For entry that is not one.
func (s *server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	trusted := func(a netip.Addr) bool {
		for _, p := range s.cfg.proxies {
			if p.Contains(a.Unmap()) {
				return true
			}
		}
		return false
	}
	if !trusted(peer) {
		return peer.Unmap().String()
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		if !trusted(a) {
			return a.Unmap().String()
		}
	}
	return peer.Unmap().String()
}

// ---- form token: signed timestamp + nonce (minimum fill time, expiry, used once) ----

const (
	minFill = 3 * time.Second
	maxAge  = 6 * time.Hour
)

func (s *server) formToken(t time.Time) string {
	n := make([]byte, 8)
	_, _ = rand.Read(n)
	v := strconv.FormatInt(t.Unix(), 10) + "-" + hex.EncodeToString(n)
	return v + "." + s.signForm(v)
}

// spendToken marks a valid token as used; false if it was used before. Kept in memory for the
// token's lifetime, bounded: when full, expired entries go, then the oldest (a full map must
// never refuse everyone; the per-IP limit already bounds how fast it fills).
func (s *server) spendToken(tok string, now time.Time) bool {
	s.tokMu.Lock()
	defer s.tokMu.Unlock()
	if s.usedTok == nil {
		s.usedTok = map[string]time.Time{}
	}
	if len(s.usedTok) >= maxKeys {
		for k, at := range s.usedTok {
			if now.Sub(at) > maxAge {
				delete(s.usedTok, k)
			}
		}
		for len(s.usedTok) >= maxKeys {
			oldK, oldT := "", now
			for k, at := range s.usedTok {
				if at.Before(oldT) || oldK == "" {
					oldK, oldT = k, at
				}
			}
			delete(s.usedTok, oldK)
		}
	}
	if _, used := s.usedTok[tok]; used {
		return false
	}
	s.usedTok[tok] = now
	return true
}

// tokenSpent says whether a token was already used, without spending it.
func (s *server) tokenSpent(tok string) bool {
	s.tokMu.Lock()
	defer s.tokMu.Unlock()
	_, used := s.usedTok[tok]
	return used
}

func (s *server) signForm(v string) string {
	m := hmac.New(sha256.New, s.cfg.formKey)
	m.Write([]byte(v))
	return hex.EncodeToString(m.Sum(nil))[:32]
}

// checkFormToken returns "" if fine, "fast" if sent too quickly, "bad" if invalid or expired.
func (s *server) checkFormToken(tok string, now time.Time) string {
	v, sig, ok := strings.Cut(tok, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(s.signForm(v))) {
		return "bad"
	}
	ts, _, _ := strings.Cut(v, "-")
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

// ---- rate limit: N accepted requests per key per window, in memory ----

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

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	keep := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.n {
		l.hits[key] = keep
		return false
	}
	if _, known := l.hits[key]; !known && len(l.hits) >= maxKeys {
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.window {
				delete(l.hits, k)
			}
		}
		// Still full of live entries (many sources at once): the entry with the oldest last hit
		// goes. Refusing every new key instead would let a flood from many addresses shut the
		// form for everyone (Strix vuln-0002); the global budget still bounds the total.
		for len(l.hits) >= maxKeys {
			oldK, oldT := "", now
			for k, ts := range l.hits {
				if last := ts[len(ts)-1]; oldK == "" || last.Before(oldT) {
					oldK, oldT = k, last
				}
			}
			delete(l.hits, oldK)
		}
	}
	l.hits[key] = append(keep, now)
	return true
}

// undo takes back the last hit of key (the request it allowed was refused afterwards).
func (l *limiter) undo(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ts := l.hits[key]; len(ts) > 0 {
		if len(ts) == 1 {
			delete(l.hits, key)
		} else {
			l.hits[key] = ts[:len(ts)-1]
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
