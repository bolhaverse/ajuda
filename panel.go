package main

// The team's panel. Every route here needs a signed-in team member (goweb auth, Mastodon
// sign-in on bolha.us, roles from AJUDA_ROLES); every route with a conversation id checks the
// conversation's box against the member's role (policy.go) before anything else, and a
// conversation in a box they can't see answers 404, as if it did not exist.

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
)

// queueItem is one line of the queue.
type queueItem struct {
	ID       int
	Number   int
	Subject  string
	Status   string
	Box      box
	Customer string
	Email    string
	Category string // from the form; empty when it came by e-mail
	Mastodon string // as typed in the form, never verified
	Assignee string
	Mine     bool
	Updated  time.Time
	Waiting  bool // the last word is the requester's
	Closing  bool // waiting on the requester and closes by itself within closingSoon
}

// queueStats are the cards above the queue: the open conversations of the box.
type queueStats struct {
	Open, Mine, Free, Closing int
}

// closingSoon is how early the queue warns that a conversation will close by itself.
const closingSoon = 3 * 24 * time.Hour

// member is the signed-in person and the role they act with: the role in the session (from
// sign-in), capped by the current team list from bolha.us (refreshed every 30 min), so someone
// removed or demoted loses access then, not when the session expires. Not on the list: no role.
func (s *server) member(r *http.Request) (*auth.User, string) {
	u, ok := s.auth.User(r)
	if !ok {
		return nil, ""
	}
	if u.Source != teamSource { // the team list names bolha.us accounts: another provider's "bia" is not her
		return &u, ""
	}
	role := s.policy.role(&u)
	row, err := s.store.staff(r.Context(), u.ID)
	if err == nil && row == nil && s.staffMiss.allow("*") {
		s.refreshStaff(r.Context()) // just added on bolha.us: look again, once a minute at most
		row, err = s.store.staff(r.Context(), u.ID)
	}
	listed := s.teamRole(row) // active, with a role AJUDA_ROLES lets in
	if err != nil || listed == "" {
		return &u, ""
	}
	if s.policy.roleRank(listed) < s.policy.roleRank(role) {
		role = listed
	}
	return &u, role
}

