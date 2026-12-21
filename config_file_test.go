package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
)

// fullEnv is a complete 1.4 environment: every setting a variable (what production runs on).
var fullEnv = map[string]string{
	"AJUDA_SECRET": strings.Repeat("s", 40), "AJUDA_DB": "postgres://x@y/z", "AJUDA_FREESCOUT_DB": "postgres://fs@y/freescout",
	"AJUDA_CLIENT_ID": "id", "AJUDA_CLIENT_SECRET": "sec",
	"AJUDA_FREESCOUT_KEY": "fskey", "AJUDA_WEBHOOK_KEY": "whkey", "AJUDA_LOOKUP_TOKEN": "lookup", "AJUDA_DM_TOKEN": "dm",
	"AJUDA_MATTERMOST_WEBHOOK": "https://mm.example/hooks/x", "AJUDA_SMTP_PASSWORD": "smtppw",
	"AJUDA_HIBP_KEY": "hibp", "AJUDA_ABUSEIPDB_KEY": "abuse", "AJUDA_CLEANTALK_KEY": "ct",
	// the settings ajuda.yaml can hold
	"AJUDA_BASE_URL": "https://ajuda.example.social", "AJUDA_LANG": "en", "AJUDA_EN_HOSTS": "help.example.social,help2.example.social",
	"AJUDA_FAMILY": "gcn", "AJUDA_TRUSTED_PROXIES": "172.16.0.0/12,10.0.0.0/8", "AJUDA_INSTANCE": "https://example.social",
	"AJUDA_FREESCOUT_URL":   "http://freescout",
	"AJUDA_MAILBOX_GENERAL": "1", "AJUDA_MAILBOX_COUNCIL": "2", "AJUDA_MAILBOX_FOUNDER": "3",
	"AJUDA_ROLES": "Owner=admin,Admin=admin,Moderator=editor", "AJUDA_COUNCIL_ROLES": "Admin", "AJUDA_FOUNDER_ROLES": "Owner",
	"AJUDA_STAFF_ROLE_IDS": "3,2,1", "AJUDA_ALERT_TO": "admin@example.social",
	"AJUDA_SMTP_HOST": "smtp.example.social", "AJUDA_SMTP_PORT": "2525", "AJUDA_SMTP_USER": "notices@example.social",
	"AJUDA_SMTP_FROM": "ajuda <notices@example.social>", "AJUDA_AUTOCLOSE_DAYS": "7", "AJUDA_RETENTION_DAYS": "180",
	"AJUDA_IP_INFO": "https://ip.example.org", "AJUDA_BREACHES": "hibp,xon", "AJUDA_REPUTATION": "sfs,abuseipdb,cleantalk",
	"AJUDA_DOMAINS": "iptools",
}

// sameFileYAML is fullEnv's settings as ajuda.yaml.
const sameFileYAML = `
base_url: https://ajuda.example.social
lang: en
en_hosts: [help.example.social, help2.example.social]
family: gcn
trusted_proxies: [172.16.0.0/12, 10.0.0.0/8]
instance: https://example.social
freescout:
  url: http://freescout
  mailboxes: {general: 1, council: 2, founder: 3}
team:
  roles: [Owner=admin, Admin=admin, Moderator=editor]
  council_roles: [Admin]
  founder_roles: [Owner]
  staff_role_ids: [3, 2, 1]
notices:
  alert_to: admin@example.social
  smtp: {host: smtp.example.social, port: 2525, user: notices@example.social, from: "ajuda <notices@example.social>"}
jobs: {autoclose_days: 7, retention_days: 180}
lookups:
  ip_info: https://ip.example.org
  breaches: [hibp, xon]
  reputation: [sfs, abuseipdb, cleantalk]
  domains: [iptools]
`

func mapEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// secretsOnly is fullEnv without the settings the file can hold.
func secretsOnly() map[string]string {
	out := map[string]string{}
	for k, v := range fullEnv {
		if fk, ok := keyOf(k); !ok || fk.secret {
			out[k] = v
		}
	}
	return out
}

// comparable drops what holds functions (the sign-in's provider is compared apart).
func comparable(c config) config {
	c.auth.Provider, c.auth.Providers = nil, nil
	return c
}

