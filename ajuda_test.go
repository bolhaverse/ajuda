package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" // #nosec G505 -- the signature FreeScout uses
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
)

func itoa(n int) string { return strconv.Itoa(n) }

func (h *harness) submit(f url.Values) (int, string) {
	return h.do(h.client("", ""), "POST", "/", f)
}

func (h *harness) spoolFiles(folder string) []string {
	ents, _ := os.ReadDir(filepath.Join(h.s.cfg.dataDir, folder))
	var out []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out
}

// A valid request is kept, delivered to FreeScout in the general box, and its private part
// (IP, Mastodon) saved in ajuda's database; the spool file goes away.
func TestFormDeliversToFreeScout(t *testing.T) {
	h := newHarness(t)
	code, body := h.submit(h.validForm())
	if code != 200 {
		t.Fatalf("submit: %d", code)
	}
	id := idRe.FindString(body)
	if id == "" {
		t.Fatal("no request number on the page")
	}
	h.s.deliverPending(context.Background())
	if n := len(h.spoolFiles("pending")); n != 0 {
		t.Fatalf("%d files left in the spool", n)
	}
	conv, ok, err := h.s.store.convForForm(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("not saved: %v", err)
	}
	c := h.fs.get(itoa(conv))
	if c.MailboxID != mbGeneral || !strings.Contains(c.Subject, id) || c.Customer.Email != "ana@exemplo.test" {
		t.Fatalf("conversation %+v", c)
	}
	m, _ := h.s.store.request(context.Background(), conv)
	if m == nil || m.Mastodon != "@ana@exemplo.social" || m.IP == "" || m.Category != "account" {
		t.Fatalf("meta %+v", m)
	}
}

// With FreeScout down the person still gets their number; nothing is lost and nothing is
// created twice when it comes back.
func TestFormKeepsWhenFreeScoutDown(t *testing.T) {
	h := newHarness(t)
	h.fs.setDown(true)
	if code, _ := h.submit(h.validForm()); code != 200 {
		t.Fatalf("submit with FreeScout down: %d", code)
	}
	h.s.deliverPending(context.Background())
	if n := len(h.spoolFiles("pending")); n != 1 {
		t.Fatalf("spool has %d files, want 1", n)
	}
	h.fs.setDown(false)
	h.s.deliverPending(context.Background())
	h.s.deliverPending(context.Background())
	if n := len(h.spoolFiles("pending")); n != 0 || h.fs.creates != 1 {
		t.Fatalf("spool %d, creates %d", n, h.fs.creates)
	}
}

