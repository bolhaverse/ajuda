package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
)

// fullEnv is a complete 1.4 environment: every setting a variable. 2.0 refuses the settings in
// the environment; it stays to prove sameFileYAML says the same as the variables did.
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

// overSame is sameFileYAML with doc's keys over it: a whole file where only doc's keys differ (the
// file must hold every required setting since 2.0).
func overSame(t *testing.T, doc string) (fileSettings, error) {
	t.Helper()
	base, err := parseConfigFile([]byte(sameFileYAML))
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseConfigFile([]byte(doc))
	if err != nil {
		return f, err
	}
	for k, v := range f.vals {
		base.vals[k] = v
	}
	for k, v := range f.alias {
		base.alias[k] = v
	}
	return base, nil
}

// secretsOnly is fullEnv without the settings: the environment 2.0 runs on.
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
		{"lookups:\n  domains: [iptools]\n  ip_info: " + secretish + "\n", "lookups.ip_info"},
		{"team:\n  staff_role_ids: []\n  roles: [" + secretish + "=boss]\n", "team.roles"},
		{"trusted_proxies: [" + secretish + "]\n", "trusted_proxies"},
		{"jobs: {autoclose_days: -1}\n", "jobs.autoclose_days must be"},
		{"notices:\n  smtp: {host: smtp.x, from: ajuda@bolha.us}\n", "notices.smtp.from"},
		{"freescout:\n  key_env: NOT_SET_ANYWHERE\n", "NOT_SET_ANYWHERE is not set"},
	} {
		doc, want := tc.doc, tc.want
		f, err := overSame(t, doc)
		if err == nil {
			_, err = f.check(mapEnv(secretsOnly()))
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", doc, err, want)
		}
		if err != nil && strings.Contains(err.Error(), secretish) {
			t.Errorf("%q: the error shows the value: %v", doc, err)
		}
	}
}

// TestSameFileSameConfig: the 1.4 environment's settings, written as ajuda.yaml, give the same
// config with only the secrets in the environment (the move to 2.0 changes nothing).
func TestSameFileSameConfig(t *testing.T) {
	fromEnv, err := loadConfigFrom(mapEnv(fullEnv))
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseConfigFile([]byte(sameFileYAML))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.keys()) != len(fileKeys)-9 { // every key but the nine *_env
		t.Errorf("sameFileYAML sets %v", f.keys())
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
}

// TestFileOnly: a setting comes from the file alone, never from the environment, even where the
// file leaves the key out (its default, or the key is required); the secrets, the DSNs, the
// listen address and the data dir still come from the environment (decision 0012).
func TestFileOnly(t *testing.T) {
	const sentinel = "from-the-environment-7f3a"
	env := secretsOnly()
	for _, k := range fileKeys {
		if !k.secret {
			env[k.env] = sentinel
		}
	}
	env["AJUDA_LISTEN"], env["AJUDA_DATA_DIR"] = ":9000", "/srv/ajuda"
	get := fileSettings{}.over(mapEnv(env))
	for _, k := range fileKeys {
		if got := get(k.env); !k.secret && got != "" {
			t.Errorf("%s read from the environment", k.env)
		} else if k.secret && got != fullEnv[k.env] {
			t.Errorf("secret %s not read from the environment", k.env)
		}
	}
	for _, n := range []string{"AJUDA_LISTEN", "AJUDA_DATA_DIR", "AJUDA_DB", "AJUDA_FREESCOUT_DB", "AJUDA_SECRET", "AJUDA_CLIENT_ID", "AJUDA_CLIENT_SECRET"} {
		if get(n) != env[n] {
			t.Errorf("%s not read from the environment", n)
		}
	}
	// the file's own value; a renamed secret from its new variable
	f, err := parseConfigFile([]byte("family: gcn\nfreescout:\n  key_env: FS_KEY_ELSEWHERE\n"))
	if err != nil {
		t.Fatal(err)
	}
	env["FS_KEY_ELSEWHERE"] = "other-key"
	if get := f.over(mapEnv(env)); get("AJUDA_FAMILY") != "gcn" || get("AJUDA_LANG") != "" || get("AJUDA_FREESCOUT_KEY") != "other-key" {
		t.Errorf("over: family %q lang %q", get("AJUDA_FAMILY"), get("AJUDA_LANG"))
	}

	// a file without a required key: the error names the key, not a variable 2.0 refuses
	empty, err := parseConfigFile([]byte("{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.check(mapEnv(secretsOnly())); err == nil || !strings.Contains(err.Error(), "freescout.mailboxes.general is required") {
		t.Errorf("empty file: %v", err)
	}
	f, _ = overSame(t, "")
	delete(f.vals, "AJUDA_BASE_URL")
	if _, err := f.check(mapEnv(secretsOnly())); err == nil || !strings.Contains(err.Error(), "base_url is required") {
		t.Errorf("no base_url: %v", err)
	}
	// a secret keeps its variable's name
	noKey := secretsOnly()
	delete(noKey, "AJUDA_LOOKUP_TOKEN")
	f, _ = overSame(t, "")
	if _, err := f.check(mapEnv(noKey)); err == nil || !strings.Contains(err.Error(), "AJUDA_LOOKUP_TOKEN is required") {
		t.Errorf("no lookup token: %v", err)
	}
}

// clearAjudaEnv empties every AJUDA_* the test process inherited (the test database's aside).
func clearAjudaEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "AJUDA_") && k != "AJUDA_TEST_DB" {
			t.Setenv(k, "")
		}
	}
}

