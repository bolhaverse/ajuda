package main

// Test harness: the real server and routes, with a fake FreeScout (in memory), a fake Mastodon
// (sign-in, admin accounts, statuses) and a real PostgreSQL test database (AJUDA_TEST_DB, whose
// name must end in _test). CI runs a postgres service (.gitlab-ci.yml); locally:
//   docker run -d --name ajuda-testdb -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=ajuda_test \
//     -p 127.0.0.1:55432:5432 postgres:17-alpine
//   AJUDA_TEST_DB=postgres://postgres@127.0.0.1:55432/ajuda_test?sslmode=disable go test ./...

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

const (
	mbGeneral = 1
	mbCouncil = 2
	mbFounder = 3
)

// ---- fake FreeScout -----------------------------------------------------------

type fakeFS struct {
	mu       sync.Mutex
	down     bool
	nextID   int
	convs    map[int]*fsConversation
	users    map[int]*fsUser
	db       *sql.DB // users/subscriptions tables, like FreeScout's own
	creates  int
	imported int
	refuse   string // a request id (in the subject) answered 422
}

func newFakeFS(t *testing.T, db *sql.DB) (*fakeFS, *httptest.Server) {
	f := &fakeFS{nextID: 1, convs: map[int]*fsConversation{}, users: map[int]*fsUser{}, db: db}
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, r *http.Request) bool {
		f.mu.Lock()
		down := f.down
		f.mu.Unlock()
		if r.Header.Get("X-FreeScout-API-Key") != "fskey" {
			http.Error(w, `{"message":"Not Authorized"}`, 401)
			return false
		}
		if down {
			http.Error(w, "down", 503)
			return false
		}
		return true
	}
	mux.HandleFunc("POST /api/conversations", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		var in struct {
			MailboxID int       `json:"mailboxId"`
			Subject   string    `json:"subject"`
			Status    string    `json:"status"`
			Imported  bool      `json:"imported"`
			CreatedAt time.Time `json:"createdAt"`
			Customer  struct {
				Email     string `json:"email"`
				FirstName string `json:"firstName"`
				LastName  string `json:"lastName"`
			} `json:"customer"`
			Threads []struct {
				Text string `json:"text"`
			} `json:"threads"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		if f.refuse != "" && strings.Contains(in.Subject, f.refuse) {
			f.mu.Unlock()
			http.Error(w, `{"message":"invalid"}`, 422)
			return
		}
		id := f.nextID
		f.nextID++
		f.creates++
		if in.Status == "" {
			in.Status = statusActive
		}
		if in.CreatedAt.IsZero() {
			in.CreatedAt = time.Now()
		}
		f.imported += map[bool]int{true: 1}[in.Imported]
		c := &fsConversation{ID: id, Number: id, Status: in.Status, State: "published", Subject: in.Subject,
			MailboxID: in.MailboxID, CreatedAt: in.CreatedAt, UpdatedAt: time.Now(),
			Customer: &fsPerson{ID: 1, Type: "customer", FirstName: in.Customer.FirstName, LastName: in.Customer.LastName, Email: in.Customer.Email}}
		c.Waiting.LatestReplyFrom = "customer"
		for _, th := range in.Threads {
			c.Embedded.Threads = append(c.Embedded.Threads, fsThread{ID: 100 + id, Type: "customer", Body: th.Text, CreatedAt: time.Now(), CreatedBy: c.Customer})
		}
		f.convs[id] = c
		f.mu.Unlock()
		w.Header().Set("Resource-ID", strconv.Itoa(id))
		w.WriteHeader(201)
	})
	mux.HandleFunc("GET /api/conversations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		c := f.get(r.PathValue("id"))
		if c == nil {
			http.Error(w, "nf", 404)
			return
		}
		json.NewEncoder(w).Encode(c)
	})
	mux.HandleFunc("GET /api/conversations", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		q := r.URL.Query()
		mb, _ := strconv.Atoi(q.Get("mailboxId"))
		st := strings.Split(q.Get("status"), ",")
		as, _ := strconv.Atoi(q.Get("assignedTo"))
		f.mu.Lock()
		var list []fsConversation
		for _, c := range f.convs {
			if mb > 0 && c.MailboxID != mb {
				continue
			}
			if q.Get("status") != "" && !contains(st, c.Status) {
				continue
			}
			if as > 0 && (c.Assignee == nil || c.Assignee.ID != as) {
				continue
			}
			cc := *c
			cc.Embedded.Threads = nil
			list = append(list, cc)
		}
		f.mu.Unlock()
		out := map[string]any{"_embedded": map[string]any{"conversations": list}, "page": fsPage{Size: len(list), TotalElements: len(list), TotalPages: 1, Number: 1}}
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("PUT /api/conversations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		id, _ := strconv.Atoi(r.PathValue("id"))
		c := f.convs[id]
		if c == nil {
			http.Error(w, "nf", 404)
			return
		}
		if in["byUser"] == nil {
			http.Error(w, "byUser", 400)
			return
		}
		if v, ok := in["status"].(string); ok {
			c.Status = v
		}
		if v, ok := in["assignTo"].(float64); ok {
			if v == 0 {
				c.Assignee = nil
			} else if u := f.users[int(v)]; u != nil {
				c.Assignee = &fsPerson{ID: u.ID, Type: "user", FirstName: u.FirstName, LastName: u.LastName}
			}
		}
		if v, ok := in["mailboxId"].(float64); ok {
			c.MailboxID = int(v)
		}
		c.UpdatedAt = time.Now()
		w.WriteHeader(204)
	})
	mux.HandleFunc("DELETE /api/conversations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		id, _ := strconv.Atoi(r.PathValue("id"))
		f.mu.Lock()
		delete(f.convs, id)
		f.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /api/conversations/{id}/threads", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		var in struct {
			Type   string `json:"type"`
			Text   string `json:"text"`
			User   int    `json:"user"`
			Status string `json:"status"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		id, _ := strconv.Atoi(r.PathValue("id"))
		c := f.convs[id]
		if c == nil {
			http.Error(w, "nf", 404)
			return
		}
		u := f.users[in.User]
		if u == nil {
			http.Error(w, "user", 400)
			return
		}
		th := fsThread{ID: 1000 + len(c.Embedded.Threads), Type: in.Type, Body: in.Text, CreatedAt: time.Now(),
			CreatedBy: &fsPerson{ID: u.ID, Type: "user", FirstName: u.FirstName, LastName: u.LastName}}
		c.Embedded.Threads = append([]fsThread{th}, c.Embedded.Threads...)
		if in.Status != "" {
			c.Status = in.Status
		}
		if in.Type == "message" {
			c.Waiting.LatestReplyFrom = "user"
		}
		c.UpdatedAt = time.Now()
		w.WriteHeader(201)
	})
	mux.HandleFunc("GET /api/users", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		email := r.URL.Query().Get("email")
		f.mu.Lock()
		var list []fsUser
		for _, u := range f.users {
			if email == "" || strings.EqualFold(u.Email, email) {
				list = append(list, *u)
			}
		}
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"_embedded": map[string]any{"users": list}})
	})
	mux.HandleFunc("POST /api/users", func(w http.ResponseWriter, r *http.Request) {
		if !ok(w, r) {
			return
		}
		var in fsUser
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		id := 10 + len(f.users)
		in.ID, in.Role = id, "user"
		f.users[id] = &in
		f.mu.Unlock()
		// like FreeScout: a user starts with role 1 and the default subscriptions
		f.db.Exec(`INSERT INTO users (id, role) VALUES ($1, 1)`, id)
		f.db.Exec(`INSERT INTO subscriptions (user_id) VALUES ($1), ($1)`, id)
		http.Error(w, "null as array offset", 500) // what FreeScout on PHP 8.5 answers
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return f, ts
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (f *fakeFS) get(id string) *fsConversation {
	n, _ := strconv.Atoi(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.convs[n]
	if c == nil {
		return nil
	}
	cc := *c
	return &cc
}

func (f *fakeFS) setDown(v bool) { f.mu.Lock(); f.down = v; f.mu.Unlock() }

// add puts a conversation in a mailbox directly (as if it came by e-mail).
func (f *fakeFS) add(mailbox int, subject string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.nextID
	f.nextID++
	f.convs[id] = &fsConversation{ID: id, Number: id, Status: statusActive, State: "published", Subject: subject,
		MailboxID: mailbox, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Customer: &fsPerson{ID: 2, Type: "customer", FirstName: "Pessoa", Email: "pessoa@exemplo.test"},
		Embedded: struct {
			Threads []fsThread `json:"threads"`
		}{Threads: []fsThread{{ID: 500 + id, Type: "customer", Body: "<p>Olá</p><script>alert(1)</script>", CreatedAt: time.Now()}}}}
	return id
}

// ---- fake Mastodon -----------------------------------------------------------

type fakeMasto struct {
	mu       sync.Mutex
	acct     string // who signs in next
	role     string
	team     []map[string]any
	statuses []map[string]string
}

func newFakeMasto(t *testing.T) (*fakeMasto, *httptest.Server) {
	m := &fakeMasto{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=c1&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"access_token":"tok"}`)
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("GET /api/v1/accounts/verify_credentials", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"acct": m.acct, "role": map[string]string{"name": m.role}})
	})
	mux.HandleFunc("GET /api/v2/admin/accounts", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lookup" {
			http.Error(w, "no", 401)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		json.NewEncoder(w).Encode(m.team)
	})
	mux.HandleFunc("POST /api/v1/statuses", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dm" {
			http.Error(w, "no", 401)
			return
		}
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		m.mu.Lock()
		m.statuses = append(m.statuses, in)
		m.mu.Unlock()
		io.WriteString(w, `{"id":"1"}`)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return m, ts
}

func (m *fakeMasto) as(acct, role string) { m.mu.Lock(); m.acct, m.role = acct, role; m.mu.Unlock() }

func (m *fakeMasto) sent() []map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]string(nil), m.statuses...)
}

// ---- the app -------------------------------------------------------------------

type harness struct {
	t     *testing.T
	s     *server
	app   *httptest.Server
	fs    *fakeFS
	masto *fakeMasto
	db    *sql.DB
}

func testDB(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("AJUDA_TEST_DB")
	if dsn == "" {
		t.Fatal("AJUDA_TEST_DB is not set (see harness_test.go)")
	}
	pc, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasSuffix(pc.Database, "_test") {
		t.Fatalf("AJUDA_TEST_DB must name a database ending in _test")
	}
	db := stdlib.OpenDB(*pc)
	defer db.Close()
	for _, q := range []string{
		`DROP SCHEMA public CASCADE`, `CREATE SCHEMA public`,
		`CREATE TABLE users (id integer PRIMARY KEY, role integer NOT NULL)`,
		`CREATE TABLE subscriptions (user_id integer NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return dsn
}

func newHarness(t *testing.T) *harness { t.Helper(); return newHarnessWith(t, nil) }

// newHarnessWith lets a test change the config (e.g. a second sign-in provider) before the
// server starts.
func newHarnessWith(t *testing.T, change func(*config)) *harness {
	t.Helper()
	dsn := testDB(t)
	st, err := openStore(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.db.Close() })
	fs, fsts := newFakeFS(t, st.db)
	masto, mts := newFakeMasto(t)
	mux := http.NewServeMux()
	app := httptest.NewUnstartedServer(mux)
	app.StartTLS()
	t.Cleanup(app.Close)
	roles, _ := auth.ParseRoles("Fundador=admin,Sábios=admin,Magos=editor,Protetores=editor")
	// not t.TempDir: goweb records a token's last use in the background, and that write may land
	// after the test; removal retries instead of failing the test
	dataDir, err := os.MkdirTemp("", "ajuda-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(dataDir) != nil; i++ {
			time.Sleep(20 * time.Millisecond)
		}
	})
	cfg := config{
		listen: ":0", lang: "pt", family: "bolha", enHosts: []string{"help.bolha.us"},
		dataDir: dataDir, baseURL: app.URL, formKey: []byte("form-key-for-tests-0123456789abcdef"),
		dbURL: dsn, fsURL: fsts.URL, fsKey: "fskey", fsDB: dsn, webhookKey: []byte("whkey"),
		mailboxes: map[box]int{boxGeneral: mbGeneral, boxCouncil: mbCouncil, boxFounder: mbFounder},
		council:   []string{"Sábios"}, founder: []string{"Fundador"},
		instance: mts.URL, staffRoleIDs: []int{1, 5, 3}, lookupToken: "lookup", dmToken: "dm",
		autocloseDays: 14, retentionDays: 365,
		auth: auth.Config{App: "ajuda", BaseURL: app.URL, Secret: []byte("secret-for-tests-0123456789abcdefghij"),
			Roles: roles, Provider: &auth.Mastodon{Instance: mts.URL, ClientID: "id", ClientSecret: "sec"},
			SessionsFile: filepath.Join(dataDir, "sessions.json")}, // what FromEnv sets in production
	}
	if change != nil {
		change(&cfg)
	}
	tmpl, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(cfg, tmpl, st)
	if err != nil {
		t.Fatal(err)
	}
	s.setStaffSynced(time.Now()) // the jobs loop doesn't run here: the list counts as fresh
	s.dir.client = http.DefaultClient
	s.dm.client = http.DefaultClient
	mux.Handle("/", s.routes())
	return &harness{t: t, s: s, app: app, fs: fs, masto: masto, db: st.db}
}

// client signs in as acct with a bolha.us role and returns a browser with its cookies.
func (h *harness) client(acct, role string) *http.Client {
	h.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := h.app.Client()
	c.Jar = jar
	if acct == "" {
		return c
	}
	h.staff(acct, role, "")
	h.masto.as(acct, role)
	res, err := c.Get(h.app.URL + "/login?next=/equipe")
	if err != nil {
		h.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 && res.StatusCode != 502 { // 502: the queue may fail later in a test on purpose
		h.t.Fatalf("sign-in as %s: %d", acct, res.StatusCode)
	}
	return c
}

func (h *harness) do(c *http.Client, method, path string, form url.Values) (int, string) {
	h.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, h.app.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := nc.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// validForm is a form a person would send, with a token old enough.
func (h *harness) validForm() url.Values {
	return url.Values{
		"t": {h.s.formToken(time.Now().Add(-10 * time.Second))}, "category": {"account"},
		"message": {"Não consigo entrar @everyone"}, "name": {"Ana Souza"}, "email": {"ana@exemplo.test"},
		"mastodon": {"ana@exemplo.social"},
	}
}

var idRe = regexp.MustCompile(`[0-9]{4}-[0-9A-F]{6}`)

func (h *harness) staff(acct, role, email string) {
	h.t.Helper()
	if _, err := h.db.Exec(`INSERT INTO staff (acct, name, role, email) VALUES ($1,$2,$3,$4)
	  ON CONFLICT (acct) DO UPDATE SET role=EXCLUDED.role, email=EXCLUDED.email, active=true`, acct, acct, role, email); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) fsUserOf(acct string) int {
	var id sql.NullInt64
	h.db.QueryRow(`SELECT fs_user_id FROM staff WHERE acct=$1`, acct).Scan(&id)
	return int(id.Int64)
}

var _ = fmt.Sprintf
