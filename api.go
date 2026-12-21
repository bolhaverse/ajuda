package main

// The JSON API (goweb docs/api-standard.md): /api/v1, the contract at /api/v1/openapi.json,
// tokens only, never a session; all kept hashed in AJUDA_DATA_DIR/tokens.json. Two kinds:
//
//   - personal: made by a team member on /api-docs (goweb WebTokens, Owner = their sign-in). It
//     acts as them: the boxes their role on the team list sees (refreshed every 30 minutes),
//     their FreeScout user, their name in the log; off the team list, it stops working and is
//     deleted at the next sync; while the list is stale (staleAfter), it pauses.
//   - service: "ajuda token add <name> --days N" on the server (no owner), for a script or
//     another app. It acts in FreeScout as the system user and goes to the log as "token:<name>".
//
// Scopes of a service token:
//   - read (a token made without scopes has it): the general box, its conversations and
//     their messages, form data and log;
//   - boxes:all: the council and founder boxes too (complaints about the team): only for a
//     consumer of the council's;
//   - conversations:write: notes, replies (FreeScout e-mails the person) and status.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/api"
	"gitlab.gutocarvalho.net/open/base/goweb/apidocs"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

//go:embed openapi.yaml
var openapiDoc []byte

const (
	scopeAllBoxes = "boxes:all"
	scopeWrite    = "conversations:write"
)

// apiActor is who a token acts as, worked out on each request.
type apiActor struct {
	Kind   string // person | service
	Acct   string // in the log: the member, or token:<name>
	Role   string // person: their current role
	Boxes  []box
	fsAcct string // whose FreeScout user makes the changes
	fsName string
	via    string // in the log: api:<token id> (a panel click has none)
}

type actorKey struct{}

var (
	errNotOnTeam = errors.New("the token's owner is not on the team list")
	errStaleTeam = errors.New("the team list is out of date: personal tokens are paused until it is refreshed")
)

// actorFor: only a token without an owner is a service token. A personal token acts as its
// member while they are on the team list with a role the sign-in lets in, with the boxes of
// that role; an owner ajuda doesn't recognise (another provider's account) is refused, never
// taken for a service token. While the team list is stale (staleAfter) personal tokens pause.
func (s *server) actorFor(ctx context.Context, tok auth.Token) (apiActor, error) {
	if tok.Owner != "" {
		acct, ok := ownerAcct(tok.Owner)
		if !ok {
			return apiActor{}, errNotOnTeam
		}
		if s.staffStale() {
			return apiActor{}, errStaleTeam
		}
		row, err := s.store.staff(ctx, acct)
		if err != nil {
			return apiActor{}, err
		}
		role := s.teamRole(row)
		if role == "" {
			return apiActor{}, errNotOnTeam
		}
		return apiActor{Kind: "person", Acct: row.Acct, Role: role, Boxes: s.policy.visibleBoxes(role),
			fsAcct: row.Acct, fsName: row.Name, via: "api:" + tok.ID}, nil
	}
	a := apiActor{Kind: "service", Acct: "token:" + tok.Name, fsAcct: systemAcct, fsName: "ajuda.bolha.us", via: "api:" + tok.ID}
	if s.tokens.Has(tok, scopeAllBoxes) {
		for _, b := range boxes {
			if s.policy.mailboxes[b] > 0 {
				a.Boxes = append(a.Boxes, b)
			}
		}
	} else {
		a.Boxes = []box{boxGeneral}
	}
	return a, nil
}

// withActor puts the token's actor in the request, or refuses a personal token whose member
// left the team.
func (s *server) withActor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, _ := auth.TokenFrom(r)
		a, err := s.actorFor(r.Context(), tok)
		switch {
		case errors.Is(err, errStaleTeam):
			api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, err.Error())
			return
		case errors.Is(err, errNotOnTeam):
			api.Error(w, http.StatusForbidden, api.CodeForbidden, err.Error())
			return
		case err != nil:
			log.Printf("api: actor: %v", err)
			api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "the database did not answer")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, a)))
	}
}

// ownerAcct is the team account of a personal token's owner (User.Key() is "source:id"; the
// team list is keyed by the id of the bolha.us sign-in, source "mastodon").
func ownerAcct(owner string) (string, bool) {
	if owner == "" {
		return "", false
	}
	src, id, ok := strings.Cut(owner, ":")
	return id, ok && src == teamSource && id != "" // the team list is bolha.us accounts only
}

func actorOf(r *http.Request) apiActor { a, _ := r.Context().Value(actorKey{}).(apiActor); return a }

