package main

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
)

// ajuda.yaml (decisions 0010 and 0012): every setting that is not a secret, in one file the
// pipeline writes, named by AJUDA_CONFIG (required since 2.0). Each key stands for one AJUDA_*
// variable name, the name loadConfigFrom checks it under; since 2.0 those settings come only from
// the file, and a former setting variable still in the environment refuses the start
// (settingVars), naming the key to use. Unknown keys are refused, so a secret pasted in the file
// is refused too; errors name the key, never the value.
//
// Secrets are never in the file. Where the app runs (AJUDA_LISTEN, AJUDA_DATA_DIR), its two
// databases (AJUDA_DB, AJUDA_FREESCOUT_DB), AJUDA_SECRET and the sign-in app (AJUDA_CLIENT_ID,
// AJUDA_CLIENT_SECRET) stay fixed variables. The other secrets stay in their variables too, and
// the file may name a different variable for one with a *_env field (freescout.key_env: ...).
//
// The app reads the file again every 30 s. lang and en_hosts change at once; the rest is built
// at start and waits for a restart, which the log says. A file that does not load is refused,
// logged with the reason, and the last good one stays (kept in the database, so a restart with
// a broken file still starts on it).

type fileConfig struct {
	BaseURL        *string        `yaml:"base_url"`
	Lang           *string        `yaml:"lang"`
	EnHosts        []string       `yaml:"en_hosts"`
	Family         *string        `yaml:"family"`
	TrustedProxies []string       `yaml:"trusted_proxies"`
	Instance       *string        `yaml:"instance"`
	FreeScout      *fileFreeScout `yaml:"freescout"`
	Team           *fileTeam      `yaml:"team"`
	Notices        *fileNotices   `yaml:"notices"`
	Jobs           *fileJobs      `yaml:"jobs"`
	Lookups        *fileLookups   `yaml:"lookups"`
}

type fileFreeScout struct {
	URL           *string `yaml:"url"`
	KeyEnv        *string `yaml:"key_env"`
	WebhookKeyEnv *string `yaml:"webhook_key_env"`
	Mailboxes     *struct {
		General *int `yaml:"general"`
		Council *int `yaml:"council"`
		Founder *int `yaml:"founder"`
	} `yaml:"mailboxes"`
}

type fileTeam struct {
	Roles          []string `yaml:"roles"`
	CouncilRoles   []string `yaml:"council_roles"`
	FounderRoles   []string `yaml:"founder_roles"`
	StaffRoleIDs   []int    `yaml:"staff_role_ids"`
	LookupTokenEnv *string  `yaml:"lookup_token_env"`
}

type fileNotices struct {
	AlertTo              *string `yaml:"alert_to"`
	DMTokenEnv           *string `yaml:"dm_token_env"`
	MattermostWebhookEnv *string `yaml:"mattermost_webhook_env"`
	SMTP                 *struct {
		Host        *string `yaml:"host"`
		Port        *int    `yaml:"port"`
		User        *string `yaml:"user"`
		From        *string `yaml:"from"`
		PasswordEnv *string `yaml:"password_env"`
	} `yaml:"smtp"`
}

type fileJobs struct {
	AutocloseDays *int `yaml:"autoclose_days"`
	RetentionDays *int `yaml:"retention_days"`
}

type fileLookups struct {
	IPInfo          *string  `yaml:"ip_info"`
	Breaches        []string `yaml:"breaches"`
	Reputation      []string `yaml:"reputation"`
	Domains         []string `yaml:"domains"`
	HIBPKeyEnv      *string  `yaml:"hibp_key_env"`
	AbuseIPDBKeyEnv *string  `yaml:"abuseipdb_key_env"`
	CleanTalkKeyEnv *string  `yaml:"cleantalk_key_env"`
}

// fileKey is one key of ajuda.yaml and the variable it stands for. A secret key (*_env) holds
// the name of the variable that holds the value; the others hold the value.
type fileKey struct {
	key, env string
	secret   bool
	live     bool // changes without a restart
}

