// ajuda: the bolhaverse's help desk (ajuda.bolha.us / help.bolha.us). A public form anyone can
// use, and a panel where the moderation team answers, signed in with their bolha.us account.
// FreeScout is the hidden engine (conversations, the ajuda@ mailbox, history); ajuda is
// everything people see. See README.md and docs/decisions/.
package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"flag"
	"fmt"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // distroless has no zoneinfo

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets
var assetFS embed.FS

// config holds every setting: from ajuda.yaml, the secrets from the environment (panel.env.example).
type config struct {
	listen        string
	lang          string
	family        string
	enHosts       []string
	dataDir       string
	baseURL       string
	formKey       []byte // derived from AJUDA_SECRET
	proxies       []netip.Prefix
	dbURL         string
	fsURL         string
	fsKey         string
	fsDB          string
	webhookKey    []byte
	mailboxes     map[box]int
	council       []string
	founder       []string
	instance      string
	staffRoleIDs  []int
	lookupToken   string
	dmToken       string
	smtp          *mailer
	alertTo       string
	mattermost    string
	autocloseDays int
	retentionDays int
	lookups       lookup.Config // context about the requester on the conversation page
	auth          auth.Config
}

func env(key, fallback string) string { return envFrom(os.Getenv, key, fallback) }

// envFrom is env through get: the environment (AJUDA_LISTEN, AJUDA_DATA_DIR), or what
// fileSettings.over hands loadConfigFrom (config_file.go).
func envFrom(get func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(get(key)); v != "" {
		return v
	}
	return fallback
}