func (s *server) handleQueue(w http.ResponseWriter, r *http.Request) {
	u, role := s.member(r)
	p := s.newPage(w, r)
	p.Boxes = s.policy.visibleBoxes(role)
	q := r.URL.Query()
	p.Box = box(q.Get("box"))
	if !s.policy.canSeeBox(role, p.Box) || s.policy.mailboxes[p.Box] == 0 {
		if len(p.Boxes) == 0 { // the route gate already refuses this; closed here as well
			s.renderError(w, r, http.StatusForbidden)
			return
		}
		p.Box = p.Boxes[0]
	}
	p.Filter = q.Get("f")
	switch p.Filter {
	case "closed":
	case "mine", "free", "closing":
	default:
		p.Filter = ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	me, err := s.ensureFSUser(ctx, u.ID, u.Name)
	if err != nil {
		log.Printf("panel: %v", err)
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	// The open list feeds the cards and, filtered here, the open views; "closed" lists apart.
	open := listFilter{MailboxID: s.policy.mailboxes[p.Box], Statuses: []string{statusActive, statusPending}, Page: 1, PageSize: 100}
	if p.Filter != "closed" {
		open.Page = page
	}
	list, pg, err := s.fs.listConversations(ctx, open)
	if err != nil {
		log.Printf("panel: queue: %v", err)
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	items := s.queueItems(ctx, list, open.MailboxID, p.Box, me)
	p.Stats.Open = pg.TotalElements
	for _, it := range items {
		switch {
		case it.Mine:
			p.Stats.Mine++
		case it.Assignee == "":
			p.Stats.Free++
		}
		if it.Closing {
			p.Stats.Closing++
		}
	}
	if p.Filter == "closed" {
		closed := listFilter{MailboxID: open.MailboxID, Statuses: []string{statusClosed}, Page: page, PageSize: 50}
		list, pg, err = s.fs.listConversations(ctx, closed)
		if err != nil {
			log.Printf("panel: queue: %v", err)
			s.renderError(w, r, http.StatusBadGateway)
			return
		}
		items = s.queueItems(ctx, list, open.MailboxID, p.Box, me)
	}
	for _, it := range items {
		if (p.Filter == "mine" && !it.Mine) || (p.Filter == "free" && it.Assignee != "") ||
			(p.Filter == "closing" && !it.Closing) {
			continue
		}
		p.Queue = append(p.Queue, it)
	}
	p.Page, p.Pages = pg.Number, pg.TotalPages
	if p.Page > 1 {
		p.Prev = p.Page - 1
	}
	if p.Page < p.Pages {
		p.Next = p.Page + 1
	}
	if s.policy.canTakeOver(role) {
		_, p.Held = s.spool.count()
	}
	s.render(w, http.StatusOK, "queue.html", p)
}

// queueItems turns a FreeScout list into queue rows, with the form data kept here.
func (s *server) queueItems(ctx context.Context, list []fsConversation, mailbox int, b box, me int) []queueItem {
	ids := make([]int, 0, len(list))
	for _, c := range list {
		ids = append(ids, c.ID)
	}
	meta, err := s.store.requestsFor(ctx, ids)
	if err != nil {
		log.Printf("panel: queue form data: %v", err) // the queue still shows, without categories
	}
	warn := time.Now().Add(-time.Duration(s.cfg.autocloseDays)*24*time.Hour + closingSoon)
	var out []queueItem
	for _, c := range list {
		if c.MailboxID != mailbox {
			continue // FreeScout filters by mailbox; checked again, as everything else is
		}
		it := queueItem{ID: c.ID, Number: c.Number, Subject: c.Subject, Status: c.Status, Box: b,
			Customer: c.Customer.name(), Updated: c.UpdatedAt, Waiting: c.Waiting.LatestReplyFrom == "customer"}
		if c.Customer != nil {
			it.Email = c.Customer.Email
		}
		if m, ok := meta[c.ID]; ok {
			it.Category, it.Mastodon = m.Category, m.Mastodon
		}
		if c.Assignee != nil {
			it.Assignee = c.Assignee.name()
			it.Mine = c.Assignee.ID == me
		}
		it.Closing = s.cfg.autocloseDays > 0 && c.Status == statusPending && !it.Waiting && c.UpdatedAt.Before(warn)
		out = append(out, it)
	}
	return out
}

// quoteStart is the line a mail client puts above the message being answered.
var quoteStart = regexp.MustCompile(`(?m)^\s*(On .{4,200} wrote:|Em .{4,200} escreveu:|-{2,} ?Original Message ?-{2,}|-{2,} ?Mensagem original ?-{2,})\s*$`)

// withoutQuote cuts the quoted earlier messages from an e-mail reply: the panel already shows them.
func withoutQuote(s string) string {
	if loc := quoteStart.FindStringIndex(s); loc != nil && strings.TrimSpace(s[:loc[0]]) != "" {
		return strings.TrimSpace(s[:loc[0]])
	}
	return s
}

// convView is a conversation as the panel shows it.
type convView struct {
	C        *fsConversation
	Box      box
	Meta     *requestMeta
	Threads  []threadView
	Audit    []auditRow
	Assignee string
	Mine     bool
	Taken    bool // held by someone else
	// Context about the requester, while the conversation is open (lookup.go).
	Origin   *lookup.Origin
	Breaches []lookup.Breach
	Rep      []lookup.Rep
	Domain   *lookup.Domain
	Sum      summaries // the one-line verdict of each card
}

type threadView struct {
	Kind   string // customer | message | note | event
	Author string
	At     time.Time
	Text   string
}

// loadConv loads a conversation and checks the role may see it; 404 otherwise.
func (s *server) loadConv(ctx context.Context, w http.ResponseWriter, r *http.Request, role string) (*fsConversation, box, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		s.renderError(w, r, http.StatusNotFound)
		return nil, "", false
	}
	c, err := s.fs.conversation(ctx, id)
	if errors.Is(err, errNotFound) {
		s.renderError(w, r, http.StatusNotFound)
		return nil, "", false
	}
	if err != nil {
		log.Printf("panel: conversation %d: %v", id, err)
		s.renderError(w, r, http.StatusBadGateway)
		return nil, "", false
	}
	b, ok := s.policy.boxOf(c.MailboxID)
	if !ok || !s.policy.canSeeBox(role, b) || c.State == "deleted" {
		s.renderError(w, r, http.StatusNotFound)
		return nil, "", false
	}
	return c, b, true
}

func (s *server) handleConv(w http.ResponseWriter, r *http.Request) {
	u, role := s.member(r)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	c, b, ok := s.loadConv(ctx, w, r, role)
	if !ok {
		return
	}
	me, err := s.ensureFSUser(ctx, u.ID, u.Name)
	if err != nil {
		log.Printf("panel: %v", err)
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	v := convView{C: c, Box: b}
	if c.Assignee != nil {
		v.Assignee = c.Assignee.name()
		v.Mine = c.Assignee.ID == me
		v.Taken = !v.Mine
	}
	if v.Meta, err = s.store.request(ctx, c.ID); err != nil {
		log.Printf("panel: request %d: %v", c.ID, err)
	}
	if c.Status != "closed" && c.Status != "spam" {
		var ip, email string
		if v.Meta != nil {
			ip = v.Meta.IP
		}
		if c.Customer != nil {
			email = c.Customer.Email
		}
		v.Origin, v.Breaches, v.Rep, v.Domain = s.enrich(ctx, ip, email)
		v.Sum = summarize(v.Origin, v.Breaches, v.Rep, v.Domain)
	}
	if v.Audit, err = s.store.auditFor(ctx, c.ID); err != nil {
		log.Printf("panel: audit %d: %v", c.ID, err)
	}
	v.Threads = threadViews(c)
	p := s.newPage(w, r)
	p.Conv = &v
	p.Boxes = s.policy.visibleBoxes(role)
	p.AllBoxes = boxes
	p.CanTakeOver = s.policy.canTakeOver(role)
	p.Notice = r.URL.Query().Get("ok")
	s.render(w, http.StatusOK, "conv.html", p)
}

// threadViews: the messages of a conversation as plain text, oldest first, like a
// conversation is read (the panel and the API show the same).
func threadViews(c *fsConversation) []threadView {
	var out []threadView
	for i := len(c.Embedded.Threads) - 1; i >= 0; i-- {
		t := c.Embedded.Threads[i]
		tv := threadView{Kind: t.Type, At: t.CreatedAt, Author: t.CreatedBy.name()}
		if tv.Author == "" && t.CreatedBy != nil {
			tv.Author = t.CreatedBy.Email // a reply by e-mail from someone without a name
		}
		switch t.Type {
		case "customer", "message", "note":
			tv.Text = htmlToText(t.Body)
			if t.Type == "customer" {
				tv.Text = withoutQuote(tv.Text)
			}
		case "lineitem":
			tv.Kind, tv.Text = "event", t.Action.Text
		default:
			continue
		}
		out = append(out, tv)
	}
	return out
}

// action runs one change on a conversation the member can see, records it and goes back.
func (s *server) action(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error)) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest)
		return
	}
	u, role := s.member(r)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	c, _, ok := s.loadConv(ctx, w, r, role)
	if !ok {
		return
	}
	me, err := s.ensureFSUser(ctx, u.ID, u.Name)
	if err != nil {
		log.Printf("panel: %v", err)
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	name, detail, err := do(ctx, c, me, u, role)
	var fe *formError
	switch {
	case errors.As(err, &fe):
		s.renderError(w, r, fe.status)
		return
	case err != nil:
		log.Printf("panel: %s on %d by %s: %v", name, c.ID, u.ID, err)
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	if err := s.store.audit(ctx, u.ID, "", c.ID, name, detail); err != nil {
		log.Printf("panel: audit: %v", err)
	}
	dest := "/c/" + strconv.Itoa(c.ID) + "?ok=" + name
	if name == "move" { // they may not see it any more
		dest = "/equipe?ok=move"
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

type formError struct{ status int }

func (e *formError) Error() string { return http.StatusText(e.status) }

func (s *server) handleTake(w http.ResponseWriter, r *http.Request) {
	s.action(w, r, func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error) {
		prev := ""
		if c.Assignee != nil {
			if c.Assignee.ID == me {
				return "take", "", nil
			}
			if !s.policy.canTakeOver(role) {
				return "", "", &formError{http.StatusForbidden}
			}
			prev = c.Assignee.name()
			if acct, _ := s.store.acctForFSUser(ctx, c.Assignee.ID); acct != "" {
				b, _ := s.policy.boxOf(c.MailboxID)
				if row, _ := s.store.staff(ctx, acct); row != nil && row.Active && s.policy.canSeeBox(row.Role, b) {
					// told after the answer: the notice must not hold the request, nor die with it
					go s.tellStaff(context.WithoutCancel(ctx), []staffRow{*row},
						fmt.Sprintf("Pedido #%d foi assumido por @%s", c.Number, u.ID),
						fmt.Sprintf("@%s assumiu o pedido #%d (%s), que estava com você.\n\n%s/c/%d", u.ID, c.Number, c.Subject, s.cfg.baseURL, c.ID),
						fmt.Sprintf("takeover-%d-%d", c.ID, time.Now().Unix()))
				}
			}
		}
		detail := ""
		if prev != "" {
			detail = "de " + prev
		}
		return "take", detail, s.fs.update(ctx, c.ID, me, "", me, 0)
	})
}

func (s *server) handleRelease(w http.ResponseWriter, r *http.Request) {
	s.action(w, r, func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error) {
		if c.Assignee == nil {
			return "release", "", nil
		}
		if c.Assignee.ID != me && !s.policy.canTakeOver(role) {
			return "", "", &formError{http.StatusForbidden}
		}
		return "release", "", s.fs.update(ctx, c.ID, me, "", 0, 0)
	})
}

func (s *server) handleNote(w http.ResponseWriter, r *http.Request) {
	s.action(w, r, func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error) {
		text := clean(normalizeNL(r.PostFormValue("text")), 10000)
		if text == "" {
			return "", "", &formError{http.StatusUnprocessableEntity}
		}
		return "note", "", s.fs.addNote(ctx, c.ID, me, text)
	})
}

