package main

import (
	"bytes"
	"context"
	"fmt"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
	"gitlab.gutocarvalho.net/open/base/goweb/probe"
	"gitlab.gutocarvalho.net/open/bolha/ajuda/internal/relnotes"
)

type server struct {
	probes *probe.Probes // /livez, /readyz and the stop
	cfg    config
	live   liveValue // lang and en_hosts: a new ajuda.yaml changes them while running (config_file.go)
	tmpl   *template.Template
	store  *store
	fs     *freescout
	fsdb   *fsdb
	auth   *auth.Auth
	policy *policy
	dir    *directory
	spool  *spool
	mail   *mailer
	dm     *dmer
	mm     *mattermost
	lookup *lookup.Client
	tokens *auth.Tokens    // API tokens (api.go), AJUDA_DATA_DIR/tokens.json
	web    *auth.WebTokens // personal tokens on /api-docs (decision 0005)

	perIP           *limiter // accepted form requests per IP per hour
	global          *limiter // accepted form requests per hour, everyone
	staffMiss       *limiter // a sign-in not on the team list looks again, once a minute at most
	tokMu           sync.Mutex
	usedTok         map[string]time.Time // form tokens already spent
	hookMu          sync.Mutex
	seenHook        map[string]time.Time // webhook bodies seen in the last minutes (replays)
	heldAlerted     *limiter             // one "requests held" alert per hour
	heldFullAlerted *limiter             // one "held at the ceiling" alert per hour
	kick            chan struct{}
	events          chan hookEvent

	// the team list's freshness (staff.go): personal tokens pause when it is older than staleAfter
	teamRoles    auth.RoleMap // the roles the bolha.us sign-in lets in (AJUDA_ROLES)
	staffMu      sync.Mutex
	staffSynced  time.Time // last successful sync with bolha.us, from the database at start (zero: never)
	staleAlerted bool
}

func newServer(cfg config, tmpl *template.Template, st *store) (*server, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	s := &server{
		cfg: cfg, tmpl: tmpl, store: st,
		fs:              newFreescout(cfg.fsURL, cfg.fsKey),
		policy:          &policy{council: cfg.council, founder: cfg.founder, mailboxes: cfg.mailboxes},
		dir:             &directory{instance: cfg.instance, token: cfg.lookupToken, roleIDs: cfg.staffRoleIDs, client: client},
		mail:            cfg.smtp,
		perIP:           newLimiter(5, time.Hour),
		global:          newLimiter(60, time.Hour),
		heldAlerted:     newLimiter(1, time.Hour),
		heldFullAlerted: newLimiter(1, time.Hour),
		staffMiss:       newLimiter(1, time.Minute),
		kick:            make(chan struct{}, 1),
		events:          make(chan hookEvent, 500),
		lookup:          lookup.New(cfg.lookups, client, "ajuda/"+version+" (+https://gitlab.gutocarvalho.net/open/bolha/ajuda)"),
		teamRoles:       teamRoleMap(cfg.auth),
	}
	s.probes = probe.New()
	s.probes.Check("database", st.ping)
	// The staleness clock survives restarts: a restart while bolha.us is failing must not make a
	// stale list fresh. Unknown (first start, database down): zero, so personal tokens wait for
	// the first good sync, which the jobs loop runs at once.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if at, err := st.staffSyncedAt(ctx); err != nil {
		log.Printf("staff: last sync unknown, personal tokens wait for the next one: %v", err)
	} else {
		s.staffSynced = at
	}
	cancel()
	if cfg.dmToken != "" {
		s.dm = &dmer{instance: cfg.instance, token: cfg.dmToken, client: client}
	}
	if cfg.mattermost != "" {
		s.mm = &mattermost{webhook: cfg.mattermost, client: client}
	}
	if cfg.fsDB != "" {
		pc, err := pgx.ParseConfig(cfg.fsDB)
		if err != nil {
			return nil, fmt.Errorf("AJUDA_FREESCOUT_DB: %w", err)
		}
		db := stdlib.OpenDB(*pc)
		db.SetMaxOpenConns(2)
		s.fsdb = &fsdb{db: db}
	}
	var err error
	if s.spool, err = newSpool(cfg.dataDir); err != nil {
		return nil, err
	}
	ac := cfg.auth
	ac.Title, ac.Family, ac.Version = "ajuda", cfg.family, version
	ac.Lang = s.language
	ac.OnError = func(w http.ResponseWriter, r *http.Request, status int, key string) {
		p := s.newPage(w, r)
		p.Status, p.ErrKey = status, key
		s.render(w, status, "error.html", p)
	}
	ac.OnEvent = func(_ *http.Request, e auth.Event) {
		log.Printf("auth %s %s:%s roles=%v level=%v %s", e.Kind, e.Source, e.Account, e.Roles, e.Level, e.Detail)
	}
	if s.auth, err = auth.New(ac); err != nil {
		return nil, err
	}
	s.tokens = newTokens(cfg.dataDir)
	s.web = s.webTokens()
	s.tokens.TrustedProxies = cfg.proxies
	return s, nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	s.probes.Register(mux)                         // /livez and /readyz
	mux.HandleFunc("GET /healthz", s.handleHealth) // docker's healthcheck and Uptime Kuma
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, "User-agent: *\nDisallow: /equipe\nDisallow: /c/\n")
	})
	assets, err := fs.Sub(assetFS, "assets")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(assets)))

	// public
	mux.HandleFunc("GET /{$}", s.handleForm)
	mux.HandleFunc("POST /{$}", s.handleSubmit)
	mux.HandleFunc("GET /release-notes", s.handleNotes)
	mux.Handle("GET /release-notes.json", relnotes.JSONHandler("ajuda", version, releases))

	// JSON API, tokens only (api.go)
	if _, err := s.apiRoutes(mux); err != nil {
		panic(err) // the embedded contract is checked by the tests
	}

	// FreeScout → ajuda, internal network only (the edge refuses /hooks/)
	mux.HandleFunc("POST /hooks/freescout", s.handleHook)

	// team
	s.auth.Register(mux)
	// signed in, and on the current team list with a role (panel.go member): one gate for every
	// panel route, so no handler can forget it
	onTeam := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, role := s.member(r); role == "" {
				s.renderError(w, r, http.StatusForbidden)
				return
			}
			h(w, r)
		}
	}
	team := func(h http.HandlerFunc) http.Handler { return s.auth.Require(auth.Viewer, onTeam(h)) }
	// every panel form is limited before CSRF reads it (CSRF parses the body only when the
	// browser sends no Sec-Fetch-Site, so a handler must never be the first to read it unlimited)
	act := func(h http.HandlerFunc) http.Handler {
		return s.auth.Require(auth.Viewer, limitBody(s.auth.CSRF(onTeam(h))))
	}
	mux.Handle("GET /equipe", team(s.handleQueue))
	mux.Handle("GET /equipe/preferencias", team(s.handlePrefs))
	// the API page: public (it holds no data, so someone with a token reads the docs again);
	// signed in on the team, it also makes and revokes the person's own tokens
	mux.HandleFunc("GET /api-docs", s.handleAPIDocs)
	mux.Handle("POST /api-docs", limitBody(s.auth.CSRF(http.HandlerFunc(s.handleAPIDocs))))
	apidocs.Register(mux)
	mux.Handle("GET /equipe/api", http.RedirectHandler("/api-docs", http.StatusMovedPermanently))
	mux.Handle("POST /equipe/preferencias", act(s.handlePrefsSave))
	mux.Handle("POST /equipe/retidos", act(s.handleReleaseHeld))
	mux.Handle("GET /c/{id}", team(s.handleConv))
	mux.Handle("POST /c/{id}/take", act(s.handleTake))
	mux.Handle("POST /c/{id}/release", act(s.handleRelease))
	mux.Handle("POST /c/{id}/note", act(s.handleNote))
	mux.Handle("POST /c/{id}/reply", act(s.handleReply))
	mux.Handle("POST /c/{id}/status", act(s.handleStatus))
	mux.Handle("POST /c/{id}/move", act(s.handleMove))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.renderError(w, r, http.StatusNotFound)
	})
	return recoverPanics(securityHeaders(mux))
}