func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// loadConfigFrom reads and checks every setting through get, by its variable name: ajuda.yaml's
// values and the secrets from the environment (fileSettings.over, decision 0012). Nothing below
// reads the environment directly.
func loadConfigFrom(get func(string) string) (config, error) {
	env := func(key, fallback string) string { return envFrom(get, key, fallback) }
	c := config{
		listen:      env("AJUDA_LISTEN", ":8080"),
		lang:        env("AJUDA_LANG", "pt"),
		family:      env("AJUDA_FAMILY", "bolha"),
		enHosts:     list(env("AJUDA_EN_HOSTS", "help.bolha.us")),
		dataDir:     env("AJUDA_DATA_DIR", "/data"),
		dbURL:       get("AJUDA_DB"),
		fsURL:       env("AJUDA_FREESCOUT_URL", "http://freescout"),
		fsKey:       get("AJUDA_FREESCOUT_KEY"),
		fsDB:        get("AJUDA_FREESCOUT_DB"),
		council:     list(env("AJUDA_COUNCIL_ROLES", "Sábios")),
		founder:     list(env("AJUDA_FOUNDER_ROLES", "Fundador")),
		instance:    strings.TrimRight(env("AJUDA_INSTANCE", "https://bolha.us"), "/"),
		lookupToken: get("AJUDA_LOOKUP_TOKEN"),
		dmToken:     get("AJUDA_DM_TOKEN"),
		alertTo:     get("AJUDA_ALERT_TO"),
		mattermost:  get("AJUDA_MATTERMOST_WEBHOOK"),
		mailboxes:   map[box]int{},
	}
	if c.family != "bolha" && c.family != "gcn" {
		return c, fmt.Errorf("AJUDA_FAMILY must be bolha or gcn, got %q", c.family)
	}
	if _, _, err := net.SplitHostPort(c.listen); err != nil {
		return c, fmt.Errorf("AJUDA_LISTEN must be host:port or :port, got %q", c.listen)
	}
	if _, ok := translations[c.lang]; !ok {
		return c, fmt.Errorf("AJUDA_LANG must be pt or en, got %q", c.lang)
	}
	secret := get("AJUDA_SECRET")
	if len(secret) < 32 {
		return c, errors.New("AJUDA_SECRET must have 32+ characters (it signs the sign-in cookies and the form)")
	}
	k := sha256.Sum256([]byte("ajuda-form\x00" + secret))
	c.formKey = k[:]
	var err error
	if c.proxies, err = auth.ParseProxies(get("AJUDA_TRUSTED_PROXIES")); err != nil {
		return c, fmt.Errorf("AJUDA_TRUSTED_PROXIES: %w", err)
	}
	if c.dbURL == "" {
		return c, errors.New("AJUDA_DB is required (postgres://ajuda:...@pg-kuma:5432/ajuda)")
	}
	if c.fsKey == "" {
		return c, errors.New("AJUDA_FREESCOUT_KEY is required (a FreeScout system API key)")
	}
	if u, err := url.Parse(c.fsURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return c, fmt.Errorf("AJUDA_FREESCOUT_URL must be an http(s) URL, got %q", c.fsURL)
	}
	if wk := get("AJUDA_WEBHOOK_KEY"); wk != "" {
		c.webhookKey = []byte(wk)
	}
	for _, b := range boxes {
		name := "AJUDA_MAILBOX_" + strings.ToUpper(string(b))
		v := get(name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return c, fmt.Errorf("%s must be a FreeScout mailbox id, got %q", name, v)
		}
		c.mailboxes[b] = n
	}
	// all three are required and distinct: a complaint about the team must never fall into a
	// wider box (decision 0003), and one mailbox in two boxes would make its box ambiguous
	seen := map[int]box{}
	for _, b := range boxes {
		id := c.mailboxes[b]
		if id == 0 {
			return c, fmt.Errorf("AJUDA_MAILBOX_%s is required (the FreeScout mailbox of the %s box)", strings.ToUpper(string(b)), b)
		}
		if other, dup := seen[id]; dup {
			return c, fmt.Errorf("AJUDA_MAILBOX_%s and AJUDA_MAILBOX_%s are both %d: each box needs its own mailbox", strings.ToUpper(string(other)), strings.ToUpper(string(b)), id)
		}
		seen[id] = b
	}
	// the team list caps every session's role (panel.go member): no list, no panel
	if c.lookupToken == "" {
		return c, errors.New("AJUDA_LOOKUP_TOKEN is required (admin:read:accounts on the instance: the team list)")
	}
	for _, id := range list(env("AJUDA_STAFF_ROLE_IDS", "")) {
		n, err := strconv.Atoi(id)
		if err != nil {
			return c, fmt.Errorf("AJUDA_STAFF_ROLE_IDS: %q is not a number", id)
		}
		c.staffRoleIDs = append(c.staffRoleIDs, n)
	}
	if c.autocloseDays, err = strconv.Atoi(env("AJUDA_AUTOCLOSE_DAYS", "14")); err != nil || c.autocloseDays < 0 {
		return c, errors.New("AJUDA_AUTOCLOSE_DAYS must be a number of days (0 turns it off)")
	}
	if c.retentionDays, err = strconv.Atoi(env("AJUDA_RETENTION_DAYS", "365")); err != nil || c.retentionDays < 0 {
		return c, errors.New("AJUDA_RETENTION_DAYS must be a number of days (0 turns it off)")
	}
	if h := get("AJUDA_SMTP_HOST"); h != "" {
		c.smtp = &mailer{host: h, port: env("AJUDA_SMTP_PORT", "587"), user: get("AJUDA_SMTP_USER"),
			password: get("AJUDA_SMTP_PASSWORD"), from: env("AJUDA_SMTP_FROM", get("AJUDA_SMTP_USER"))}
		if strings.Contains(strings.ToLower(c.smtp.from), "ajuda@") {
			return c, errors.New("AJUDA_SMTP_FROM must not be the ajuda@ mailbox: replies to team notices would become conversations")
		}
	}
	// Lookups about the requester, all off unless set: AJUDA_IP_INFO (an iptools URL),
	// AJUDA_BREACHES (hibp, xon), AJUDA_REPUTATION (sfs, abuseipdb, cleantalk) and
	// AJUDA_DOMAINS (iptools); paid providers take their key from the environment.
	c.lookups = lookup.Config{IPInfo: get("AJUDA_IP_INFO"), Breaches: list(get("AJUDA_BREACHES")),
		Reputation: list(get("AJUDA_REPUTATION")), Domains: list(get("AJUDA_DOMAINS")),
		HIBPKey: get("AJUDA_HIBP_KEY"), AbuseIPDBKey: get("AJUDA_ABUSEIPDB_KEY"), CleanTalkKey: get("AJUDA_CLEANTALK_KEY")}
	if err := c.lookups.Validate(); err != nil {
		return c, fmt.Errorf("AJUDA_IP_INFO, AJUDA_BREACHES, AJUDA_REPUTATION, AJUDA_DOMAINS: %w", err)
	}
	c.auth, err = auth.FromEnv("AJUDA", get, c.dataDir)
	if err != nil {
		return c, err
	}
	c.baseURL = strings.TrimRight(c.auth.BaseURL, "/")
	return c, nil
}