// fileKeys: every key, in the file's order (config.example.yaml sets them all, TestConfigFile).
var fileKeys = []fileKey{
	{key: "base_url", env: "AJUDA_BASE_URL"},
	{key: "lang", env: "AJUDA_LANG", live: true},
	{key: "en_hosts", env: "AJUDA_EN_HOSTS", live: true},
	{key: "family", env: "AJUDA_FAMILY"},
	{key: "trusted_proxies", env: "AJUDA_TRUSTED_PROXIES"},
	{key: "instance", env: "AJUDA_INSTANCE"},
	{key: "freescout.url", env: "AJUDA_FREESCOUT_URL"},
	{key: "freescout.key_env", env: "AJUDA_FREESCOUT_KEY", secret: true},
	{key: "freescout.webhook_key_env", env: "AJUDA_WEBHOOK_KEY", secret: true},
	{key: "freescout.mailboxes.general", env: "AJUDA_MAILBOX_GENERAL"},
	{key: "freescout.mailboxes.council", env: "AJUDA_MAILBOX_COUNCIL"},
	{key: "freescout.mailboxes.founder", env: "AJUDA_MAILBOX_FOUNDER"},
	{key: "team.roles", env: "AJUDA_ROLES"},
	{key: "team.council_roles", env: "AJUDA_COUNCIL_ROLES"},
	{key: "team.founder_roles", env: "AJUDA_FOUNDER_ROLES"},
	{key: "team.staff_role_ids", env: "AJUDA_STAFF_ROLE_IDS"},
	{key: "team.lookup_token_env", env: "AJUDA_LOOKUP_TOKEN", secret: true},
	{key: "notices.alert_to", env: "AJUDA_ALERT_TO"},
	{key: "notices.dm_token_env", env: "AJUDA_DM_TOKEN", secret: true},
	{key: "notices.mattermost_webhook_env", env: "AJUDA_MATTERMOST_WEBHOOK", secret: true},
	{key: "notices.smtp.host", env: "AJUDA_SMTP_HOST"},
	{key: "notices.smtp.port", env: "AJUDA_SMTP_PORT"},
	{key: "notices.smtp.user", env: "AJUDA_SMTP_USER"},
	{key: "notices.smtp.from", env: "AJUDA_SMTP_FROM"},
	{key: "notices.smtp.password_env", env: "AJUDA_SMTP_PASSWORD", secret: true},
	{key: "jobs.autoclose_days", env: "AJUDA_AUTOCLOSE_DAYS"},
	{key: "jobs.retention_days", env: "AJUDA_RETENTION_DAYS"},
	{key: "lookups.ip_info", env: "AJUDA_IP_INFO"},
	{key: "lookups.breaches", env: "AJUDA_BREACHES"},
	{key: "lookups.reputation", env: "AJUDA_REPUTATION"},
	{key: "lookups.domains", env: "AJUDA_DOMAINS"},
	{key: "lookups.hibp_key_env", env: "AJUDA_HIBP_KEY", secret: true},
	{key: "lookups.abuseipdb_key_env", env: "AJUDA_ABUSEIPDB_KEY", secret: true},
	{key: "lookups.cleantalk_key_env", env: "AJUDA_CLEANTALK_KEY", secret: true},
}

func keyOf(env string) (fileKey, bool) {
	for _, k := range fileKeys {
		if k.env == env {
			return k, true
		}
	}
	return fileKey{}, false
}

// fileSettings is what the file sets: values by variable name, and for secrets the name of the
// variable that holds them (alias). No secret value is ever held here.
type fileSettings struct {
	vals  map[string]string // AJUDA_LANG → "en"
	alias map[string]string // AJUDA_FREESCOUT_KEY → FREESCOUT_API_KEY
}

func (f fileSettings) has(env string) bool {
	_, v := f.vals[env]
	_, a := f.alias[env]
	return v || a
}

// over is what loadConfigFrom reads: a setting from the file alone (never the environment, even
// when the file leaves it out), a secret from the variable the file names or its own, and
// anything else (the DSNs, AJUDA_SECRET, the sign-in app, AJUDA_LISTEN, AJUDA_DATA_DIR) from the
// environment.
func (f fileSettings) over(getenv func(string) string) func(string) string {
	return func(name string) string {
		k, isKey := keyOf(name)
		switch {
		case isKey && !k.secret:
			return f.vals[name]
		case isKey:
			if n, ok := f.alias[name]; ok {
				return getenv(n)
			}
		}
		return getenv(name)
	}
}