var validStatus = map[string]bool{statusActive: true, statusPending: true, statusClosed: true}

func (s *server) handleReply(w http.ResponseWriter, r *http.Request) {
	s.action(w, r, func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error) {
		text := clean(normalizeNL(r.PostFormValue("text")), 10000)
		status := r.PostFormValue("status")
		if text == "" || !validStatus[status] {
			return "", "", &formError{http.StatusUnprocessableEntity}
		}
		// whoever answers holds it, if nobody did
		if c.Assignee == nil {
			if err := s.fs.update(ctx, c.ID, me, "", me, 0); err != nil {
				return "", "", err
			}
		}
		if err := s.fs.reply(ctx, c.ID, me, text, status); err != nil {
			return "", "", err
		}
		if r.PostFormValue("dm") == "1" {
			s.dmRequester(ctx, c, text)
		}
		return "reply", status, nil
	})
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.action(w, r, func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error) {
		status := r.PostFormValue("status")
		if !validStatus[status] {
			return "", "", &formError{http.StatusUnprocessableEntity}
		}
		return "status", status, s.fs.update(ctx, c.ID, me, status, -1, 0)
	})
}

func (s *server) handleMove(w http.ResponseWriter, r *http.Request) {
	s.action(w, r, func(ctx context.Context, c *fsConversation, me int, u *auth.User, role string) (string, string, error) {
		to := box(r.PostFormValue("box"))
		if !s.policy.canMove(role, c.MailboxID, to) {
			return "", "", &formError{http.StatusForbidden}
		}
		from, _ := s.policy.boxOf(c.MailboxID)
		if from == to {
			return "move", "", nil
		}
		// moving frees the conversation: someone else's hold is only for the council to undo
		if c.Assignee != nil && c.Assignee.ID != me && !s.policy.canTakeOver(role) {
			return "", "", &formError{http.StatusForbidden}
		}
		// the assignee may not see the new box: free it
		if err := s.fs.update(ctx, c.ID, me, "", 0, s.policy.mailboxes[to]); err != nil {
			return "", "", err
		}
		// the new box's audience hears of it as a new conversation (through the event queue)
		select {
		case s.events <- hookEvent{Event: "convo.created", Moved: true, Conv: fsConversation{
			ID: c.ID, Number: c.Number, Subject: c.Subject, MailboxID: s.policy.mailboxes[to]}}:
		default:
			log.Printf("panel: event queue full, move of %d not told", c.ID)
		}
		return "move", string(from) + " → " + string(to), nil
	})
}