// A crash after FreeScout created the conversation but before ajuda saved it must not create
// a second one.
func TestNoDuplicateAfterPartialDelivery(t *testing.T) {
	h := newHarness(t)
	h.submit(h.validForm())
	name := h.spoolFiles("pending")[0]
	rec, _ := h.s.spool.read("pending", name)
	id, err := h.s.fs.createConversation(context.Background(), newConversation{MailboxID: mbGeneral, Subject: "x", Name: "Ana", Email: "ana@exemplo.test", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	rec.ConvID = id
	h.s.spool.write("pending", rec)
	h.s.deliverPending(context.Background())
	if h.fs.creates != 1 {
		t.Fatalf("created %d conversations", h.fs.creates)
	}
}

// Complaints about the team go to the council; about the council, to the founder only.
func TestComplaintRouting(t *testing.T) {
	h := newHarness(t)
	for about, want := range map[string]int{"team": mbCouncil, "council": mbFounder} {
		f := h.validForm()
		f.Set("category", "team")
		f.Set("about", about)
		h.s.perIP = newLimiter(100, time.Hour)
		code, body := h.submit(f)
		if code != 200 {
			t.Fatalf("%s: %d", about, code)
		}
		h.s.deliverPending(context.Background())
		conv, _, _ := h.s.store.convForForm(context.Background(), idRe.FindString(body))
		if c := h.fs.get(itoa(conv)); c == nil || c.MailboxID != want {
			t.Errorf("about %s: mailbox %+v, want %d", about, c, want)
		}
	}
	f := h.validForm()
	f.Set("category", "team")
	if code, _ := h.submit(f); code != 422 {
		t.Errorf("team complaint without 'about': %d", code)
	}
}

func TestValidationHoneypotAndRate(t *testing.T) {
	h := newHarness(t)
	for field, bad := range map[string]string{"email": "not-an-email", "mastodon": "@x", "category": "nope", "message": "", "name": "", "whatsapp": "12"} {
		f := h.validForm()
		f.Set(field, bad)
		if code, _ := h.submit(f); code != 422 {
			t.Errorf("%s=%q: %d", field, bad, code)
		}
	}
	f := h.validForm()
	f.Set("t", h.s.formToken(time.Now()))
	if code, body := h.submit(f); code != 422 || !strings.Contains(body, translations["pt"]["err_toofast"]) {
		t.Errorf("too fast: %d", code)
	}
	f = h.validForm()
	f.Set("website", "http://spam")
	if code, _ := h.submit(f); code != 200 || len(h.spoolFiles("pending")) != 0 {
		t.Error("honeypot must look fine and keep nothing")
	}
	for i := 0; i < 5; i++ {
		if code, _ := h.submit(h.validForm()); code != 200 {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	if code, _ := h.submit(h.validForm()); code != 429 {
		t.Errorf("6th request in an hour: %d", code)
	}
}

// Over the global budget requests are held, not delivered, until the council releases them.
func TestGlobalBudgetHolds(t *testing.T) {
	h := newHarness(t)
	h.s.global = newLimiter(1, time.Hour)
	h.s.perIP = newLimiter(100, time.Hour)
	h.submit(h.validForm())
	h.submit(h.validForm())
	if p, held := len(h.spoolFiles("pending")), len(h.spoolFiles("held")); p != 1 || held != 1 {
		t.Fatalf("pending %d held %d", p, held)
	}
	prot := h.client("ana", "Protetores")
	if code, _ := h.do(prot, "POST", "/equipe/retidos", url.Values{}); code != 403 {
		t.Errorf("Protetor released held requests: %d", code)
	}
	sab := h.client("bia", "Sábios")
	if code, _ := h.do(sab, "POST", "/equipe/retidos", url.Values{}); code != 303 {
		t.Errorf("Sábio release: %d", code)
	}
	if held := len(h.spoolFiles("held")); held != 0 {
		t.Errorf("%d still held", held)
	}
}

func TestPolicy(t *testing.T) {
	p := &policy{council: []string{"Sábios"}, founder: []string{"Fundador"}, mailboxes: map[box]int{boxGeneral: 1, boxCouncil: 2, boxFounder: 3}}
	for role, want := range map[string][3]bool{
		"Protetores": {true, false, false}, "Magos": {true, false, false},
		"Sábios": {true, true, false}, "Fundador": {true, true, true}, "": {false, false, false},
	} {
		for i, b := range boxes {
			if got := p.canSeeBox(role, b); got != want[i] {
				t.Errorf("%q sees %s = %v", role, b, got)
			}
		}
	}
	if p.canTakeOver("Protetores") || !p.canTakeOver("Sábios") || !p.canTakeOver("Fundador") {
		t.Error("take over is for the council and the founder")
	}
	if p.canSee("Fundador", 99) {
		t.Error("a mailbox ajuda does not manage is visible")
	}
}

// The panel answers 404 for a conversation in a box the member can't see, for reading and
// for every action, and never leaks it in the queue.
func TestPanelHidesRestrictedBoxes(t *testing.T) {
	h := newHarness(t)
	gen := h.fs.add(mbGeneral, "geral")
	cou := h.fs.add(mbCouncil, "sobre a moderação")
	fou := h.fs.add(mbFounder, "sobre o conselho")
	cases := []struct {
		acct, role string
		see        map[int]bool
	}{
		{"ana", "Protetores", map[int]bool{gen: true, cou: false, fou: false}},
		{"bia", "Sábios", map[int]bool{gen: true, cou: true, fou: false}},
		{"guto", "Fundador", map[int]bool{gen: true, cou: true, fou: true}},
	}
	for _, tc := range cases {
		c := h.client(tc.acct, tc.role)
		for id, see := range tc.see {
			code, _ := h.do(c, "GET", "/c/"+itoa(id), nil)
			if (code == 200) != see {
				t.Errorf("%s GET %d: %d", tc.role, id, code)
			}
			if !see {
				for _, a := range []string{"take", "release", "note", "reply", "status", "move"} {
					if code, _ := h.do(c, "POST", "/c/"+itoa(id)+"/"+a, url.Values{"text": {"x"}, "status": {"closed"}, "box": {"general"}}); code != 404 {
						t.Errorf("%s POST %s on %d: %d", tc.role, a, id, code)
					}
				}
			}
		}
		_, body := h.do(c, "GET", "/equipe?box=founder", nil)
		if strings.Contains(body, "sobre o conselho") != (tc.role == "Fundador") {
			t.Errorf("%s: founder box in the queue = %v", tc.role, strings.Contains(body, "sobre o conselho"))
		}
	}
}

// The panel shows the form's private part (IP) to the team, and e-mail HTML as plain text.
func TestConversationPage(t *testing.T) {
	h := newHarness(t)
	h.submit(h.validForm())
	h.s.deliverPending(context.Background())
	c := h.client("ana", "Protetores")
	code, body := h.do(c, "GET", "/c/1", nil)
	if code != 200 || !strings.Contains(body, "127.0.0.1") || !strings.Contains(body, "@ana@exemplo.social") {
		t.Fatalf("%d: IP or Mastodon missing", code)
	}
	id := h.fs.add(mbGeneral, "html")
	_, body = h.do(c, "GET", "/c/"+itoa(id), nil)
	if strings.Contains(body, "<script") || !strings.Contains(body, "Olá") {
		t.Error("e-mail HTML not reduced to text")
	}
}

// Anyone takes a free conversation; taking one someone else holds is for the council.
func TestTakeAndTakeOver(t *testing.T) {
	h := newHarness(t)
	id := itoa(h.fs.add(mbGeneral, "x"))
	ana := h.client("ana", "Protetores")
	if code, _ := h.do(ana, "POST", "/c/"+id+"/take", url.Values{}); code != 303 {
		t.Fatalf("take: %d", code)
	}
	if a := h.fs.get(id).Assignee; a == nil || a.ID != h.fsUserOf("ana") {
		t.Fatalf("assignee %+v", a)
	}
	// the FreeScout user was made an administrator with no notifications of its own
	var role, subs int
	h.db.QueryRow(`SELECT role FROM users WHERE id=$1`, h.fsUserOf("ana")).Scan(&role)
	h.db.QueryRow(`SELECT count(*) FROM subscriptions WHERE user_id=$1`, h.fsUserOf("ana")).Scan(&subs)
	if role != 2 || subs != 0 {
		t.Errorf("FreeScout user role %d, %d subscriptions", role, subs)
	}
	caio := h.client("caio", "Protetores")
	if code, _ := h.do(caio, "POST", "/c/"+id+"/take", url.Values{}); code != 403 {
		t.Errorf("Protetor took over: %d", code)
	}
	if code, _ := h.do(caio, "POST", "/c/"+id+"/release", url.Values{}); code != 403 {
		t.Errorf("Protetor released someone else's: %d", code)
	}
	bia := h.client("bia", "Sábios")
	if code, _ := h.do(bia, "POST", "/c/"+id+"/take", url.Values{}); code != 303 {
		t.Errorf("Sábio take over: %d", code)
	}
	if a := h.fs.get(id).Assignee; a == nil || a.ID != h.fsUserOf("bia") {
		t.Errorf("after take over: %+v", a)
	}
	rows, _ := h.s.store.auditFor(context.Background(), mustAtoi(id))
	if len(rows) != 2 || rows[1].Acct != "bia" || !strings.Contains(rows[1].Detail, "de ") {
		t.Errorf("audit %+v", rows)
	}
}

func mustAtoi(s string) int { n, _ := strconv.Atoi(s); return n }

// A reply goes in FreeScout in the member's name, sets the status, takes the conversation if
// free, and also goes by DM to the requester who gave a Mastodon handle, mentions defanged.
func TestReplyAndDM(t *testing.T) {
	h := newHarness(t)
	h.submit(h.validForm())
	h.s.deliverPending(context.Background())
	ana := h.client("ana", "Protetores")
	if code, _ := h.do(ana, "POST", "/c/1/reply", url.Values{"text": {"Oi! Confirme o e-mail. @all"}, "status": {"pending"}, "dm": {"1"}}); code != 303 {
		t.Fatalf("reply: %d", code)
	}
	c := h.fs.get("1")
	if c.Status != statusPending || c.Assignee == nil || c.Embedded.Threads[0].Type != "message" || c.Embedded.Threads[0].CreatedBy.ID != h.fsUserOf("ana") {
		t.Fatalf("conversation after reply %+v", c)
	}
	sent := h.masto.sent()
	if len(sent) != 1 || sent[0]["visibility"] != "direct" || !strings.HasPrefix(sent[0]["status"], "@ana@exemplo.social") {
		t.Fatalf("DM %+v", sent)
	}
	if strings.Contains(sent[0]["status"], "@all") {
		t.Error("mention not defanged in the DM")
	}
	// without the box ticked (the handle is unverified), the answer goes by e-mail only
	h.do(ana, "POST", "/c/1/reply", url.Values{"text": {"só e-mail"}, "status": {"pending"}})
	if n := len(h.masto.sent()); n != 1 {
		t.Errorf("DM sent without the box ticked (%d DMs)", n)
	}
	if code, _ := h.do(ana, "POST", "/c/1/reply", url.Values{"text": {"x"}, "status": {"spam"}}); code != 422 {
		t.Errorf("bad status: %d", code)
	}
}

func TestNoteStatusMove(t *testing.T) {
	h := newHarness(t)
	id := itoa(h.fs.add(mbGeneral, "x"))
	ana := h.client("ana", "Protetores")
	if code, _ := h.do(ana, "POST", "/c/"+id+"/note", url.Values{"text": {"interno"}}); code != 303 || h.fs.get(id).Embedded.Threads[0].Type != "note" {
		t.Errorf("note: %d", code)
	}
	if code, _ := h.do(ana, "POST", "/c/"+id+"/status", url.Values{"status": {"closed"}}); code != 303 || h.fs.get(id).Status != statusClosed {
		t.Errorf("status: %d", code)
	}
	// a Protetor can send a misfiled complaint up to the council, then no longer sees it
	if code, _ := h.do(ana, "POST", "/c/"+id+"/move", url.Values{"box": {"council"}}); code != 303 || h.fs.get(id).MailboxID != mbCouncil {
		t.Errorf("move: %d", code)
	}
	if code, _ := h.do(ana, "GET", "/c/"+id, nil); code != 404 {
		t.Errorf("after moving up: %d", code)
	}
}

func sign(key, body []byte) string {
	m := hmac.New(sha1.New, key)
	m.Write(body)
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// Webhooks need FreeScout's signature; a new conversation in the council box is told only to
// the council and the founder, and DMs respect each person's choice.
func TestHookSignatureAndAudience(t *testing.T) {
	h := newHarness(t)
	h.staff("ana", "Protetores", "")
	h.staff("bia", "Sábios", "")
	h.staff("guto", "Fundador", "")
	h.staff("duda", "Sábios", "")
	h.s.store.setDMOff(context.Background(), "duda", true)
	body, _ := json.Marshal(map[string]any{"id": 7, "number": 7, "subject": "sobre @ana", "mailboxId": mbCouncil})
	post := func(sig string) int {
		req, _ := http.NewRequest("POST", h.app.URL+"/hooks/freescout", strings.NewReader(string(body)))
		req.Header.Set("X-FreeScout-Event", "convo.created")
		req.Header.Set("X-FreeScout-Signature", sig)
		res, err := h.app.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := post(sign([]byte("wrong"), body)); code != 403 {
		t.Fatalf("bad signature: %d", code)
	}
	if code := post(""); code != 403 {
		t.Fatalf("no signature: %d", code)
	}
	if code := post(sign([]byte("whkey"), body)); code != 204 {
		t.Fatalf("good signature: %d", code)
	}
	if code := post(sign([]byte("whkey"), body)); code != 204 || len(h.s.events) != 1 {
		t.Fatalf("replayed body queued again: %d, %d events", code, len(h.s.events))
	}
	h.s.handleEvent(context.Background(), <-h.s.events)
	got := map[string]bool{}
	for _, s := range h.masto.sent() {
		got[strings.SplitN(strings.Fields(s["status"])[0], "@", 3)[1]] = true
		if strings.Contains(s["status"], "sobre @ana") {
			t.Error("subject mention not defanged")
		}
	}
	if !got["bia"] || !got["guto"] || got["ana"] || got["duda"] {
		t.Fatalf("DMs went to %v", got)
	}
}

// Autoclose: waiting on the requester for 14 days closes it, with a note; retention deletes
// closed conversations after a year, with ajuda's own data about them.
func TestAutocloseAndRetention(t *testing.T) {
	h := newHarness(t)
	old := itoa(h.fs.add(mbGeneral, "velho"))
	fresh := itoa(h.fs.add(mbGeneral, "novo"))
	gone := itoa(h.fs.add(mbFounder, "antigo"))
	h.fs.mu.Lock()
	h.fs.convs[mustAtoi(old)].Status, h.fs.convs[mustAtoi(old)].Waiting.LatestReplyFrom = statusPending, "user"
	h.fs.convs[mustAtoi(old)].UpdatedAt = time.Now().Add(-15 * 24 * time.Hour)
	h.fs.convs[mustAtoi(fresh)].Status, h.fs.convs[mustAtoi(fresh)].Waiting.LatestReplyFrom = statusPending, "user"
	h.fs.convs[mustAtoi(gone)].Status = statusClosed
	h.fs.convs[mustAtoi(gone)].UpdatedAt = time.Now().Add(-400 * 24 * time.Hour)
	h.fs.mu.Unlock()
	h.s.store.saveRequest(context.Background(), requestMeta{ConvID: mustAtoi(gone), FormID: "0101-AAAAAA", Box: boxFounder, Category: "team", CreatedAt: time.Now().Add(-400 * 24 * time.Hour)})
	if err := h.s.autoclose(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if h.fs.get(old).Status != statusClosed || h.fs.get(old).Embedded.Threads[0].Type != "note" {
		t.Error("15 days waiting was not closed with a note")
	}
	if h.fs.get(fresh).Status != statusPending {
		t.Error("fresh conversation closed")
	}
	h.fs.mu.Lock()
	h.fs.convs[mustAtoi(old)].UpdatedAt = time.Now()
	h.fs.mu.Unlock()
	if err := h.s.retention(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if h.fs.get(gone) != nil || h.fs.get(old) == nil {
		t.Error("retention removed the wrong conversations")
	}
	if m, _ := h.s.store.request(context.Background(), mustAtoi(gone)); m != nil {
		t.Error("ajuda kept the private part after retention")
	}
}

// The staff list comes from bolha.us by role id; e-mail and role name included.
func TestDirectorySync(t *testing.T) {
	h := newHarness(t)
	h.masto.team = []map[string]any{
		{"username": "ana", "email": "ana@bolha.test", "role": map[string]any{"id": "1", "name": "Protetores"}, "account": map[string]any{"display_name": "Ana"}},
		{"username": "zeca", "email": "z@bolha.test", "role": map[string]any{"id": "9", "name": "Figurinhas"}},
	}
	h.s.refreshStaff(context.Background())
	all, _ := h.s.store.allStaff(context.Background())
	if len(all) != 1 || all[0].Acct != "ana" || all[0].Email != "ana@bolha.test" || all[0].Role != "Protetores" {
		t.Fatalf("staff %+v", all)
	}
}

func TestHTMLToText(t *testing.T) {
	in := `<div>Olá&nbsp;<b>mundo</b><br>linha 2</div><style>x{}</style><script>alert(1)</script><p>fim &lt;3</p>`
	if got := htmlToText(in); got != "Olá mundo\nlinha 2\nfim <3" {
		t.Fatalf("%q", got)
	}
	if got := textToHTML("a <b>\nc"); got != "a &lt;b&gt;<br>\nc" {
		t.Fatalf("%q", got)
	}
}

// Regression tests for the security review of 2026-12-19.

// A Protetor can't strip someone else's hold by moving it, nor send a complaint down; the
// founder can.
func TestMoveRules(t *testing.T) {
	h := newHarness(t)
	gen := itoa(h.fs.add(mbGeneral, "x"))
	ana := h.client("ana", "Protetores")
	h.do(ana, "POST", "/c/"+gen+"/take", url.Values{})
	caio := h.client("caio", "Protetores")
	if code, _ := h.do(caio, "POST", "/c/"+gen+"/move", url.Values{"box": {"founder"}}); code != 403 {
		t.Errorf("Protetor moved someone else's: %d", code)
	}
	if a := h.fs.get(gen).Assignee; a == nil || h.fs.get(gen).MailboxID != mbGeneral {
		t.Error("the hold or the box changed")
	}
	cou := itoa(h.fs.add(mbCouncil, "sobre fulano"))
	bia := h.client("bia", "Sábios")
	if code, _ := h.do(bia, "POST", "/c/"+cou+"/move", url.Values{"box": {"general"}}); code != 403 {
		t.Errorf("council sent a complaint down: %d", code)
	}
	if code, _ := h.do(bia, "POST", "/c/"+cou+"/move", url.Values{"box": {"founder"}}); code != 303 {
		t.Errorf("council sent a complaint up: %d", code)
	}
	guto := h.client("guto", "Fundador")
	if code, _ := h.do(guto, "POST", "/c/"+cou+"/move", url.Values{"box": {"general"}}); code != 303 {
		t.Errorf("founder move down: %d", code)
	}
	// the move told the general box's people, never the channel
	e := <-h.s.events
	if !e.Moved {
		t.Error("a move must not reach Mattermost")
	}
}

// Someone demoted or removed on bolha.us loses access with the next team list, whatever
// their session says.
func TestDemotedLosesAccess(t *testing.T) {
	h := newHarness(t)
	cou := itoa(h.fs.add(mbCouncil, "sobre fulano"))
	bia := h.client("bia", "Sábios")
	if code, _ := h.do(bia, "GET", "/c/"+cou, nil); code != 200 {
		t.Fatalf("Sábia: %d", code)
	}
	h.staff("bia", "Protetores", "")
	if code, _ := h.do(bia, "GET", "/c/"+cou, nil); code != 404 {
		t.Errorf("demoted still sees the council box: %d", code)
	}
	h.db.Exec(`UPDATE staff SET active=false WHERE acct='bia'`)
	gen := itoa(h.fs.add(mbGeneral, "assunto geral"))
	for _, path := range []string{"/c/" + gen, "/equipe", "/equipe?f=closed", "/equipe/preferencias"} {
		code, body := h.do(bia, "GET", path, nil)
		if code != 403 || strings.Contains(body, "assunto geral") {
			t.Errorf("removed member, %s: %d", path, code)
		}
	}
	if code, _ := h.do(bia, "POST", "/c/"+gen+"/take", url.Values{}); code != 403 {
		t.Errorf("removed member took: %d", code)
	}
}

// The takeover notice goes only to a previous holder who still sees the box.
func TestTakeoverNoticeRespectsBox(t *testing.T) {
	h := newHarness(t)
	cou := itoa(h.fs.add(mbCouncil, "sobre fulano"))
	bia := h.client("bia", "Sábios")
	h.do(bia, "POST", "/c/"+cou+"/take", url.Values{})
	h.staff("bia", "Protetores", "")
	guto := h.client("guto", "Fundador")
	h.do(guto, "POST", "/c/"+cou+"/take", url.Values{})
	time.Sleep(100 * time.Millisecond)
	for _, s := range h.masto.sent() {
		if strings.HasPrefix(s["status"], "@bia") {
			t.Fatalf("demoted holder told: %q", s["status"])
		}
	}
}

func TestFormTokenUsedOnce(t *testing.T) {
	h := newHarness(t)
	f := h.validForm()
	if code, _ := h.submit(f); code != 200 {
		t.Fatalf("first: %d", code)
	}
	if code, _ := h.submit(f); code != 422 {
		t.Errorf("same token again: %d", code)
	}
	// a request refused by the per-IP limit spends nothing, and a full map never refuses all
	h.s.perIP = newLimiter(0, time.Hour)
	g := h.validForm()
	h.submit(g)
	if _, used := h.s.usedTok[g.Get("t")]; used {
		t.Error("token spent by a refused request")
	}
	h.s.usedTok = map[string]time.Time{}
	for i := 0; i < maxKeys; i++ {
		h.s.usedTok[itoa(i)] = time.Now()
	}
	if !h.s.spendToken("fresh", time.Now()) {
		t.Error("a full token map refused a new token")
	}
}

func TestConversationWithoutCustomer(t *testing.T) {
	h := newHarness(t)
	id := h.fs.add(mbGeneral, "sem cliente")
	h.fs.mu.Lock()
	h.fs.convs[id].Customer = nil
	h.fs.mu.Unlock()
	if code, _ := h.do(h.client("ana", "Protetores"), "GET", "/c/"+itoa(id), nil); code != 200 {
		t.Errorf("no customer: %d", code)
	}
}

func TestDiscardHeld(t *testing.T) {
	h := newHarness(t)
	h.s.global = newLimiter(0, time.Hour)
	h.submit(h.validForm())
	if len(h.spoolFiles("held")) != 1 {
		t.Fatal("not held")
	}
	if code, _ := h.do(h.client("bia", "Sábios"), "POST", "/equipe/retidos", url.Values{"do": {"discard"}}); code != 303 {
		t.Fatalf("discard: %d", code)
	}
	if len(h.spoolFiles("held"))+len(h.spoolFiles("pending")) != 0 {
		t.Error("held requests not discarded")
	}
}

// A request FreeScout refuses for good doesn't block the ones after it.
func TestRefusedRequestDoesNotBlock(t *testing.T) {
	h := newHarness(t)
	h.s.perIP = newLimiter(100, time.Hour)
	bad := h.validForm()
	h.submit(bad)
	h.submit(h.validForm())
	names := h.spoolFiles("pending")
	rec, _ := h.s.spool.read("pending", names[0])
	h.fs.refuse = rec.Req.ID // FreeScout answers 422 for this one
	h.s.deliverPending(context.Background())
	if h.fs.creates != 1 {
		t.Errorf("created %d, want the second request delivered", h.fs.creates)
	}
}

// FreeScout names the reply event convo.customer.reply.created (module API & Webhooks).
func TestHookCustomerReplyEvent(t *testing.T) {
	h := newHarness(t)
	body, _ := json.Marshal(map[string]any{"id": 9, "number": 9, "subject": "x", "mailboxId": mbGeneral})
	req, _ := http.NewRequest("POST", h.app.URL+"/hooks/freescout", strings.NewReader(string(body)))
	req.Header.Set("X-FreeScout-Event", "convo.customer.reply.created")
	req.Header.Set("X-FreeScout-Signature", sign([]byte("whkey"), body))
	res, err := h.app.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 204 || len(h.s.events) != 1 {
		t.Fatalf("reply event: %d, %d queued", res.StatusCode, len(h.s.events))
	}
	if e := <-h.s.events; e.Event != "convo.customer.reply.created" {
		t.Fatalf("event %q", e.Event)
	}
}

// The queue counts the box's open requests in the cards, filters by them, flags the ones about
// to close by themselves and shows the category and account the form recorded.
func TestQueueCardsAndFilters(t *testing.T) {
	h := newHarness(t)
	c := h.client("guto", "Fundador")
	h.do(c, "GET", "/equipe", nil) // creates guto's FreeScout user
	me := h.fsUserOf("guto")
	free := h.fs.add(mbGeneral, "ninguém pegou")
	mine := h.fs.add(mbGeneral, "está comigo")
	old := h.fs.add(mbGeneral, "esperando há 12 dias")
	h.fs.mu.Lock()
	h.fs.convs[mine].Assignee = &fsPerson{ID: me, Type: "user", FirstName: "guto"}
	h.fs.convs[old].Status = statusPending
	h.fs.convs[old].Assignee = &fsPerson{ID: me + 100, Type: "user", FirstName: "outra"}
	h.fs.convs[old].UpdatedAt = time.Now().Add(-12 * 24 * time.Hour)
	h.fs.mu.Unlock()
	if err := h.s.store.saveRequest(context.Background(), requestMeta{ConvID: free, FormID: "f-1", Box: boxGeneral,
		Category: "account", Mastodon: "@ana", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, body := h.do(c, "GET", "/equipe", nil)
	for _, want := range []string{`<span class="n">3</span>`, `<span class="n hi">1</span>`, "Minha conta", "@ana · não verificado", "Fecha em breve", "FreeScout"} {
		if !strings.Contains(body, want) {
			t.Errorf("queue lacks %q", want)
		}
	}
	for f, want := range map[string][]string{"mine": {"está comigo"}, "free": {"ninguém pegou"}, "closing": {"esperando há 12 dias"}} {
		_, body := h.do(c, "GET", "/equipe?f="+f, nil)
		for _, s := range []string{"ninguém pegou", "está comigo", "esperando há 12 dias"} {
			if strings.Contains(body, ">"+s+"<") != contains(want, s) {
				t.Errorf("f=%s: %q shown = %v", f, s, !contains(want, s))
			}
		}
	}
}

// An e-mail reply loses the quoted earlier messages: the panel shows them already.
func TestWithoutQuote(t *testing.T) {
	cases := map[string]string{
		"Resolvido!\n\nOn 19 Dec 2026 at 17:41 -0400, ajuda <ajuda-teste@bolha.us>, wrote:\n> Blz": "Resolvido!",
		"Obrigado\nEm sex., 19 de dez. de 2026 às 17:41, ajuda escreveu:\n> oi":                    "Obrigado",
		"On Monday I tried again and it wrote: nothing":                                            "On Monday I tried again and it wrote: nothing",
		"On 19 Dec 2026, x wrote:\n> only a quote":                                                 "On 19 Dec 2026, x wrote:\n> only a quote",
	}
	for in, want := range cases {
		if got := withoutQuote(in); got != want {
			t.Errorf("withoutQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// The conversation page shows what is known about the requester from outside, while it is
// open, and nothing of it once it is closed.
func TestConversationLookups(t *testing.T) {
	h := newHarness(t)
	var asks atomic.Int64
	ipt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		switch r.URL.Path {
		case "/api/v1/177.38.10.9":
			fmt.Fprint(w, `{"ip":"177.38.10.9","city":"Campo Grande","region":"MS","country":"BR","asn":{"asn":"AS28573","name":"<b>Claro</b>"}}`)
		case "/api/v1/domain/exemplo.test":
			fmt.Fprint(w, `{"domain":"exemplo.test","registrable":"exemplo.test","state":"registered","created":"2026-12-10","age_days":9,"registrar":"Registrar X"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ipt.Close()
	cfg := lookup.Config{IPInfo: ipt.URL, Domains: []string{lookup.IPTools}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	h.s.lookup = lookup.New(cfg, ipt.Client(), "ajuda/test")
	c := h.client("guto", "Fundador")
	id := h.fs.add(mbGeneral, "não consigo entrar")
	if err := h.s.store.saveRequest(context.Background(), requestMeta{ConvID: id, FormID: "f-9", Box: boxGeneral,
		Category: "account", IP: "177.38.10.9", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, body := h.do(c, "GET", "/c/"+itoa(id), nil)
	for _, want := range []string{"Quem pediu", `class="card lk lk-origin"`, "Campo Grande, MS, BR", "&lt;b&gt;Claro&lt;/b&gt;",
		`class="card lk lk-domain"`, "2026-12-10 · 9 dias de registro", "Registrar X", "✓ 127.0.0.1",
		`class="lk-verdict v-warn">registrado há 9 dias`, `class="lk-verdict v-info">Campo Grande, MS, BR`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	h.fs.mu.Lock()
	h.fs.convs[id].Status = statusClosed
	h.fs.mu.Unlock()
	n := asks.Load()
	if _, body = h.do(c, "GET", "/c/"+itoa(id), nil); strings.Contains(body, "lk-origin") || asks.Load() != n {
		t.Error("a closed conversation asks nothing outside")
	}
}

// Housekeeping runs in one instance at a time: while another holds the lock (a second replica,
// or the old container in a deploy), this one skips the round instead of adding a second
// autoclose note; once the lock is free it runs, and a lock left by a dead process goes with
// its connection.
func TestHousekeepingRunsOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	old := itoa(h.fs.add(mbGeneral, "velho"))
	h.fs.mu.Lock()
	h.fs.convs[mustAtoi(old)].Status, h.fs.convs[mustAtoi(old)].Waiting.LatestReplyFrom = statusPending, "user"
	h.fs.convs[mustAtoi(old)].UpdatedAt = time.Now().Add(-15 * 24 * time.Hour)
	h.fs.mu.Unlock()
	release, ok, err := h.s.store.tryLock(ctx, housekeepingLock)
	if err != nil || !ok {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if _, again, err := h.s.store.tryLock(ctx, housekeepingLock); err != nil || again {
		t.Fatalf("the lock was taken twice: %v %v", again, err)
	}
	h.s.housekeeping(ctx)
	if h.fs.get(old).Status != statusPending {
		t.Fatal("housekeeping ran while another instance held the lock")
	}
	release()
	h.s.housekeeping(ctx)
	h.s.housekeeping(ctx) // a later round finds nothing more to do
	c := h.fs.get(old)
	notes := 0
	for _, th := range c.Embedded.Threads {
		if th.Type == "note" {
			notes++
		}
	}
	if c.Status != statusClosed || notes != 1 {
		t.Errorf("after the lock: status %s, %d notes", c.Status, notes)
	}
	// the lock was given back: it can be taken again
	if r, ok, err := h.s.store.tryLock(ctx, housekeepingLock); err != nil || !ok {
		t.Errorf("lock not released: %v %v", ok, err)
	} else {
		r()
	}
}