func (s *server) apiRoutes(mux *http.ServeMux) (*api.Router, error) {
	// the Auth method (goweb v0.26): token events go to the Auth's OnEvent, and it checks the owner
	// of a local account's token on every use (ajuda has no local accounts; personal tokens are
	// checked against the team list in withActor)
	read := func(h http.HandlerFunc) http.Handler { return s.auth.RequireBearer(s.tokens, s.withActor(h)) }
	write := func(h http.HandlerFunc) http.Handler {
		return s.auth.RequireScope(s.tokens, scopeWrite, s.withActor(h))
	}
	// unknown paths under /api/ answer JSON, behind the token as well: probing needs one
	r := api.NewRouter(mux, func(h http.Handler) http.Handler { return s.auth.RequireBearer(s.tokens, h) })
	if err := r.ServeSpec(openapiDoc); err != nil {
		return nil, err
	}
	r.Handle("GET /health", read(s.apiHealth))
	r.Handle("GET /me", read(s.apiMe))
	r.Handle("GET /conversations", read(s.apiList))
	r.Handle("GET /conversations/{id}", read(s.apiConv))
	r.Handle("POST /conversations/{id}/notes", write(s.apiNote))
	r.Handle("POST /conversations/{id}/replies", write(s.apiReply))
	r.Handle("POST /conversations/{id}/status", write(s.apiStatus))
	return r, nil
}

func (s *server) apiCanSee(a apiActor, b box) bool {
	for _, x := range a.Boxes {
		if x == b && s.policy.mailboxes[b] != 0 {
			return true
		}
	}
	return false
}

func (s *server) apiHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	now := api.Time(time.Now())
	h := api.Health{App: "ajuda", Version: version, Checks: map[string]api.Check{}}
	if err := s.store.ping(ctx); err != nil {
		h.Checks["database"] = api.Check{Status: api.StatusDown, Detail: "unreachable"}
	} else {
		h.Checks["database"] = api.Check{Status: api.StatusOK, At: now}
	}
	if _, _, err := s.fs.listConversations(ctx, listFilter{MailboxID: s.policy.mailboxes[boxGeneral], Page: 1, PageSize: 1}); err != nil {
		h.Checks["freescout"] = api.Check{Status: api.StatusDown, Detail: "unreachable"}
	} else {
		h.Checks["freescout"] = api.Check{Status: api.StatusOK, At: now}
	}
	// the form keeps requests on disk while FreeScout is away: some waiting is normal, held
	// ones wait for the council
	pending, held := s.spool.count()
	c := api.Check{Status: api.StatusOK, Detail: strconv.Itoa(pending) + " pending, " + strconv.Itoa(held) + " held", At: now}
	if pending > 0 || held > 0 {
		c.Status, c.At = api.StatusDegraded, nil
	}
	h.Checks["spool"] = c
	api.WriteHealth(w, h)
}

type apiMeOut struct {
	Version string   `json:"version"`
	Kind    string   `json:"kind"` // person | service
	Acct    string   `json:"acct"` // as it shows in the log
	Role    string   `json:"role"` // person: their current role
	Token   string   `json:"token"`
	ID      string   `json:"id"`
	Scopes  []string `json:"scopes"`
	Boxes   []box    `json:"boxes"`
	Expires *string  `json:"expires"`
}

func (s *server) apiMe(w http.ResponseWriter, r *http.Request) {
	tok, _ := auth.TokenFrom(r)
	a := actorOf(r)
	var scopes []string
	for _, sc := range []string{auth.ScopeRead, scopeAllBoxes, scopeWrite} {
		if s.tokens.Has(tok, sc) {
			scopes = append(scopes, sc)
		}
	}
	api.JSON(w, http.StatusOK, apiMeOut{Version: version, Kind: a.Kind, Acct: a.Acct, Role: a.Role, Token: tok.Name, ID: tok.ID, Scopes: scopes,
		Boxes: a.Boxes, Expires: api.Time(tok.Expires)})
}

type apiPerson struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type apiConvItem struct {
	ID        int       `json:"id"`
	Number    int       `json:"number"`
	Subject   string    `json:"subject"`
	Status    string    `json:"status"`
	Box       box       `json:"box"`
	Customer  apiPerson `json:"customer"`
	Category  string    `json:"category"`
	Mastodon  string    `json:"mastodon"`
	Assignee  string    `json:"assignee"`
	Waiting   bool      `json:"waiting"`
	Closing   bool      `json:"closing"`
	CreatedAt *string   `json:"created_at"`
	UpdatedAt *string   `json:"updated_at"`
}