// dmRequester sends the reply by DM too, when the person gave a Mastodon handle in the form
// (requirements of 2026-12-19). FreeScout sends it by e-mail in any case.
func (s *server) dmRequester(ctx context.Context, c *fsConversation, text string) {
	m, err := s.store.request(ctx, c.ID)
	if err != nil || m == nil || m.Mastodon == "" || s.dm == nil {
		return
	}
	T := translations[m.Lang]
	if T == nil {
		T = translations["pt"]
	}
	msg := fmt.Sprintf(T["dm_reply"], m.FormID) + "\n\n" + text
	if err := s.dm.dm(ctx, m.Mastodon, msg, m.Lang, fmt.Sprintf("reply-%d-%d", c.ID, time.Now().UnixNano())); err != nil {
		log.Printf("panel: DM to requester of %d: %v", c.ID, err)
	}
}

func (s *server) handlePrefs(w http.ResponseWriter, r *http.Request) {
	u, _ := s.member(r)
	p := s.newPage(w, r)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if _, err := s.ensureFSUser(ctx, u.ID, u.Name); err != nil {
		log.Printf("prefs: %v", err)
	}
	row, err := s.store.staff(ctx, u.ID)
	if err != nil || row == nil {
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	p.Me = row
	p.Notice = r.URL.Query().Get("ok")
	s.render(w, http.StatusOK, "prefs.html", p)
}

func (s *server) handlePrefsSave(w http.ResponseWriter, r *http.Request) {
	u, _ := s.member(r)
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest)
		return
	}
	off := r.PostFormValue("dm") != "on"
	if err := s.store.setDMOff(r.Context(), u.ID, off); err != nil {
		log.Printf("prefs: %v", err)
		s.renderError(w, r, http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, "/equipe/preferencias?ok=1", http.StatusSeeOther)
}