// handleHealth: 200 when the process serves pages. The database and FreeScout are reported
// but do not fail it: the form keeps working (spool) when they are down.
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	db := "ok"
	if err := s.store.ping(ctx); err != nil {
		db = "down"
	}
	pending, held := s.spool.count()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "ok\ndb %s\nspool %d pending, %d held\n", db, pending, held)
}

// securityHeaders go on every response. The CSP allows only the app's own files: no inline
// script or style, no third party ('self' scripts exist only for the edge-injected bolha bar).
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; font-src 'self'; script-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

// maxForm is the largest panel form body (a reply or a note is the biggest one).
const maxForm = 64 << 10

// limitBody caps the body of a panel form; handlers that need less set a lower cap themselves.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
		next.ServeHTTP(w, r)
	})
}

// recoverPanics turns a panic in one request into a 500 for that request only.
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				log.Printf("panic: %s %s: %v\n%s", r.Method, r.URL.Path, v, debug.Stack())
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// page is what every template gets.
type page struct {
	Lang     string
	Family   string
	T        map[string]string
	Version  string
	Path     string
	Notes    bool
	Releases template.HTML
	Status   int
	ErrKey   string

	User   *auth.User
	Role   string
	CSRF   template.HTML
	Notice string

	APIPage apidocs.Page // /api-docs

	// form
	Cats   []category
	F      formFields
	Errors map[string]string
	Token  string
	ID     string

	// panel
	Boxes       []box
	AllBoxes    []box
	Box         box
	Filter      string
	Queue       []queueItem
	Stats       queueStats
	Page, Pages int
	Prev, Next  int
	Held        int
	Conv        *convView
	CanTakeOver bool
	Me          *staffRow
}

func (s *server) newPage(w http.ResponseWriter, r *http.Request) page {
	lang := s.language(w, r)
	p := page{Lang: lang, Family: s.cfg.family, T: translations[lang], Version: version, Path: r.URL.Path,
		Cats: categories, Errors: map[string]string{}}
	if s.auth != nil {
		if u, ok := s.auth.User(r); ok {
			p.User, p.Role = &u, s.policy.role(&u)
			p.CSRF = s.auth.CSRFInput(w, r)
		}
	}
	return p
}

func (s *server) handleNotes(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	p.Notes, p.Releases = true, relnotes.HTML(releases)
	s.render(w, http.StatusOK, "notes.html", p)
}

// renderError shows a translated error page; never an internal error's text.
func (s *server) renderError(w http.ResponseWriter, r *http.Request, status int) {
	p := s.newPage(w, r)
	p.Status = status
	s.render(w, status, "error.html", p)
}

// render executes into a buffer first, so a template error becomes a clean 500.
func (s *server) render(w http.ResponseWriter, status int, name string, data page) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("template %s: %v", name, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(buf.Bytes()) // #nosec G104 -- the client went away; nothing to do
}

func isEnHost(hosts []string, host string) bool {
	host = strings.ToLower(strings.Split(host, ":")[0])
	for _, h := range hosts {
		if strings.EqualFold(h, host) {
			return true
		}
	}
	return false
}
