package main

// Regression tests for the security review of 2026-12-20 (Strix vuln-0002 and the review that
// followed): form flood, token owners, the team list's freshness, token lifetimes, tokens of
// removed members and the audit's origin.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

// postFrom sends the form straight to the handler as if from remote (no proxy in the way):
// a flood from many addresses without thousands of TLS connections.
func (h *harness) postFrom(remote string, f url.Values) int {
	h.t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(f.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = remote
	w := httptest.NewRecorder()
	h.s.handleSubmit(w, r)
	return w.Code
}

// alerts points the server's Mattermost at a recorder and returns what it received so far.
func (h *harness) alerts() func() []string {
	var mu sync.Mutex
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		got = append(got, in["text"])
		mu.Unlock()
	}))
	h.t.Cleanup(ts.Close)
	h.s.mm = &mattermost{webhook: ts.URL, client: http.DefaultClient}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// waitAlert waits for an alert whose text holds want (alerts go out in the background).
func waitAlert(t *testing.T, got func() []string, want string) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, a := range got() {
			if strings.Contains(a, want) {
				return
			}
		}
	}
	t.Fatalf("no alert with %q; got %q", want, got())
}

func countWith(list []string, want string) int {
	n := 0
	for _, a := range list {
		if strings.Contains(a, want) {
			n++
		}
	}
	return n
}

// One valid form token replayed from many addresses must not take a place in the per-IP table
// for each of them: a spent token is refused before the limiter.
func TestFloodReplayedTokenSkipsLimiter(t *testing.T) {
	h := newHarness(t)
	f := h.validForm()
	if code := h.postFrom("198.51.100.1:1000", f); code != 200 {
		t.Fatalf("first: %d", code)
	}
	for i := 2; i < 60; i++ {
		if code := h.postFrom(fmt.Sprintf("198.51.100.%d:1000", i), f); code != 422 {
			t.Fatalf("replay %d: %d", i, code)
		}
	}
	h.s.perIP.mu.Lock()
	n := len(h.s.perIP.hits)
	h.s.perIP.mu.Unlock()
	if n != 1 {
		t.Errorf("a replayed token took %d places in the per-IP table, want 1", n)
	}
	// the limit itself still holds, and a refused request still spends nothing
	h.s.perIP = newLimiter(1, time.Hour)
	h.postFrom("203.0.113.5:1", h.validForm())
	g := h.validForm()
	if code := h.postFrom("203.0.113.5:1", g); code != 429 {
		t.Errorf("over the per-IP limit: %d", code)
	}
	if _, used := h.s.usedTok[g.Get("t")]; used {
		t.Error("token spent by a request the limiter refused")
	}
}

// A per-IP table full of live entries drops the oldest instead of refusing every newcomer.
func TestFloodLimiterFullEvictsOldest(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	h.s.perIP.mu.Lock()
	for i := 0; i < maxKeys; i++ {
		h.s.perIP.hits[fmt.Sprintf("2001:db8:%x::/64", i)] = []time.Time{now.Add(-time.Minute)}
	}
	h.s.perIP.hits["2001:db8:ffff::/64"] = []time.Time{now.Add(-50 * time.Minute)} // oldest
	delete(h.s.perIP.hits, "2001:db8:0::/64")
	h.s.perIP.mu.Unlock()
	if code := h.postFrom("203.0.113.9:1", h.validForm()); code != 200 {
		t.Fatalf("a newcomer with the table full: %d", code)
	}
	h.s.perIP.mu.Lock()
	_, oldest := h.s.perIP.hits["2001:db8:ffff::/64"]
	n := len(h.s.perIP.hits)
	h.s.perIP.mu.Unlock()
	if oldest || n != maxKeys {
		t.Errorf("oldest kept=%v, %d keys (want it gone and %d)", oldest, n, maxKeys)
	}
	// the limiter alone: full, with empty entries (a limit of 0 stores them), never panics
	l := newLimiter(0, time.Hour)
	for i := 0; i < maxKeys+5; i++ {
		l.allow(strconv.Itoa(i))
	}
}

