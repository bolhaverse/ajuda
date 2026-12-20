package main

// The JSON API (goweb docs/api-standard.md): /api/v1, the contract at /api/v1/openapi.json,
// tokens only (no sign-in, no session: "ajuda token add <name>" on the command line, kept
// hashed in AJUDA_DATA_DIR/tokens.json). The panel and the API share FreeScout and ajuda's
// table; the API acts in FreeScout as the system user and every change it makes goes to the
// audit log as "token:<name>".
//
// Scopes:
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
	"time"

	"gitlab.gutocarvalho.net/open/gcn/goweb/api"
	"gitlab.gutocarvalho.net/open/gcn/goweb/auth"
)

//go:embed openapi.yaml
var openapiDoc []byte

const (
	scopeAllBoxes = "boxes:all"
	scopeWrite    = "conversations:write"
)

func (s *server) apiRoutes(mux *http.ServeMux) (*api.Router, error) {
	event := func(_ *http.Request, e auth.Event) {
		log.Printf("api %s %s %s", e.Kind, e.Account, e.Detail)
	}
	read := func(h http.HandlerFunc) http.Handler { return auth.RequireBearer(s.tokens, event, h) }
	write := func(h http.HandlerFunc) http.Handler { return s.auth.RequireScope(s.tokens, scopeWrite, h) }
	// unknown paths under /api/ answer JSON, behind the token as well: probing needs one
	r := api.NewRouter(mux, func(h http.Handler) http.Handler { return auth.RequireBearer(s.tokens, event, h) })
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

// apiBoxes: the boxes a token may see.
func (s *server) apiBoxes(tok auth.Token) []box {
	if s.tokens.Has(tok, scopeAllBoxes) {
		return boxes
	}
	return []box{boxGeneral}
}

func (s *server) apiCanSee(tok auth.Token, b box) bool {
	for _, x := range s.apiBoxes(tok) {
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
	Token   string   `json:"token"`
	ID      string   `json:"id"`
	Scopes  []string `json:"scopes"`
	Boxes   []box    `json:"boxes"`
	Expires *string  `json:"expires"`
}

func (s *server) apiMe(w http.ResponseWriter, r *http.Request) {
	tok, _ := auth.TokenFrom(r)
	var scopes []string
	for _, sc := range []string{auth.ScopeRead, scopeAllBoxes, scopeWrite} {
		if s.tokens.Has(tok, sc) {
			scopes = append(scopes, sc)
		}
	}
	api.JSON(w, http.StatusOK, apiMeOut{Version: version, Token: tok.Name, ID: tok.ID, Scopes: scopes,
		Boxes: s.apiBoxes(tok), Expires: api.Time(tok.Expires)})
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
	tok, _ := auth.TokenFrom(r)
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
	if !s.apiCanSee(tok, b) {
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
	tok, _ := auth.TokenFrom(r)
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
	if !ok || !s.apiCanSee(tok, b) || c.State == "deleted" {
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
			out.Audit = append(out.Audit, apiAudit{At: api.Time(a.At), Acct: a.Acct, Action: a.Action, Detail: a.Detail})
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

// apiWrite reads the JSON body, loads the conversation and runs one change as the system user,
// recorded as the token.
func (s *server) apiWrite(w http.ResponseWriter, r *http.Request, body any, check func() []api.FieldError,
	do func(ctx context.Context, c *fsConversation, sys int) (action, detail string, err error)) {
	tok, _ := auth.TokenFrom(r)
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
	sys, err := s.ensureFSUser(ctx, systemAcct, "ajuda.bolha.us")
	if err != nil {
		log.Printf("api: system user: %v", err)
		api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "FreeScout did not answer")
		return
	}
	action, detail, err := do(ctx, c, sys)
	if err != nil {
		log.Printf("api: %s on %d by token:%s: %v", action, c.ID, tok.Name, err)
		api.Error(w, http.StatusServiceUnavailable, api.CodeUnavailable, "FreeScout did not answer")
		return
	}
	if err := s.store.audit(ctx, "token:"+tok.Name, c.ID, action, detail); err != nil {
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