// keys are the file keys it sets, in the file's order.
func (f fileSettings) keys() []string {
	var out []string
	for _, k := range fileKeys {
		if f.has(k.env) {
			out = append(out, k.key)
		}
	}
	return out
}

// settingVars are the former setting variables (every key that is not a secret) still set in the
// environment, each with the key that holds it now: since 2.0 any of them refuses the start
// (startConfig), so a setting never silently stops counting. Only names, never values.
func settingVars(getenv func(string) string) []string {
	var out []string
	for _, k := range fileKeys {
		if !k.secret && strings.TrimSpace(getenv(k.env)) != "" {
			out = append(out, k.env+" (ajuda.yaml: "+k.key+")")
		}
	}
	return out
}

// parseConfigFile decodes ajuda.yaml (strict) and checks its shape: empty values, list entries,
// variable names. The values are checked with the environment by check.
func parseConfigFile(data []byte) (fileSettings, error) {
	var fc fileConfig
	if err := confkit.Decode(data, &fc); err != nil {
		return fileSettings{}, err
	}
	f := fileSettings{vals: map[string]string{}, alias: map[string]string{}}
	var errs []error
	fail := func(env, why string) {
		k, _ := keyOf(env)
		errs = append(errs, fmt.Errorf("%s: %s", k.key, why))
	}
	str := func(env string, v *string) {
		if v == nil {
			return
		}
		if strings.TrimSpace(*v) == "" {
			fail(env, "empty (leave the key out instead)")
			return
		}
		f.vals[env] = strings.TrimSpace(*v)
	}
	num := func(env string, v *int) {
		if v != nil {
			f.vals[env] = strconv.Itoa(*v)
		}
	}
	// a list: one entry each, none empty or with a comma. mayBeEmpty: [] turns the setting off
	// (a list whose variable has a default refuses [], since the variable can't say "none" either)
	lst := func(env string, v []string, mayBeEmpty bool) {
		if v == nil {
			return
		}
		if len(v) == 0 && !mayBeEmpty {
			fail(env, "empty (leave the key out for the default)")
			return
		}
		for _, e := range v {
			if strings.TrimSpace(e) == "" || strings.Contains(e, ",") {
				fail(env, "one entry per item, none empty")
				return
			}
		}
		f.vals[env] = strings.Join(v, ",")
	}
	secret := func(env string, v *string) {
		if v == nil {
			return
		}
		k, _ := keyOf(env)
		if err := confkit.CheckEnvName(k.key, *v); err != nil {
			errs = append(errs, err)
			return
		}
		if *v == "" {
			fail(env, "empty (leave the key out to read "+env+")")
			return
		}
		// a key reads its own variable or one outside ajuda's: never another AJUDA_* (a DSN,
		// AJUDA_SECRET or another key's secret would go where this one's goes, maybe outside)
		if *v != env && strings.HasPrefix(*v, "AJUDA_") {
			errs = append(errs, fmt.Errorf("%s: %s is ajuda's own variable for something else; name %s or a variable outside AJUDA_*", k.key, *v, env))
			return
		}
		for other, name := range f.alias {
			if name == *v {
				o, _ := keyOf(other)
				errs = append(errs, fmt.Errorf("%s: %s is already named by %s; each secret needs its own variable", k.key, *v, o.key))
				return
			}
		}
		f.alias[env] = *v
	}
	str("AJUDA_BASE_URL", fc.BaseURL)
	str("AJUDA_LANG", fc.Lang)
	lst("AJUDA_EN_HOSTS", fc.EnHosts, false)
	str("AJUDA_FAMILY", fc.Family)
	lst("AJUDA_TRUSTED_PROXIES", fc.TrustedProxies, true)
	str("AJUDA_INSTANCE", fc.Instance)
	if s := fc.FreeScout; s != nil {
		str("AJUDA_FREESCOUT_URL", s.URL)
		secret("AJUDA_FREESCOUT_KEY", s.KeyEnv)
		secret("AJUDA_WEBHOOK_KEY", s.WebhookKeyEnv)
		if m := s.Mailboxes; m != nil {
			num("AJUDA_MAILBOX_GENERAL", m.General)
			num("AJUDA_MAILBOX_COUNCIL", m.Council)
			num("AJUDA_MAILBOX_FOUNDER", m.Founder)
		}
	}
	if t := fc.Team; t != nil {
		lst("AJUDA_ROLES", t.Roles, false)
		// goweb's error quotes the entry; say which one instead (a value never in an error)
		for i, r := range t.Roles {
			if _, err := auth.ParseRoles(r); err != nil && !strings.Contains(r, ",") {
				fail("AJUDA_ROLES", fmt.Sprintf("entry %d: a role as Name or Name=admin|editor|viewer", i+1))
				break
			}
		}
		lst("AJUDA_COUNCIL_ROLES", t.CouncilRoles, false)
		lst("AJUDA_FOUNDER_ROLES", t.FounderRoles, false)
		if t.StaffRoleIDs != nil {
			ids := make([]string, len(t.StaffRoleIDs))
			for i, n := range t.StaffRoleIDs {
				ids[i] = strconv.Itoa(n)
			}
			lst("AJUDA_STAFF_ROLE_IDS", ids, true)
		}
		secret("AJUDA_LOOKUP_TOKEN", t.LookupTokenEnv)
	}
	if n := fc.Notices; n != nil {
		str("AJUDA_ALERT_TO", n.AlertTo)
		secret("AJUDA_DM_TOKEN", n.DMTokenEnv)
		secret("AJUDA_MATTERMOST_WEBHOOK", n.MattermostWebhookEnv)
		if s := n.SMTP; s != nil {
			str("AJUDA_SMTP_HOST", s.Host)
			if s.Port != nil && (*s.Port < 1 || *s.Port > 65535) {
				fail("AJUDA_SMTP_PORT", "a port, 1-65535")
			} else {
				num("AJUDA_SMTP_PORT", s.Port)
			}
			str("AJUDA_SMTP_USER", s.User)
			str("AJUDA_SMTP_FROM", s.From)
			secret("AJUDA_SMTP_PASSWORD", s.PasswordEnv)
		}
	}
	if j := fc.Jobs; j != nil {
		num("AJUDA_AUTOCLOSE_DAYS", j.AutocloseDays)
		num("AJUDA_RETENTION_DAYS", j.RetentionDays)
	}
	if l := fc.Lookups; l != nil {
		str("AJUDA_IP_INFO", l.IPInfo)
		lst("AJUDA_BREACHES", l.Breaches, true)
		lst("AJUDA_REPUTATION", l.Reputation, true)
		lst("AJUDA_DOMAINS", l.Domains, true)
		secret("AJUDA_HIBP_KEY", l.HIBPKeyEnv)
		secret("AJUDA_ABUSEIPDB_KEY", l.AbuseIPDBKeyEnv)
		secret("AJUDA_CLEANTALK_KEY", l.CleanTalkKeyEnv)
	}
	if len(errs) > 0 {
		return fileSettings{}, errs[0]
	}
	return f, nil
}