// Held requests have their own, smaller ceiling: a held flood can't stop new requests from being
// kept once the hourly budget allows them again, and reaching it alerts the team.
func TestFloodHeldCeiling(t *testing.T) {
	h := newHarness(t)
	got := h.alerts()
	h.s.perIP = newLimiter(1000, time.Hour)
	held := filepath.Join(h.s.cfg.dataDir, "held")
	for i := 0; i < maxSpoolFiles; i++ {
		if err := os.WriteFile(filepath.Join(held, fmt.Sprintf("1220-%06X.json", i)), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := h.postFrom("198.51.100.7:1", h.validForm()); code != 200 {
		t.Fatalf("within the budget, with a held flood on disk: %d", code)
	}
	if n := len(h.spoolFiles("pending")); n != 1 {
		t.Fatalf("pending %d", n)
	}
	h.s.global = newLimiter(0, time.Hour) // over the budget: held, and held is full
	if code := h.postFrom("198.51.100.8:1", h.validForm()); code != 503 {
		t.Errorf("held over its ceiling: %d", code)
	}
	waitAlert(t, got, "retidos")
	h.postFrom("198.51.100.9:1", h.validForm())
	time.Sleep(200 * time.Millisecond)
	if n := countWith(got(), "limite de pedidos retidos"); n != 1 {
		t.Errorf("%d ceiling alerts, want 1 an hour", n)
	}
}

// Only a token without an owner is a service token: an owner ajuda doesn't know (another
// provider's account) is refused, never promoted to the system user.
func TestTokenOwnerMustBeKnown(t *testing.T) {
	h := newHarness(t)
	gen := h.fs.add(mbGeneral, "geral")
	h.staff("bia", "Sábios", "")
	for _, owner := range []string{"bolha:bia", "mastodon:", "bia"} {
		tok, _, err := h.s.tokens.CreateOwned(owner, auth.Viewer, "x", 1, []string{"read", scopeWrite})
		if err != nil {
			t.Fatal(err)
		}
		if code, out := h.apiCall(tok, "GET", "/api/v1/me", ""); code != 403 || out["error"] != "forbidden" {
			t.Errorf("owner %q: %d %v", owner, code, out)
		}
		if code, _ := h.apiCall(tok, "POST", "/api/v1/conversations/"+itoa(gen)+"/notes", `{"text":"x"}`); code != 403 {
			t.Errorf("owner %q wrote: %d", owner, code)
		}
	}
}

// The panel takes only the bolha.us sign-in: another provider's account with the same name as a
// team member is not them.
func TestPanelNeedsTeamSignIn(t *testing.T) {
	roles, _ := auth.ParseRoles("Fundador=admin,Sábios=admin,Magos=editor,Protetores=editor")
	h := newHarnessWith(t, func(c *config) {
		m := c.auth.Provider.(*auth.Mastodon)
		c.auth.Provider, c.auth.Roles = nil, nil
		c.auth.Providers = []auth.Provider{
			&auth.Mastodon{ProviderInfo: auth.ProviderInfo{Roles: roles}, Instance: m.Instance, ClientID: "id", ClientSecret: "sec"},
			&auth.Mastodon{ProviderInfo: auth.ProviderInfo{ID: "outro", Roles: roles}, Instance: m.Instance, ClientID: "id2", ClientSecret: "sec2"},
		}
	})
	h.staff("bia", "Sábios", "")
	h.masto.as("bia", "Sábios")
	signIn := func(provider string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := h.app.Client()
		c.Jar = jar
		res, err := c.Get(h.app.URL + "/login?provider=" + provider + "&next=/equipe/preferencias")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return c
	}
	if code, _ := h.do(signIn("mastodon"), "GET", "/equipe/preferencias", nil); code != 200 {
		t.Fatalf("bolha.us sign-in: %d", code)
	}
	if code, _ := h.do(signIn("outro"), "GET", "/equipe/preferencias", nil); code != 403 {
		t.Errorf("another provider's bia reached the panel: %d", code)
	}
}

// The staff job asks bolha.us every time (no cache in between), so a removal shows within one
// period.
func TestStaffRefreshBypassesCache(t *testing.T) {
	h := newHarness(t)
	ana := map[string]any{"username": "ana", "role": map[string]any{"id": "1", "name": "Protetores"}}
	bia := map[string]any{"username": "bia", "role": map[string]any{"id": "5", "name": "Sábios"}}
	h.masto.team = []map[string]any{ana, bia}
	h.s.refreshStaff(context.Background())
	h.masto.mu.Lock()
	h.masto.team = []map[string]any{bia}
	h.masto.mu.Unlock()
	h.s.refreshStaff(context.Background())
	if row, _ := h.s.store.staff(context.Background(), "ana"); row == nil || row.Active {
		t.Errorf("removed on bolha.us, still active: %+v", row)
	}
}

// Without a successful sync for staleAfter, personal tokens stop (the team list may be wrong)
// and the team is told once; the panel keeps working; service tokens too.
func TestStaleTeamListRefusesPersonalTokens(t *testing.T) {
	h := newHarness(t)
	got := h.alerts()
	bia := map[string]any{"username": "bia", "role": map[string]any{"id": "5", "name": "Sábios"}}
	h.masto.team = []map[string]any{bia}
	h.s.refreshStaff(context.Background())
	tok, _, _ := h.s.tokens.CreateOwned("mastodon:bia", auth.Viewer, "x", 1, []string{"read"})
	svc := h.token("bot")
	if code, _ := h.apiCall(tok, "GET", "/api/v1/me", ""); code != 200 {
		t.Fatalf("fresh list: %d", code)
	}
	h.masto.mu.Lock()
	h.masto.team = nil // bolha.us answers nobody: the lookup fails
	h.masto.mu.Unlock()
	h.s.setStaffSynced(time.Now().Add(-staleAfter - time.Minute))
	h.s.refreshStaff(context.Background())
	h.s.refreshStaff(context.Background())
	waitAlert(t, got, "lista da equipe")
	time.Sleep(100 * time.Millisecond)
	if n := countWith(got(), "lista da equipe"); n != 1 {
		t.Errorf("%d staleness alerts, want 1", n)
	}
	if code, out := h.apiCall(tok, "GET", "/api/v1/me", ""); code != 503 || out["error"] != "unavailable" {
		t.Errorf("personal token on a stale list: %d %v", code, out)
	}
	if code, _ := h.apiCall(svc, "GET", "/api/v1/me", ""); code != 200 {
		t.Errorf("service token on a stale list: %d", code)
	}
	if code, _ := h.do(h.client("bia", "Sábios"), "GET", "/equipe/preferencias", nil); code != 200 {
		t.Errorf("panel on a stale list: %d", code)
	}
	h.masto.mu.Lock()
	h.masto.team = []map[string]any{bia}
	h.masto.mu.Unlock()
	h.s.refreshStaff(context.Background())
	if code, _ := h.apiCall(tok, "GET", "/api/v1/me", ""); code != 200 {
		t.Errorf("after a good sync: %d", code)
	}
}

// The staleness clock is in the database: a restart with a stale last sync keeps personal
// tokens paused (it doesn't start a fresh 2 hours), and a good sync is remembered.
func TestStaleSyncSurvivesRestart(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.staff("bia", "Sábios", "")
	_, tok, _ := h.s.tokens.CreateOwned("mastodon:bia", auth.Viewer, "x", 1, []string{"read"})
	restart := func() *server {
		s, err := newServer(h.s.cfg, h.s.tmpl, h.s.store)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if _, err := restart().actorFor(ctx, tok); err != errStaleTeam {
		t.Errorf("never synced, after a restart: %v", err)
	}
	if _, err := h.db.Exec(`INSERT INTO sync_state (name, at) VALUES ('staff', now() - interval '3 hours')`); err != nil {
		t.Fatal(err)
	}
	if _, err := restart().actorFor(ctx, tok); err != errStaleTeam {
		t.Errorf("stale sync, after a restart: %v", err)
	}
	h.masto.team = []map[string]any{{"username": "bia", "role": map[string]any{"id": "5", "name": "Sábios"}}}
	h.s.refreshStaff(ctx)
	if _, err := restart().actorFor(ctx, tok); err != nil {
		t.Errorf("after a good sync and a restart: %v", err)
	}
}

// "ajuda token add" needs --days, at most 365, and every --days given is checked; a --days that
// goweb reads as the value of --by or --scope doesn't count.
func TestTokenCLINeedsDays(t *testing.T) {
	toks := newTokens(t.TempDir())
	for _, args := range [][]string{
		{"add", "bot"}, {"add", "bot", "--days", "0"}, {"add", "bot", "--days", "366"},
		{"add", "bot", "--days", "30", "--days", "3650"}, {"add", "bot", "--days", "30", "--days", "0"},
		{"add", "--by", "--days", "30"}, {"add", "bot", "--scope", "--days", "30"}, {"add", "bot", "--by", "--days", "--days", "0"}, {"add", "bot", "--days"}, {"add", "bot", "--days", "x"},
	} {
		if err := tokenCLI(toks, args, io.Discard); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	var out bytes.Buffer
	if err := tokenCLI(toks, []string{"add", "bot", "--days", "30", "--scope", "read"}, &out); err != nil {
		t.Fatal(err)
	}
	list, _ := toks.List()
	if len(list) != 1 || list[0].Expires.IsZero() || list[0].Expires.After(time.Now().Add(31*24*time.Hour)) {
		t.Fatalf("tokens %+v", list)
	}
	if err := tokenCLI(toks, []string{"list"}, io.Discard); err != nil {
		t.Errorf("list: %v", err)
	}
}

// A member who leaves the team list loses their personal tokens for good (coming back does not
// revive them), and a role that may not sign in gets no API and no panel.
func TestRemovedMemberLosesTokens(t *testing.T) {
	h := newHarness(t)
	ana := map[string]any{"username": "ana", "role": map[string]any{"id": "1", "name": "Protetores"}}
	bia := map[string]any{"username": "bia", "role": map[string]any{"id": "5", "name": "Sábios"}}
	h.masto.team = []map[string]any{ana, bia}
	h.s.refreshStaff(context.Background())
	tok, _, _ := h.s.tokens.CreateOwned("mastodon:bia", auth.Viewer, "x", 7, []string{"read"})
	keep, _, _ := h.s.tokens.CreateOwned("mastodon:ana", auth.Viewer, "y", 7, []string{"read"})
	h.masto.mu.Lock()
	h.masto.team = []map[string]any{ana}
	h.masto.mu.Unlock()
	h.s.refreshStaff(context.Background())
	if owned, _ := h.s.tokens.Owned("mastodon:bia"); len(owned) != 0 {
		t.Errorf("removed member keeps %d tokens", len(owned))
	}
	h.masto.mu.Lock()
	h.masto.team = []map[string]any{ana, bia}
	h.masto.mu.Unlock()
	h.s.refreshStaff(context.Background())
	if code, _ := h.apiCall(tok, "GET", "/api/v1/me", ""); code != 401 {
		t.Errorf("re-added member's old token: %d", code)
	}
	if code, _ := h.apiCall(keep, "GET", "/api/v1/me", ""); code != 200 {
		t.Errorf("a member still on the list lost their token: %d", code)
	}

	// a role on the team list that AJUDA_ROLES doesn't let sign in
	c := h.client("caio", "Protetores")
	ctok, _, _ := h.s.tokens.CreateOwned("mastodon:caio", auth.Viewer, "z", 7, []string{"read"})
	h.staff("caio", "Figurinhas", "")
	if code, _ := h.apiCall(ctok, "GET", "/api/v1/me", ""); code != 403 {
		t.Errorf("role that can't sign in, API: %d", code)
	}
	if code, _ := h.do(c, "GET", "/equipe/preferencias", nil); code != 403 {
		t.Errorf("role that can't sign in, panel: %d", code)
	}
}

// The log tells a write through the API (with the token's id) from a click on the panel.
func TestAuditRecordsVia(t *testing.T) {
	h := newHarness(t)
	gen := h.fs.add(mbGeneral, "geral")
	h.staff("bia", "Sábios", "")
	tok, info, _ := h.s.tokens.CreateOwned("mastodon:bia", auth.Viewer, "x", 7, []string{"read", scopeWrite})
	if code, _ := h.apiCall(tok, "POST", "/api/v1/conversations/"+itoa(gen)+"/notes", `{"text":"pela API"}`); code != 200 {
		t.Fatalf("api note: %d", code)
	}
	if code, _ := h.do(h.client("bia", "Sábios"), "POST", "/c/"+itoa(gen)+"/note", url.Values{"text": {"pelo painel"}}); code != 303 {
		t.Fatalf("panel note: %d", code)
	}
	rows, err := h.db.Query(`SELECT acct, via FROM audit WHERE conv_id=$1 ORDER BY id`, gen)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var acct, via string
		rows.Scan(&acct, &via)
		got = append(got, acct+"|"+via)
	}
	want := []string{"bia|api:" + info.ID, "bia|"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("audit %v, want %v", got, want)
	}
	_, out := h.apiCall(tok, "GET", "/api/v1/conversations/"+itoa(gen), "")
	if a := out["audit"].([]any); len(a) != 2 || a[0].(map[string]any)["via"] != "api:"+info.ID {
		t.Errorf("api audit %v", a)
	}
}

// sessionOf is the cookies c holds now. h.client shares one *http.Client (httptest's) and only
// swaps its jar, so take them right after the sign-in.
func (h *harness) sessionOf(c *http.Client) []*http.Cookie {
	h.t.Helper()
	u, _ := url.Parse(h.app.URL)
	cs := c.Jar.Cookies(u)
	if len(cs) == 0 {
		h.t.Fatal("no cookies after sign-in")
	}
	return cs
}

// browser is a client of its own holding a copy of cs (a cookie copied off a device).
func (h *harness) browser(cs []*http.Cookie) *http.Client {
	c := *h.app.Client()
	c.Jar, _ = cookiejar.New(nil)
	u, _ := url.Parse(h.app.URL)
	c.Jar.SetCookies(u, cs)
	return &c
}

// signedIn tells whether ajuda still takes the session in cs.
func signedIn(a *auth.Auth, base string, cs []*http.Cookie) bool {
	r := httptest.NewRequest("GET", base+"/equipe", nil)
	for _, c := range cs {
		r.AddCookie(c)
	}
	_, ok := a.User(r)
	return ok
}

// Logging out ends the session on the server (goweb 0.25.0): a copy of the cookie taken before
// is refused afterwards, also by a restarted server reading sessions.json from the data dir.
func TestLogoutEndsTheSession(t *testing.T) {
	h := newHarness(t)
	c := h.client("bia", "Sábios")
	saved := h.sessionOf(c)
	if !signedIn(h.s.auth, h.app.URL, saved) {
		t.Fatal("not signed in")
	}
	if code, _ := h.do(h.browser(saved), "GET", "/equipe/preferencias", nil); code != 200 {
		t.Fatalf("panel before logout: %d", code)
	}
	if code, _ := h.do(c, "POST", "/logout", url.Values{}); code != 303 {
		t.Fatalf("logout: %d", code)
	}
	if signedIn(h.s.auth, h.app.URL, saved) {
		t.Error("the cookie still works after logout")
	}
	if code, _ := h.do(h.browser(saved), "GET", "/equipe/preferencias", nil); code == 200 {
		t.Errorf("replayed cookie reached the panel: %d", code)
	}
	if _, err := os.Stat(filepath.Join(h.s.cfg.dataDir, "sessions.json")); err != nil {
		t.Errorf("sessions.json in the data dir: %v", err)
	}
	restarted, err := auth.New(h.s.cfg.auth)
	if err != nil {
		t.Fatal(err)
	}
	if signedIn(restarted, h.app.URL, saved) {
		t.Error("the cookie works again after a restart")
	}
}

// A member taken off the team list loses their open panel sessions at the next sync, and coming
// back does not revive them; the others keep theirs.
func TestRemovedMemberLosesSessions(t *testing.T) {
	h := newHarness(t)
	ana := map[string]any{"username": "ana", "role": map[string]any{"id": "1", "name": "Protetores"}}
	bia := map[string]any{"username": "bia", "role": map[string]any{"id": "5", "name": "Sábios"}}
	h.masto.team = []map[string]any{ana, bia}
	h.s.refreshStaff(context.Background())
	bs := h.sessionOf(h.client("bia", "Sábios"))
	as := h.sessionOf(h.client("ana", "Protetores"))
	if code, _ := h.do(h.browser(bs), "GET", "/equipe/preferencias", nil); code != 200 {
		t.Fatalf("panel before the removal: %d", code)
	}
	setTeam := func(team ...map[string]any) {
		h.masto.mu.Lock()
		h.masto.team = team
		h.masto.mu.Unlock()
		h.s.refreshStaff(context.Background())
	}
	setTeam(ana)
	if signedIn(h.s.auth, h.app.URL, bs) {
		t.Error("removed member's session still works")
	}
	if !signedIn(h.s.auth, h.app.URL, as) {
		t.Error("a member still on the list lost her session")
	}
	setTeam(ana, bia)
	if signedIn(h.s.auth, h.app.URL, bs) {
		t.Error("re-added member's old session came back")
	}
	if code, _ := h.do(h.browser(bs), "GET", "/equipe/preferencias", nil); code == 200 {
		t.Errorf("re-added member's old cookie reached the panel: %d", code)
	}
	if code, _ := h.do(h.browser(as), "GET", "/equipe/preferencias", nil); code != 200 {
		t.Errorf("the other member's panel: %d", code)
	}
}

// A panel form over the limit is refused before anything reads it: an oversized release of the
// held requests releases nothing (it used to read the body unlimited and fall through to
// "release" when the form could not be parsed).
func TestPanelFormBodyLimited(t *testing.T) {
	h := newHarness(t)
	h.s.global = newLimiter(0, time.Hour)
	h.submit(h.validForm())
	if len(h.spoolFiles("held")) != 1 {
		t.Fatal("not held")
	}
	sab := h.client("bia", "Sábios")
	big := url.Values{"do": {"keep"}, "pad": {strings.Repeat("x", maxForm)}}
	if code, _ := h.do(sab, "POST", "/equipe/retidos", big); code != http.StatusBadRequest {
		t.Errorf("oversized release: %d", code)
	}
	if len(h.spoolFiles("held")) != 1 {
		t.Error("an oversized form released the held requests")
	}
	// the same form within the limit still works
	if code, _ := h.do(sab, "POST", "/equipe/retidos", url.Values{}); code != http.StatusSeeOther {
		t.Errorf("release: %d", code)
	}
}