// startConfig reads the settings and opens ajuda's database (decision 0012). AJUDA_CONFIG is
// required and a former setting variable refuses the start, both before anything opens. Then the
// database (AJUDA_DB is only ever a variable: ajuda.yaml's last good copy lives there), then the
// file with the secrets from the environment.
func startConfig() (config, *store, *configFile, error) {
	path := strings.TrimSpace(os.Getenv("AJUDA_CONFIG"))
	if path == "" {
		return config{}, nil, nil, errors.New("AJUDA_CONFIG is required: the path of ajuda.yaml, which holds every setting that is not a secret (config.example.yaml has every key; since 2.0 settings are read only from the file)")
	}
	if left := settingVars(os.Getenv); len(left) > 0 {
		return config{}, nil, nil, fmt.Errorf("settings are read only from ajuda.yaml since 2.0: move %s to %s and unset the variables", strings.Join(left, ", "), path)
	}
	dsn := os.Getenv("AJUDA_DB")
	if dsn == "" {
		return config{}, nil, nil, errors.New("AJUDA_DB is required (postgres://ajuda:...@pg-kuma:5432/ajuda)")
	}
	st, err := openStore(dsn)
	if err != nil {
		return config{}, nil, nil, err
	}
	cf, err := openConfigFile(path, st)
	if err != nil {
		st.db.Close()
		return config{}, nil, nil, err
	}
	f := cf.settings()
	cfg, err := f.check(os.Getenv)
	if err != nil { // the reloader accepted it a moment ago: only a racing environment gets here
		st.db.Close()
		return cfg, nil, nil, fmt.Errorf("AJUDA_CONFIG %s: %v", path, err)
	}
	if _, status := cf.rl.Current(); status.FromLastGood {
		log.Printf("config: %s refused (%v): running on the last good copy", path, status.Err)
	} else {
		log.Printf("config: %s (%s), sets %s", path, status.Digest, strings.Join(f.keys(), ", "))
	}
	return cfg, st, cf, nil
}

// healthURL is where the container healthcheck finds the server. It follows AJUDA_LISTEN.
func healthURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