// TestSettingVarsRefused: AJUDA_CONFIG is required, and a former setting variable in the
// environment refuses the start, naming the variable and its key, never the value; both before
// the database opens (no AJUDA_DB here).
func TestSettingVarsRefused(t *testing.T) {
	clearAjudaEnv(t)
	for k, v := range secretsOnly() {
		t.Setenv(k, v)
	}
	t.Setenv("AJUDA_DB", "")
	if _, _, _, err := startConfig(); err == nil || !strings.Contains(err.Error(), "AJUDA_CONFIG is required") {
		t.Errorf("no AJUDA_CONFIG: %v", err)
	}
	t.Setenv("AJUDA_CONFIG", "/nonexistent/ajuda.yaml")
	const sentinel = "value-never-shown-41c9"
	n := 0
	for _, k := range fileKeys {
		if k.secret {
			continue
		}
		n++
		t.Setenv(k.env, sentinel)
		_, _, _, err := startConfig()
		if err == nil || !strings.Contains(err.Error(), k.env+" (ajuda.yaml: "+k.key+")") {
			t.Errorf("%s: %v", k.env, err)
		}
		if err != nil && strings.Contains(err.Error(), sentinel) {
			t.Errorf("%s: the error shows the value: %v", k.env, err)
		}
		t.Setenv(k.env, "")
	}
	if n != 25 {
		t.Errorf("%d setting keys, want 25", n)
	}
	// all of them at once, in one message; an empty variable is not a setting
	for _, k := range []string{"AJUDA_LANG", "AJUDA_ROLES"} {
		t.Setenv(k, sentinel)
	}
	t.Setenv("AJUDA_FAMILY", " ")
	_, _, _, err := startConfig()
	if err == nil || !strings.Contains(err.Error(), "AJUDA_LANG (ajuda.yaml: lang), AJUDA_ROLES (ajuda.yaml: team.roles)") || strings.Contains(err.Error(), "AJUDA_FAMILY") {
		t.Errorf("several: %v", err)
	}
}