// check runs loadConfigFrom on the file and the secrets in getenv: every check a setting goes
// through, and each variable a *_env key names must be set. The config it returns is the one to run on.
func (f fileSettings) check(getenv func(string) string) (config, error) {
	for _, k := range fileKeys {
		if n, ok := f.alias[k.env]; ok {
			if _, err := confkit.Env(k.key, n, getenv); err != nil {
				return config{}, err // names the variable, never a value
			}
		}
	}
	c, err := loadConfigFrom(f.over(getenv))
	if err != nil {
		return c, fileError(err, f)
	}
	return c, nil
}

var (
	varName = regexp.MustCompile(`\bAJUDA_[A-Z0-9_]+\b`)
	// a quoted value in an error ("got %q"): never echoed on the file path, it could be a secret
	// pasted under the wrong key
	quotedValue = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// fileError says loadConfigFrom's error in the file's words ("AJUDA_LANG must be pt or en" →
// "lang must be pt or en", "AJUDA_MAILBOX_GENERAL is required" → "freescout.mailboxes.general is
// required"), without the value. A secret keeps its variable's name unless the file renames it.
func fileError(err error, f fileSettings) error {
	msg := varName.ReplaceAllStringFunc(err.Error(), func(v string) string {
		if k, ok := keyOf(v); ok && (!k.secret || f.has(v)) {
			return k.key
		}
		return v
	})
	return fmt.Errorf("%s", quotedValue.ReplaceAllString(msg, "a value"))
}

// configFile is ajuda.yaml while the server runs: the reloader, and what the process started
// with (the keys that differ from it, outside the live ones, wait for a restart).
type configFile struct {
	rl      *confkit.Reloader[fileSettings]
	started fileSettings

	mu      sync.Mutex
	pending []string
}

// configEvery is how often the file is read again; configSettle is confkit's wait before reading
// a changed file a second time (0: its default, 1 s; the tests turn it off).
var (
	configEvery  = 30 * time.Second
	configSettle time.Duration
)

// openConfigFile reads ajuda.yaml with its last good copy in ajuda's database (confkit's table):
// a restart on a broken file starts on that copy, and says so. A file is accepted only when it
// passes every check together with the environment.
func openConfigFile(path string, st *store) (*configFile, error) {
	parse := func(b []byte) (fileSettings, error) {
		f, err := parseConfigFile(b)
		if err != nil {
			return f, err
		}
		_, err = f.check(os.Getenv)
		return f, err
	}
	rl, err := confkit.NewReloader(path, confkit.Options{LastGood: confkit.DBLastGood{DB: st.db}, Settle: configSettle}, parse)
	if err != nil {
		return nil, fmt.Errorf("AJUDA_CONFIG %s: %v", path, err)
	}
	f, _ := rl.Current()
	return &configFile{rl: rl, started: f}, nil
}

func (c *configFile) settings() fileSettings {
	f, _ := c.rl.Current()
	return f
}

// changed records a new file and returns the keys, outside the live ones, that differ from what
// the process started with.
func (c *configFile) changed(f fileSettings) []string {
	var out []string
	for _, k := range fileKeys {
		if k.live {
			continue
		}
		a, inA := c.started.vals[k.env]
		b, inB := f.vals[k.env]
		x, inX := c.started.alias[k.env]
		y, inY := f.alias[k.env]
		if a != b || inA != inB || x != y || inX != inY {
			out = append(out, k.key)
		}
	}
	c.mu.Lock()
	c.pending = out
	c.mu.Unlock()
	return out
}

// liveSettings are the settings a new file changes at once (fileKeys with live).
type liveSettings struct {
	lang    string
	enHosts []string
}

// liveCfg is what the pages read: the live settings in force (the start's until a file changes
// them).
func (s *server) liveCfg() *liveSettings {
	if l := s.live.Load(); l != nil {
		return l
	}
	return &liveSettings{lang: s.cfg.lang, enHosts: s.cfg.enHosts}
}

type liveValue = atomic.Pointer[liveSettings]

// applyConfig takes a new ajuda.yaml while running: lang and en_hosts at once, the rest named in
// the log as waiting for a restart. The reloader only hands over a file that passed check.
func (s *server) applyConfig(cf *configFile, f fileSettings) {
	c, err := f.check(os.Getenv)
	if err != nil { // the environment changed under the process: never, but say so
		log.Printf("config: new file not applied: %v", err)
		return
	}
	s.live.Store(&liveSettings{lang: c.lang, enHosts: slices.Clone(c.enHosts)})
	_, st := cf.rl.Current()
	msg := fmt.Sprintf("config: %s (%s) applied: lang %s, en_hosts %s", st.Path, st.Digest, c.lang, strings.Join(c.enHosts, ","))
	if p := cf.changed(f); len(p) > 0 {
		msg += "; restart to apply " + strings.Join(p, ", ")
	}
	log.Print(msg)
}