// TestConfigFile: config.example.yaml is a valid ajuda.yaml for the real parser and sets every
// key; the parser is strict, checks what the variables are checked for and never echoes a value.
func TestConfigFile(t *testing.T) {
	example, err := os.ReadFile("config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseConfigFile(example)
	if err != nil {
		t.Fatalf("config.example.yaml: %v", err)
	}
	if got := f.keys(); len(got) != len(fileKeys) {
		var missing []string
		for _, k := range fileKeys {
			if !slices.Contains(got, k.key) {
				missing = append(missing, k.key)
			}
		}
		t.Errorf("config.example.yaml lacks %v", missing)
	}
	c, err := f.check(mapEnv(secretsOnly()))
	if err != nil {
		t.Fatalf("config.example.yaml with the secrets: %v", err)
	}
	if c.family != "bolha" || c.mailboxes[boxFounder] != 3 || c.fsKey != "fskey" || c.smtp == nil || c.smtp.password != "smtppw" ||
		c.retentionDays != 365 || len(c.lookups.Reputation) != 3 {
		t.Errorf("example: %+v", c)
	}

	secretish := "hunter2-SECRET"
	for _, tc := range []struct{ doc, want string }{
		{"secret: abc\n", "secret"},                    // a secret is not a setting: unknown key
		{"freescout:\n  key: abc\n", "key"},            // at depth too
		{"lang: en\n---\nlang: pt\n", "more than one"}, // one document
		{"lang: '  '\n", "lang: empty"},                // leave it out instead
		{"en_hosts: []\n", "en_hosts: empty"},          // the variable can't say "none" either
		{"team:\n  roles: ['A,B']\n", "team.roles"},    // one entry per item
		{"freescout:\n  key_env: " + secretish + "\n", "freescout.key_env"},
		{"freescout:\n  mailboxes: {general: " + secretish + "}\n", "unmarshal"},
		{"notices:\n  smtp: {port: 70000}\n", "notices.smtp.port"},
	} {
		doc, want := tc.doc, tc.want
		_, err := parseConfigFile([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
		if err != nil && (strings.Contains(err.Error(), "abc") || strings.Contains(err.Error(), secretish)) {
			t.Errorf("%q: the error shows the value: %v", doc, err)
		}
	}
	// the variables' checks, in the file's words, without the value
	for _, tc := range []struct{ doc, want string }{
		{"lang: " + secretish + "\n", "lang must be"},
		{"family: " + secretish + "\n", "family must be"},
		{"freescout:\n  url: " + secretish + "\n", "freescout.url must be"},
		{"freescout:\n  mailboxes: {general: 0}\n", "freescout.mailboxes.general"},
		{"freescout:\n  mailboxes: {founder: 1}\n", "both 1"},
		{"team:\n  staff_role_ids: []\n  roles: [" + secretish + "=boss]\n", "team.roles"},
		{"trusted_proxies: [" + secretish + "]\n", "trusted_proxies"},
		{"jobs: {autoclose_days: -1}\n", "jobs.autoclose_days must be"},
		{"notices:\n  smtp: {host: smtp.x, from: ajuda@bolha.us}\n", "notices.smtp.from"},
		{"freescout:\n  key_env: NOT_SET_ANYWHERE\n", "NOT_SET_ANYWHERE is not set"},
	} {
		doc, want := tc.doc, tc.want
		f, err := parseConfigFile([]byte(doc))
		if err == nil {
			_, err = f.check(mapEnv(fullEnv))
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
		if err != nil && strings.Contains(err.Error(), secretish) {
			t.Errorf("%q: the error shows the value: %v", doc, err)
		}
	}
}

// TestFileOverEnv: with no file the environment alone is 1.4's config; the same settings in the
// file give the same config with only the secrets in the environment; and when both hold a
// setting the file wins, the environment filling what the file leaves out (decision 0010).
func TestFileOverEnv(t *testing.T) {
	fromEnv, err := loadConfigFrom(mapEnv(fullEnv))
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseConfigFile([]byte(sameFileYAML))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.envOnly(mapEnv(fullEnv))) != 0 {
		t.Errorf("sameFileYAML leaves out %v", f.envOnly(mapEnv(fullEnv)))
	}
	fromFile, err := f.check(mapEnv(secretsOnly()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(comparable(fromEnv), comparable(fromFile)) {
		t.Errorf("file and environment differ:\nenv  %+v\nfile %+v", comparable(fromEnv), comparable(fromFile))
	}
	if !reflect.DeepEqual(fromEnv.auth.Provider, fromFile.auth.Provider) {
		t.Errorf("sign-in differs: %+v %+v", fromEnv.auth.Provider, fromFile.auth.Provider)
	}

	// precedence: the file's keys win, the environment fills the rest
	env := map[string]string{}
	for k, v := range fullEnv {
		env[k] = v
	}
	env["AJUDA_LANG"], env["AJUDA_FAMILY"], env["AJUDA_LISTEN"] = "pt", "bolha", ":9000"
	f, err = parseConfigFile([]byte("family: gcn\nfreescout:\n  key_env: FS_KEY_ELSEWHERE\njobs: {retention_days: 30}\n"))
	if err != nil {
		t.Fatal(err)
	}
	env["FS_KEY_ELSEWHERE"] = "other-key"
	c, err := f.check(mapEnv(env))
	if err != nil {
		t.Fatal(err)
	}
	if c.family != "gcn" || c.retentionDays != 30 || c.fsKey != "other-key" { // the file
		t.Errorf("file did not win: family %q retention %d key from %v", c.family, c.retentionDays, c.fsKey == "other-key")
	}
	if c.lang != "pt" || c.listen != ":9000" || c.autocloseDays != 7 || c.dmToken != "dm" { // the environment
		t.Errorf("environment did not fill in: %+v", c)
	}
	if left := f.envOnly(mapEnv(env)); !slices.Contains(left, "AJUDA_LANG") || slices.Contains(left, "AJUDA_FAMILY") || slices.Contains(left, "AJUDA_DM_TOKEN") {
		t.Errorf("envOnly: %v", left)
	}
}

// TestReload: lang and en_hosts change at once, the rest waits for a restart (the log says
// which), a broken file is refused and the last good one stays, and a restart with a broken file
// starts on the last good one, kept in ajuda's database.
func TestReload(t *testing.T) {
	h := newHarness(t)
	for k, v := range secretsOnly() {
		t.Setenv(k, v)
	}
	path := filepath.Join(t.TempDir(), "ajuda.yaml")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path+".tmp", []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
	}
	configSettle = -1
	t.Cleanup(func() { configSettle = 0 })
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	write(sameFileYAML)
	cf, err := openConfigFile(path, h.s.store)
	if err != nil {
		t.Fatal(err)
	}
	if _, st := cf.rl.Current(); st.FromLastGood || st.Err != nil {
		t.Fatalf("start: %+v", st)
	}
	f0, _ := cf.rl.Current()
	h.s.applyConfig(cf, f0) // lang en: the harness started on pt
	if _, body := get(t, h.client("", ""), h.app.URL+"/"); !strings.Contains(body, `lang="en"`) {
		t.Errorf("the page does not follow the file's lang")
	}
	if strings.Contains(logs.String(), "restart to apply") {
		t.Errorf("nothing changed since start: %s", logs.String())
	}

	write(strings.Replace(strings.Replace(sameFileYAML, "lang: en", "lang: pt", 1), "family: gcn", "family: bolha", 1))
	if changed, err := cf.rl.Check(); !changed || err != nil {
		t.Fatalf("check: %v %v", changed, err)
	}
	nf, _ := cf.rl.Current()
	h.s.applyConfig(cf, nf)
	if l := h.s.liveCfg(); l.lang != "pt" || strings.Join(l.enHosts, ",") != "help.example.social,help2.example.social" {
		t.Errorf("live settings: %+v", l)
	}
	if !strings.Contains(logs.String(), "restart to apply family") {
		t.Errorf("log does not name the restart-only key: %s", logs.String())
	}
	if h.s.cfg.family != "bolha" { // the harness's; a restart-only key never touches the running config
		t.Errorf("family changed while running: %q", h.s.cfg.family)
	}
	_, body := get(t, h.client("", ""), h.app.URL+"/")
	if !strings.Contains(body, `lang="pt-BR"`) {
		t.Errorf("the page does not follow the new lang")
	}

	// a broken file: refused, the last good one stays
	write("lang: fr\n")
	if changed, err := cf.rl.Check(); changed || err == nil {
		t.Fatalf("bad file: %v %v", changed, err)
	}
	if f, _ := cf.rl.Current(); f.vals["AJUDA_LANG"] != "pt" {
		t.Error("a refused file replaced the settings")
	}
	// a file the environment can't complete is refused too
	write("freescout:\n  key_env: NOT_SET_ANYWHERE\n")
	if _, err := cf.rl.Check(); err == nil || !strings.Contains(err.Error(), "NOT_SET_ANYWHERE") {
		t.Fatalf("file naming an unset variable: %v", err)
	}

	// a restart with the broken file starts on the last good copy (in the database)
	write("lang: fr\n")
	cf2, err := openConfigFile(path, h.s.store)
	if err != nil {
		t.Fatalf("restart with a bad file: %v", err)
	}
	f, st := cf2.rl.Current()
	if !st.FromLastGood || f.vals["AJUDA_LANG"] != "pt" || f.vals["AJUDA_FAMILY"] != "bolha" {
		t.Errorf("last good: %v %+v", f.vals, st)
	}
	if lg, _ := (confkit.DBLastGood{DB: h.s.store.db}).LoadLastGood(); strings.Contains(string(lg), "fskey") {
		t.Error("a secret reached the database")
	}
	// no last good copy and a broken file: no start
	if _, err := h.s.store.db.Exec(`DELETE FROM confkit_last_good`); err != nil {
		t.Fatal(err)
	}
	if _, err := openConfigFile(path, h.s.store); err == nil {
		t.Error("started on a broken file with no last good copy")
	}
}

// TestStartConfig: the start without AJUDA_CONFIG is 1.4's (the environment alone, no file);
// with it, the database opens first and the file goes over the environment.
func TestStartConfig(t *testing.T) {
	dsn := testDB(t)
	for k, v := range fullEnv {
		t.Setenv(k, v)
	}
	t.Setenv("AJUDA_DB", dsn)
	t.Setenv("AJUDA_CONFIG", "")
	c, st, cf, err := startConfig()
	if err != nil || cf != nil || c.family != "gcn" || c.lang != "en" {
		t.Fatalf("no file: %v %v %+v", err, cf, c)
	}
	st.db.Close()

	path := filepath.Join(t.TempDir(), "ajuda.yaml")
	if err := os.WriteFile(path, []byte("family: bolha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AJUDA_CONFIG", path)
	c, st, cf, err = startConfig()
	if err != nil || cf == nil || c.family != "bolha" || c.lang != "en" {
		t.Fatalf("with a file: %v %+v", err, c)
	}
	st.db.Close()
	t.Setenv("AJUDA_DB", "")
	if _, _, _, err := startConfig(); err == nil || !strings.Contains(err.Error(), "AJUDA_DB") {
		t.Errorf("no AJUDA_DB with a file: %v", err)
	}
}

// TestEnvAliasRefused: a *_env key names its own variable or a fresh one outside AJUDA_*, never
// a DSN, AJUDA_SECRET or another key's secret (its value would go where this key's goes), and
// two keys never share one variable.
func TestEnvAliasRefused(t *testing.T) {
	for _, tc := range []struct{ doc, want string }{
		{"notices:\n  mattermost_webhook_env: AJUDA_DB\n", "notices.mattermost_webhook_env: AJUDA_DB"},
		{"notices:\n  dm_token_env: AJUDA_FREESCOUT_DB\n", "notices.dm_token_env: AJUDA_FREESCOUT_DB"},
		{"lookups:\n  hibp_key_env: AJUDA_SECRET\n", "lookups.hibp_key_env: AJUDA_SECRET"},
		{"lookups:\n  hibp_key_env: AJUDA_CLIENT_SECRET\n", "AJUDA_CLIENT_SECRET"},
		{"lookups:\n  cleantalk_key_env: AJUDA_FREESCOUT_KEY\n", "lookups.cleantalk_key_env: AJUDA_FREESCOUT_KEY"}, // another key's default
		{"freescout:\n  key_env: SHARED\n  webhook_key_env: SHARED\n", "already named by freescout.key_env"},
	} {
		doc, want := tc.doc, tc.want
		_, err := parseConfigFile([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
	}
	// its own default, or a fresh name, is fine and is what gets read
	f, err := parseConfigFile([]byte("freescout:\n  key_env: AJUDA_FREESCOUT_KEY\n  webhook_key_env: FS_WEBHOOK\n"))
	if err != nil {
		t.Fatal(err)
	}
	env := secretsOnly()
	for k, v := range fullEnv {
		env[k] = v
	}
	env["FS_WEBHOOK"] = "fresh-webhook-key"
	c, err := f.check(mapEnv(env))
	if err != nil || string(c.webhookKey) != "fresh-webhook-key" || c.fsKey != "fskey" {
		t.Fatalf("own default and fresh name: %v", err)
	}
	// an unset fresh name: the error names the variable, never a value
	delete(env, "FS_WEBHOOK")
	if _, err := f.check(mapEnv(env)); err == nil || !strings.Contains(err.Error(), "FS_WEBHOOK is not set") {
		t.Errorf("unset: %v", err)
	}
}