type apiListOut struct {
	Version string        `json:"version"`
	Box     box           `json:"box"`
	Status  string        `json:"status"`
	Items   []apiConvItem `json:"items"`
	api.List
}

// apiListMax is how far into a box the list reads (FreeScout pages of 100).
const apiListMax = 2000

func (s *server) apiList(w http.ResponseWriter, r *http.Request) {
	a := actorOf(r)
	pg, err := api.ParsePage(r)
	if err != nil {
		api.Error(w, http.StatusBadRequest, api.CodeBadParameter, err.Error())
		return
	}
	q := r.URL.Query()
	b := box(q.Get("box"))
	if b == "" {
		b = boxGeneral
	}
	if !s.apiCanSee(a, b) {
		api.Error(w, http.StatusBadRequest, api.CodeBadParameter, "box: one of the boxes in /api/v1/me")
		return
	}
	status := q.Get("status")
	var statuses []string
	switch status {
	case "", "open":
		status, statuses = "open", []string{statusActive, statusPending}
	case "closed":
		statuses = []string{statusClosed}
	default:
		api.Error(w, http.StatusBadRequest, api.CodeBadParameter, "status: open or closed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	mb := s.policy.mailboxes[b]
	want := min(pg.Offset+pg.Limit, apiListMax)
	var all []fsConversation
	total := 0
	for page := 1; len(all) < want; page++ {
		list, p, err := s.fs.listConversations(ctx, listFilter{MailboxID: mb, Statuses: statuses, Page: page, PageSize: 100})
		if err != nil {
			log.Printf("api: list: %v", err)
			api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "FreeScout did not answer")
			return
		}
		total = p.TotalElements
		all = append(all, list...)
		if page >= p.TotalPages || len(list) == 0 {
			break
		}
	}
	created := map[int]time.Time{}
	for _, c := range all {
		created[c.ID] = c.CreatedAt
	}
	var items []apiConvItem
	for _, it := range s.queueItems(ctx, all, mb, b, 0) {
		items = append(items, apiConvItem{ID: it.ID, Number: it.Number, Subject: it.Subject, Status: it.Status, Box: b,
			Customer: apiPerson{Name: it.Customer, Email: it.Email}, Category: it.Category, Mastodon: it.Mastodon,
			Assignee: it.Assignee, Waiting: it.Waiting, Closing: it.Closing,
			CreatedAt: api.Time(created[it.ID]), UpdatedAt: api.Time(it.Updated)})
	}
	window, _ := api.Window(items, pg)
	if window == nil {
		window = []apiConvItem{}
	}
	api.JSON(w, http.StatusOK, apiListOut{Version: version, Box: b, Status: status, Items: window,
		List: api.List{Total: total, Limit: pg.Limit, Offset: pg.Offset}})
}

type apiThread struct {
	Kind   string  `json:"kind"` // customer | message | note | event
	Author string  `json:"author"`
	At     *string `json:"at"`
	Text   string  `json:"text"`
}

type apiRequest struct {
	FormID    string  `json:"form_id"`
	Category  string  `json:"category"`
	Service   string  `json:"service"`
	Lang      string  `json:"lang"`
	IP        string  `json:"ip"`
	Mastodon  string  `json:"mastodon"`
	WhatsApp  string  `json:"whatsapp"`
	Origin    string  `json:"origin"`
	CreatedAt *string `json:"created_at"`
}

type apiAudit struct {
	At     *string `json:"at"`
	Acct   string  `json:"acct"`
	Via    string  `json:"via"` // api:<token id> for a write through the API, empty for the panel
	Action string  `json:"action"`
	Detail string  `json:"detail"`
}

type apiConvOut struct {
	Version string `json:"version"`
	apiConvItem
	Request *apiRequest `json:"request"` // null when it came by e-mail
	Threads []apiThread `json:"threads"`
	Audit   []apiAudit  `json:"audit"`
}

// apiLoad loads a conversation the token may see; otherwise it answers 404, as if it did not
// exist.
func (s *server) apiLoad(ctx context.Context, w http.ResponseWriter, r *http.Request) (*fsConversation, box, bool) {
	a := actorOf(r)
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		api.Error(w, http.StatusNotFound, api.CodeNotFound, "no such conversation")
		return nil, "", false
	}
	c, err := s.fs.conversation(ctx, id)
	if errors.Is(err, errNotFound) {
		api.Error(w, http.StatusNotFound, api.CodeNotFound, "no such conversation")
		return nil, "", false
	}
	if err != nil {
		log.Printf("api: conversation %d: %v", id, err)
		api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "FreeScout did not answer")
		return nil, "", false
	}
	b, ok := s.policy.boxOf(c.MailboxID)
	if !ok || !s.apiCanSee(a, b) || c.State == "deleted" {
		api.Error(w, http.StatusNotFound, api.CodeNotFound, "no such conversation")
		return nil, "", false
	}
	return c, b, true
}