func healthcheck() int {
	u, err := healthURL(env("AJUDA_LISTEN", ":8080"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(u) // #nosec G107 -- local health probe, URL built from our own listen address
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func main() {
	health := flag.Bool("healthcheck", false, "probe the local server and exit (for the container healthcheck)")
	importV0 := flag.String("import-v0", "", "bring the requests of the 0.x form (its requests.jsonl) into FreeScout, closed, and exit")
	flag.Parse()
	if *health {
		os.Exit(healthcheck())
	}
	// ajuda token add <name> --days N [--scope S]... | list | revoke <id>: needs only the data dir
	if args := flag.Args(); len(args) > 0 && args[0] == "token" {
		if err := tokenCLI(newTokens(env("AJUDA_DATA_DIR", "/data")), args[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	cfg, st, cf, err := startConfig()
	if err != nil {
		log.Fatal(err)
	}
	tmpl, err := parseTemplates()
	if err != nil {
		log.Fatal(err)
	}
	s, err := newServer(cfg, tmpl, st)
	if err != nil {
		log.Fatal(err)
	}
	if *importV0 != "" {
		created, skipped, err := s.importV0(context.Background(), *importV0)
		log.Printf("import-v0: %d created, %d already there", created, skipped)
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	srv := &http.Server{
		Addr:              cfg.listen,
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      45 * time.Second, // handlers keep their own budget at 20 s or less
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cf != nil {
		go cf.rl.Run(ctx, configEvery, func(f fileSettings) { s.applyConfig(cf, f) },
			func(err error) { log.Printf("config: new file refused, the last good one stays: %v", err) })
	}
	go s.deliveryLoop(ctx)
	go s.eventLoop(ctx)
	go s.staffLoop(ctx)
	jobsDone := make(chan struct{})
	go func() { s.runner().Run(ctx); close(jobsDone) }()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()
	log.Printf("ajuda %s listening on %s; e-mail=%v dm=%v mattermost=%v lookup=%v freescout-db=%v webhooks=%v",
		version, cfg.listen, cfg.smtp != nil, cfg.dmToken != "", cfg.mattermost != "", cfg.lookupToken != "", cfg.fsDB != "", len(cfg.webhookKey) > 0)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	// a housekeeping run sees the same cancelled context: give it a moment to record how it
	// ended; one that doesn't is taken back by the next start once its lease is over
	select {
	case <-jobsDone:
	case <-time.After(5 * time.Second):
		log.Printf("shutdown: housekeeping still running; its job is retried after the lease")
	}
}

func parseTemplates() (*template.Template, error) {
	t, err := template.New("").Funcs(template.FuncMap{
		"t": func(m map[string]string, k string) string { return m[k] },
		// dict passes several values to a sub-template: dict "T" $T "V" $v.
		"dict": func(kv ...any) map[string]any {
			m := make(map[string]any, len(kv)/2)
			for i := 0; i+1 < len(kv); i += 2 {
				if k, ok := kv[i].(string); ok {
					m[k] = kv[i+1]
				}
			}
			return m
		},
		"when": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.In(saoPaulo).Format("02/01/2006 15:04")
		},
		"cat": func(m map[string]string, key string) string { return m["cat_"+key] },
		"ago": func(m map[string]string, t time.Time) string {
			d := time.Since(t)
			switch {
			case t.IsZero():
				return ""
			case d < time.Minute:
				return m["ago_now"]
			case d < time.Hour:
				return fmt.Sprintf(m["ago_min"], int(d.Minutes()))
			case d < 48*time.Hour:
				return fmt.Sprintf(m["ago_h"], int(d.Hours()))
			}
			return fmt.Sprintf(m["ago_d"], int(d.Hours()/24))
		},
	}).Funcs(apidocs.Funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return t.Parse(apidocs.Template) // the API page shared by every app (goweb apidocs)
}

var saoPaulo = func() *time.Location {
	l, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		return time.FixedZone("BRT", -3*3600)
	}
	return l
}()

// maxServiceTokenDays caps a service token's lifetime: every token ends, and a year is the most.
const maxServiceTokenDays = 365

// tokenCLI is goweb's token CLI with one rule more: "add" needs --days, 1 to 365 (goweb makes a
// token that never ends without it, with a warning, and with --days 0 on purpose: both are
// refused here). Every --days given is checked, since the last one wins. The arguments are read
// as goweb reads them: the word after --by or --scope is their value, so "--by --days 30" names
// a creator "--days" and gives no --days at all.
func tokenCLI(t *auth.Tokens, args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "add" {
		days := 0
		for i := 1; i < len(args); i++ {
			if args[i] == "--by" || args[i] == "--scope" {
				i++ // its value, whatever it reads
				continue
			}
			if args[i] != "--days" {
				continue
			}
			if i+1 >= len(args) {
				return errors.New("--days needs a number of days, 1 to 365")
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n < 1 || n > maxServiceTokenDays {
				return fmt.Errorf("--days: 1 to %d", maxServiceTokenDays)
			}
			days = n
			i++
		}
		if days == 0 {
			return fmt.Errorf("token add needs --days N (1 to %d): a service token always ends", maxServiceTokenDays)
		}
	}
	return auth.RunTokenCLI(t, args, stdout)
}
