package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/gcn/goweb/api"
	"gitlab.gutocarvalho.net/open/gcn/goweb/auth"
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

// The API page is for the team only, and the menu links it only there.
func TestAPIPageTeamOnly(t *testing.T) {
	h := newHarness(t)
	anon := h.client("", "")
	if code, _ := h.do(anon, "GET", "/equipe/api", nil); code == 200 {
		t.Fatal("API page open to anyone")
	}
	if _, body := h.do(anon, "GET", "/", nil); strings.Contains(body, `href="/equipe/api"`) {
		t.Fatal("public page links the API page")
	}
	ana := h.client("ana", "Protetores")
	code, body := h.do(ana, "GET", "/equipe/api", nil)
	if code != 200 || !strings.Contains(body, "/api/v1/openapi.json") || !strings.Contains(body, `href="/equipe/api" aria-current="page"`) {
		t.Fatalf("API page: %d", code)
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