func (s *server) apiConv(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	c, b, ok := s.apiLoad(ctx, w, r)
	if !ok {
		return
	}
	out := apiConvOut{Version: version, Threads: []apiThread{}, Audit: []apiAudit{}}
	if items := s.queueItems(ctx, []fsConversation{*c}, c.MailboxID, b, 0); len(items) == 1 {
		it := items[0]
		out.apiConvItem = apiConvItem{ID: it.ID, Number: it.Number, Subject: it.Subject, Status: it.Status, Box: b,
			Customer: apiPerson{Name: it.Customer, Email: it.Email}, Category: it.Category, Mastodon: it.Mastodon,
			Assignee: it.Assignee, Waiting: it.Waiting, Closing: it.Closing,
			CreatedAt: api.Time(c.CreatedAt), UpdatedAt: api.Time(it.Updated)}
	}
	if m, err := s.store.request(ctx, c.ID); err != nil {
		log.Printf("api: request %d: %v", c.ID, err)
	} else if m != nil {
		out.Request = &apiRequest{FormID: m.FormID, Category: m.Category, Service: m.Service, Lang: m.Lang, IP: m.IP,
			Mastodon: m.Mastodon, WhatsApp: m.WhatsApp, Origin: m.Origin, CreatedAt: api.Time(m.CreatedAt)}
	}
	for _, t := range threadViews(c) {
		out.Threads = append(out.Threads, apiThread{Kind: t.Kind, Author: t.Author, At: api.Time(t.At), Text: t.Text})
	}
	if rows, err := s.store.auditFor(ctx, c.ID); err != nil {
		log.Printf("api: audit %d: %v", c.ID, err)
	} else {
		for _, a := range rows {
			out.Audit = append(out.Audit, apiAudit{At: api.Time(a.At), Acct: a.Acct, Via: a.Via, Action: a.Action, Detail: a.Detail})
		}
	}
	api.JSON(w, http.StatusOK, out)
}

type apiDone struct {
	Version      string `json:"version"`
	Conversation int    `json:"conversation"`
	Action       string `json:"action"`
	Status       string `json:"status,omitempty"`
}

// apiWrite reads the JSON body, loads the conversation and runs one change as the token's actor
// (the member, or the system user for a service token), recorded in the log under their name.
func (s *server) apiWrite(w http.ResponseWriter, r *http.Request, body any, check func() []api.FieldError,
	do func(ctx context.Context, c *fsConversation, sys int) (action, detail string, err error)) {
	a := actorOf(r)
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(body); err != nil {
		api.Error(w, http.StatusBadRequest, api.CodeBadJSON, "the body must be a JSON object with the fields in the document")
		return
	}
	if fields := check(); len(fields) > 0 {
		api.Fail(w, http.StatusUnprocessableEntity, api.Problem{Error: api.CodeInvalid, Message: "see fields", Fields: fields})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	c, _, ok := s.apiLoad(ctx, w, r)
	if !ok {
		return
	}
	sys, err := s.ensureFSUser(ctx, a.fsAcct, a.fsName)
	if err != nil {
		log.Printf("api: FreeScout user of %s: %v", a.Acct, err)
		api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "FreeScout did not answer")
		return
	}
	action, detail, err := do(ctx, c, sys)
	if err != nil {
		log.Printf("api: %s on %d by %s: %v", action, c.ID, a.Acct, err)
		api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "FreeScout did not answer")
		return
	}
	if err := s.store.audit(ctx, a.Acct, a.via, c.ID, action, detail); err != nil {
		log.Printf("api: audit: %v", err)
	}
	api.JSON(w, http.StatusOK, apiDone{Version: version, Conversation: c.ID, Action: action, Status: map[bool]string{true: detail}[action != "note"]})
}

func textField(text string) (string, []api.FieldError) {
	t := clean(normalizeNL(text), 10000)
	if t == "" {
		return "", []api.FieldError{{Field: "text", Code: "required"}}
	}
	return t, nil
}

func (s *server) apiNote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	var text string
	s.apiWrite(w, r, &in, func() (f []api.FieldError) { text, f = textField(in.Text); return f },
		func(ctx context.Context, c *fsConversation, sys int) (string, string, error) {
			return "note", "", s.fs.addNote(ctx, c.ID, sys, text)
		})
}