// TestExamplesHoldNoSettingVar: the shipped ajuda.env.example and docker-compose.yml never set a
// former setting variable (2.0 would refuse to start on them).
func TestExamplesHoldNoSettingVar(t *testing.T) {
	for _, name := range []string{"ajuda.env.example", "docker-compose.yml"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range fileKeys {
			if !k.secret && regexp.MustCompile(`\b`+k.env+`\b`).Match(b) {
				t.Errorf("%s names %s (ajuda.yaml: %s)", name, k.env, k.key)
			}
		}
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

// prodYAML has the shape of production's ajuda.yaml (infra-config/ajuda/setup.sh, step 6), with
// example values: no *_env key, the council and founder roles and the jobs left to their defaults.
const prodYAML = `
base_url: https://ajuda.example.social
lang: pt
en_hosts: [help.example.social]
family: bolha
trusted_proxies: [172.30.0.0/16]
instance: https://example.social
freescout:
  url: http://freescout.example.social
  mailboxes:
    general: 1
    council: 2
    founder: 3
team:
  roles: [Fundador=admin, Sábios=admin, Magos=editor, Protetores=editor]
  staff_role_ids: [3, 2, 1]
notices:
  alert_to: admin@example.social
  smtp:
    host: smtp.example.social
    port: 587
    user: notices@example.social
    from: "ajuda.example.social <notices@example.social>"
lookups:
  ip_info: https://ip.example.org
  breaches: [hibp, xon]
  reputation: [sfs, abuseipdb, cleantalk]
  domains: [iptools]
`

// prodEnv is the names production's environment holds (and nothing else of ajuda's), example
// values.
func prodEnv(dsn, config string) map[string]string {
	return map[string]string{
		"AJUDA_LISTEN": ":8080", "AJUDA_DATA_DIR": "/data", "AJUDA_CONFIG": config,
		"AJUDA_SECRET": strings.Repeat("s", 40), "AJUDA_DB": dsn, "AJUDA_FREESCOUT_KEY": "fskey",
		"AJUDA_FREESCOUT_DB": "postgres://fs@y/freescout", "AJUDA_WEBHOOK_KEY": "whkey",
		"AJUDA_CLIENT_ID": "id", "AJUDA_CLIENT_SECRET": "sec", "AJUDA_LOOKUP_TOKEN": "lookup",
		"AJUDA_DM_TOKEN": "dm", "AJUDA_SMTP_PASSWORD": "smtppw", "AJUDA_MATTERMOST_WEBHOOK": "https://mm.example/hooks/x",
		"AJUDA_HIBP_KEY": "hibp", "AJUDA_ABUSEIPDB_KEY": "abuse", "AJUDA_CLEANTALK_KEY": "ct",
	}
}

// TestStartConfig: production's environment (its 17 names) and a file of production's shape start
// 2.0 unchanged, through the real start; without AJUDA_DB it does not.
func TestStartConfig(t *testing.T) {
	dsn := testDB(t)
	clearAjudaEnv(t)
	path := filepath.Join(t.TempDir(), "ajuda.yaml")
	if err := os.WriteFile(path, []byte(prodYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	env := prodEnv(dsn, path)
	if len(env) != 17 {
		t.Fatalf("production has 17 variables, prodEnv %d", len(env))
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	c, st, cf, err := startConfig()
	if err != nil {
		t.Fatalf("production's environment and file: %v", err)
	}
	st.db.Close()
	if cf == nil || c.family != "bolha" || c.lang != "pt" || c.mailboxes[boxFounder] != 3 || c.fsKey != "fskey" ||
		string(c.webhookKey) != "whkey" || c.smtp == nil || c.smtp.password != "smtppw" || c.smtp.port != "587" ||
		c.lookups.HIBPKey != "hibp" || len(c.lookups.Reputation) != 3 || c.mattermost == "" || c.dmToken != "dm" ||
		c.council[0] != "Sábios" || c.founder[0] != "Fundador" || c.autocloseDays != 14 || c.retentionDays != 365 ||
		c.baseURL != "https://ajuda.example.social" || c.listen != ":8080" || c.dataDir != "/data" || len(c.staffRoleIDs) != 3 {
		t.Errorf("production config: %+v", comparable(c))
	}
	t.Setenv("AJUDA_DB", "")
	if _, _, _, err := startConfig(); err == nil || !strings.Contains(err.Error(), "AJUDA_DB") {
		t.Errorf("no AJUDA_DB: %v", err)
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
	f, err := overSame(t, "freescout:\n  key_env: AJUDA_FREESCOUT_KEY\n  webhook_key_env: FS_WEBHOOK\n")
	if err != nil {
		t.Fatal(err)
	}
	env := secretsOnly()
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