// handleReleaseHeld moves the held requests to delivery (council and founder only).
func (s *server) handleReleaseHeld(w http.ResponseWriter, r *http.Request) {
	u, role := s.member(r)
	if !s.policy.canTakeOver(role) {
		s.renderError(w, r, http.StatusForbidden)
		return
	}
	// parse first: a body over the limit must not fall through to "release" with no "do"
	if err := r.ParseForm(); err != nil {
		s.renderError(w, r, http.StatusBadRequest)
		return
	}
	if r.PostFormValue("do") == "discard" {
		n, err := s.spool.discardHeld()
		if err != nil {
			log.Printf("held: %v", err)
		}
		log.Printf("held: %s discarded %d", u.ID, n)
		_ = s.store.audit(r.Context(), u.ID, "", 0, "discard-held", strconv.Itoa(n))
		http.Redirect(w, r, "/equipe?ok=held_discarded", http.StatusSeeOther)
		return
	}
	n, err := s.spool.release()
	if err != nil {
		log.Printf("held: %v", err)
	}
	log.Printf("held: %s released %d", u.ID, n)
	_ = s.store.audit(r.Context(), u.ID, "", 0, "release-held", strconv.Itoa(n))
	s.kickDelivery()
	http.Redirect(w, r, "/equipe?ok=held", http.StatusSeeOther)
}

// ---- text <-> FreeScout HTML --------------------------------------------------

// textToHTML turns plain text into the HTML FreeScout stores: escaped, line breaks kept.
func textToHTML(s string) string {
	return strings.ReplaceAll(html.EscapeString(normalizeNL(s)), "\n", "<br>\n")
}

var (
	breakTags = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/li|/tr|/h[1-6])\s*/?\s*>`)
	anyTag    = regexp.MustCompile(`(?s)<[^>]*>`)
	dropBlock = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)\s*>`)
	manyNL    = regexp.MustCompile(`\n{3,}`)
)

// htmlToText reduces a FreeScout body (HTML, possibly from any e-mail client) to plain text;
// the template escapes it again, so no markup from an e-mail ever reaches the panel.
func htmlToText(s string) string {
	s = dropBlock.ReplaceAllString(s, "")
	s = breakTags.ReplaceAllString(s, "\n")
	s = anyTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, " ", " ")
	lines := strings.Split(normalizeNL(s), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(manyNL.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// handleAPIPage documents the API for the team (the tokens themselves are made on the server).
func (s *server) handleAPIPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, http.StatusOK, "api.html", s.newPage(w, r))
}