func (s *server) apiReply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text   string `json:"text"`
		Status string `json:"status"`
		DM     bool   `json:"dm"`
	}
	var text string
	s.apiWrite(w, r, &in, func() (f []api.FieldError) {
		text, f = textField(in.Text)
		if in.Status == "" {
			in.Status = statusPending // waiting on the person, as the panel's default
		}
		if !validStatus[in.Status] {
			f = append(f, api.FieldError{Field: "status", Code: "one_of_active_pending_closed"})
		}
		return f
	}, func(ctx context.Context, c *fsConversation, sys int) (string, string, error) {
		// a member who answers holds it, if nobody did (as on the panel)
		if actorOf(r).Kind == "person" && c.Assignee == nil {
			if err := s.fs.update(ctx, c.ID, sys, "", sys, 0); err != nil {
				return "reply", "", err
			}
		}
		if err := s.fs.reply(ctx, c.ID, sys, text, in.Status); err != nil {
			return "reply", "", err
		}
		if in.DM {
			s.dmRequester(ctx, c, text)
		}
		return "reply", in.Status, nil
	})
}

func (s *server) apiStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Status string `json:"status"`
	}
	s.apiWrite(w, r, &in, func() []api.FieldError {
		if !validStatus[in.Status] {
			return []api.FieldError{{Field: "status", Code: "one_of_active_pending_closed"}}
		}
		return nil
	}, func(ctx context.Context, c *fsConversation, sys int) (string, string, error) {
		return "status", in.Status, s.fs.update(ctx, c.ID, sys, in.Status, -1, 0)
	})
}

// newTokens: the API tokens file, the same for the server and the token command.
func newTokens(dataDir string) *auth.Tokens {
	return &auth.Tokens{Path: filepath.Join(dataDir, "tokens.json"), Prefix: "ajuda"}
}

// webTokens: who makes personal tokens on /api-docs and with what. Only someone on the team
// list with a role; read always, conversations:write when they tick it (decision 0005: a
// personal token acts as its member, who writes on the panel anyway).
func (s *server) webTokens() *auth.WebTokens {
	return &auth.WebTokens{
		Tokens:     s.tokens,
		AllowWrite: true,
		Allow: func(r *http.Request, _ auth.User) bool {
			_, role := s.member(r)
			return role != ""
		},
		Choices: func(r *http.Request, _ auth.User) ([]auth.ScopeChoice, error) {
			t := translations[s.language(discardWriter{}, r)]
			return []auth.ScopeChoice{{Scope: scopeWrite, Label: t["api_choice_write"], Note: t["api_choice_write_note"]}}, nil
		},
	}
}

// handleAPIDocs is the API page (goweb apidocs, the same in every app), built from the
// embedded contract. GET shows; POST (behind CSRF) makes or revokes one of the person's tokens.
func (s *server) handleAPIDocs(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	p.Path = "/api-docs"
	t := p.T
	o := apidocs.Options{App: "ajuda", Kicker: t["kicker"], Lede: t["api_lede"], Warn: t["api_warn"],
		Rule: t["api_rule"], BaseURL: s.cfg.baseURL, Lang: p.Lang,
		Scopes: []apidocs.Def{{Name: auth.ScopeRead, What: t["api_scope_read"]}, {Name: scopeAllBoxes, What: t["api_scope_boxes"], Title: t["api_scope_boxes_title"]},
			{Name: scopeWrite, What: t["api_scope_write"], Title: t["api_scope_write_title"]}},
		Examples: []apidocs.Example{
			{Title: t["api_ex_list"], Code: "TOKEN=ajuda_…   # " + t["api_from_vault"] + "\nAPI=" + s.cfg.baseURL + "/api/v1\ncurl -s -H \"Authorization: Bearer $TOKEN\" \"$API/conversations?status=open\""},
			{Title: t["api_ex_reply"], Code: "curl -s -X POST -H \"Authorization: Bearer $TOKEN\" -H \"Content-Type: application/json\" \\\n  -d '{\"text\": \"" + t["api_ex_reply_text"] + "\", \"status\": \"pending\"}' $API/conversations/ID/replies"},
		}}
	ap, err := apidocs.New(w, r, s.auth, s.web, openapiDoc, o)
	if err != nil {
		log.Printf("api-docs: %v", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	p.APIPage = ap
	s.render(w, http.StatusOK, "apidocs_page.html", p)
}

// discardWriter lets language() run where there is no response to set its cookie on.
type discardWriter struct{}

func (discardWriter) Header() http.Header         { return http.Header{} }
func (discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (discardWriter) WriteHeader(int)             {}
