package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

// The contract and the routes change together.
func TestAPISpecMatchesRoutes(t *testing.T) {
	r, err := (&server{}).apiRoutesForSpec()
	if err != nil {
		t.Fatal(err)
	}
	if diff := api.CheckSpec(openapiDoc, r.Routes()); len(diff) > 0 {
		t.Fatalf("openapi.yaml and the routes differ:\n%s", strings.Join(diff, "\n"))
	}
}

func (h *harness) apiCall(token, method, path, body string) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, h.app.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := h.app.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		h.t.Fatalf("%s %s: content type %q", method, path, ct)
	}
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (h *harness) token(name string, scopes ...string) string {
	h.t.Helper()
	v, _, err := h.s.tokens.CreateScoped(name, "test", time.Hour, scopes)
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

// Tokens only; a token sees only its boxes (another box is 404, like the panel); writes need
// conversations:write, run as the system user and are logged as the token.
func TestAPIAccessAndWrites(t *testing.T) {
	h := newHarness(t)
	gen := h.fs.add(mbGeneral, "ajuda geral")
	council := h.fs.add(mbCouncil, "sobre a equipe")
	reader := h.token("leitor")
	all := h.token("conselho", "read", "boxes:all")
	writer := h.token("bot", "read", "conversations:write")

	if code, _ := h.apiCall("", "GET", "/api/v1/conversations", ""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := h.apiCall("ajuda_0000000000000000_wrong", "GET", "/api/v1/me", ""); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	if code, out := h.apiCall("", "GET", "/api/v1/nope", ""); code != 401 || out["error"] != "unauthorized" {
		t.Fatalf("unknown path without token: %d %v", code, out)
	}
	if code, out := h.apiCall(reader, "GET", "/api/v1/nope", ""); code != 404 || out["error"] != "not_found" {
		t.Fatalf("unknown path: %d %v", code, out)
	}
	if code, out := h.apiCall("", "GET", "/api/v1/openapi.json", ""); code != 200 || out["openapi"] != "3.1.0" {
		t.Fatalf("spec: %d", code)
	}
	if code, out := h.apiCall(reader, "GET", "/api/v1/health", ""); code != 200 || out["app"] != "ajuda" || out["version"] != version {
		t.Fatalf("health: %d %v", code, out)
	}
	if code, out := h.apiCall(reader, "GET", "/api/v1/me", ""); code != 200 || out["token"] != "leitor" || len(out["boxes"].([]any)) != 1 {
		t.Fatalf("me: %d %v", code, out)
	}

	code, out := h.apiCall(reader, "GET", "/api/v1/conversations", "")
	if code != 200 || out["total"].(float64) != 1 || out["version"] != version {
		t.Fatalf("list: %d %v", code, out)
	}
	if it := out["items"].([]any)[0].(map[string]any); it["id"].(float64) != float64(gen) || it["box"] != "general" {
		t.Fatalf("list item: %v", it)
	}
	if code, _ := h.apiCall(reader, "GET", "/api/v1/conversations?box=council", ""); code != 400 {
		t.Fatalf("council box with read only: %d", code)
	}
	if code, _ := h.apiCall(reader, "GET", "/api/v1/conversations/"+strconv.Itoa(council), ""); code != 404 {
		t.Fatalf("council conversation with read only: %d", code)
	}
	if code, _ := h.apiCall(all, "GET", "/api/v1/conversations/"+strconv.Itoa(council), ""); code != 200 {
		t.Fatalf("council conversation with boxes:all: %d", code)
	}
	if code, _ := h.apiCall(reader, "GET", "/api/v1/conversations?limit=500", ""); code != 400 {
		t.Fatalf("limit 500: %d", code)
	}

	note := `{"text":"conferido"}`
	path := "/api/v1/conversations/" + strconv.Itoa(gen)
	if code, out := h.apiCall(reader, "POST", path+"/notes", note); code != 403 || out["error"] != "forbidden" {
		t.Fatalf("write without scope: %d %v", code, out)
	}
	if code, _ := h.apiCall(writer, "POST", "/api/v1/conversations/"+strconv.Itoa(council)+"/notes", note); code != 404 {
		t.Fatalf("write to a box it doesn't see: %d", code)
	}
	if code, out := h.apiCall(writer, "POST", path+"/notes", note); code != 200 || out["action"] != "note" {
		t.Fatalf("note: %d %v", code, out)
	}
	if code, out := h.apiCall(writer, "POST", path+"/replies", `{"text":"oi","status":"weird"}`); code != 422 || out["error"] != "invalid" {
		t.Fatalf("bad status: %d %v", code, out)
	}
	if code, _ := h.apiCall(writer, "POST", path+"/notes", `{"text":"x","extra":1}`); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	if code, out := h.apiCall(writer, "POST", path+"/status", `{"status":"closed"}`); code != 200 || out["status"] != "closed" {
		t.Fatalf("status: %d %v", code, out)
	}
	if h.fs.get(strconv.Itoa(gen)).Status != statusClosed {
		t.Fatal("status not changed in FreeScout")
	}
	code, out = h.apiCall(reader, "GET", path, "")
	if code != 200 {
		t.Fatalf("conversation: %d", code)
	}
	audit := out["audit"].([]any)
	if len(audit) != 2 || audit[0].(map[string]any)["acct"] != "token:bot" {
		t.Fatalf("audit: %v", audit)
	}
	found := false
	for _, th := range out["threads"].([]any) {
		if m := th.(map[string]any); m["kind"] == "note" && m["text"] == "conferido" {
			found = true
		}
	}
	if !found {
		t.Fatalf("note not among threads: %v", out["threads"])
	}
}

// /api-docs is public (docs only); the menu shows it to the team; on the team, the page makes
// personal tokens (read, plus conversations:write when ticked) that act as the member.
func TestAPIDocsPage(t *testing.T) {
	h := newHarness(t)
	anon := h.client("", "")
	code, body := h.do(anon, "GET", "/api-docs", nil)
	if code != 200 || !strings.Contains(body, "/conversations") || strings.Contains(body, `name="action" value="create"`) {
		t.Fatalf("public API page: %d", code)
	}
	if _, body := h.do(anon, "GET", "/", nil); strings.Contains(body, `href="/api-docs"`) {
		t.Fatal("public page links the API page")
	}
	if code, _ := h.do(anon, "GET", "/equipe/api", nil); code != 301 {
		t.Errorf("old address: %d", code)
	}
	if code, _ := h.do(anon, "POST", "/api-docs", url.Values{"action": {"create"}, "name": {"x"}, "days": {"7"}}); code == 200 {
		if n, _ := h.s.tokens.List(); len(n) > 0 {
			t.Fatal("anonymous made a token")
		}
	}
	ana := h.client("ana", "Protetores")
	code, body = h.do(ana, "GET", "/api-docs", nil)
	if code != 200 || !strings.Contains(body, `href="/api-docs" aria-current="page"`) || !strings.Contains(body, `value="conversations:write"`) {
		t.Fatalf("team API page: %d", code)
	}
	code, body = h.do(ana, "POST", "/api-docs", url.Values{"action": {"create"}, "name": {"leitura"}, "days": {"7"}})
	tok := regexp.MustCompile(`ajuda_[0-9a-f]{16}_[A-Za-z0-9_-]+`).FindString(body)
	if code != 200 || tok == "" {
		t.Fatalf("make a token: %d", code)
	}
	if code, out := h.apiCall(tok, "GET", "/api/v1/me", ""); code != 200 || out["kind"] != "person" || out["acct"] != "ana" {
		t.Fatalf("personal token: %d %v", code, out)
	}
	gen := h.fs.add(mbGeneral, "ajuda geral")
	if code, _ := h.apiCall(tok, "POST", "/api/v1/conversations/"+strconv.Itoa(gen)+"/notes", `{"text":"x"}`); code != 403 {
		t.Errorf("read-only personal token wrote: %d", code)
	}
	_, body = h.do(ana, "POST", "/api-docs", url.Values{"action": {"create"}, "name": {"bot"}, "days": {"30"}, "scope": {scopeWrite}})
	w := regexp.MustCompile(`ajuda_[0-9a-f]{16}_[A-Za-z0-9_-]+`).FindString(body)
	if code, out := h.apiCall(w, "POST", "/api/v1/conversations/"+strconv.Itoa(gen)+"/notes", `{"text":"x"}`); code != 200 {
		t.Errorf("write token: %d %v", code, out)
	}
	if _, body = h.do(ana, "POST", "/api-docs", url.Values{"action": {"create"}, "name": {"all"}, "days": {"7"}, "scope": {scopeAllBoxes}}); regexp.MustCompile(`ajuda_[0-9a-f]{16}_`).MatchString(body) {
		t.Error("a personal token got boxes:all")
	}
}

// apiRoutesForSpec builds the routes on a throwaway mux, for the contract test.
func (s *server) apiRoutesForSpec() (*api.Router, error) {
	if s.tokens == nil {
		s.tokens = newTokens("")
	}
	if s.auth == nil {
		s.auth = &auth.Auth{}
	}
	return s.apiRoutes(http.NewServeMux())
}

// A personal token (made on /api-docs, Owner = the sign-in) acts as its member: the boxes of
// their current role, their FreeScout user and name in the log; demoted it sees less, removed
// it answers 403 (decision 0005).
func TestPersonalTokens(t *testing.T) {
	h := newHarness(t)
	gen := h.fs.add(mbGeneral, "ajuda geral")
	council := h.fs.add(mbCouncil, "sobre a equipe")
	h.staff("bia", "Sábios", "")
	tok, _, err := h.s.tokens.CreateOwned("mastodon:bia", auth.Viewer, "script da bia", 7, []string{"read", scopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	code, out := h.apiCall(tok, "GET", "/api/v1/me", "")
	if code != 200 || out["kind"] != "person" || out["acct"] != "bia" || out["role"] != "Sábios" || len(out["boxes"].([]any)) < 2 {
		t.Fatalf("me: %d %v", code, out)
	}
	if code, _ := h.apiCall(tok, "GET", "/api/v1/conversations/"+strconv.Itoa(council), ""); code != 200 {
		t.Fatalf("Sábia reads the council box: %d", code)
	}
	path := "/api/v1/conversations/" + strconv.Itoa(gen)
	if code, out := h.apiCall(tok, "POST", path+"/replies", `{"text":"oi, já resolvemos"}`); code != 200 {
		t.Fatalf("reply: %d %v", code, out)
	}
	var acct string
	h.db.QueryRow(`SELECT acct FROM audit WHERE conv_id=$1 ORDER BY id DESC LIMIT 1`, gen).Scan(&acct)
	if acct != "bia" {
		t.Errorf("logged as %q, want bia", acct)
	}
	if c := h.fs.get(strconv.Itoa(gen)); c.Assignee == nil || c.Assignee.ID != h.fsUserOf("bia") {
		t.Errorf("reply by a member takes a free conversation: %+v, bia %d", c.Assignee, h.fsUserOf("bia"))
	}

	h.staff("bia", "Protetores", "") // demoted: the council box closes for the token too
	if code, _ := h.apiCall(tok, "GET", "/api/v1/conversations/"+strconv.Itoa(council), ""); code != 404 {
		t.Errorf("demoted token still reads the council box: %d", code)
	}
	if code, _ := h.apiCall(tok, "GET", "/api/v1/conversations?box=council", ""); code != 400 {
		t.Errorf("demoted token lists the council box: %d", code)
	}
	h.db.Exec(`UPDATE staff SET active=false WHERE acct='bia'`) // off the team list
	for _, c := range []struct{ m, p, b string }{{"GET", "/api/v1/me", ""}, {"GET", path, ""}, {"POST", path + "/notes", `{"text":"x"}`}} {
		if code, out := h.apiCall(tok, c.m, c.p, c.b); code != 403 || out["error"] != "forbidden" {
			t.Errorf("removed member, %s %s: %d %v", c.m, c.p, code, out)
		}
	}
	// someone never on the team
	other, _, _ := h.s.tokens.CreateOwned("mastodon:zé", auth.Viewer, "zé", 1, []string{"read"})
	if code, _ := h.apiCall(other, "GET", "/api/v1/me", ""); code != 403 {
		t.Errorf("owner not on the team: %d", code)
	}
}
