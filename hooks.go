package main

// FreeScout webhooks: POST /hooks/freescout, reached only on the internal docker network (the
// edge refuses /hooks/). Each call is signed: X-FreeScout-Signature is
// base64(HMAC-SHA1(body, md5(APP_KEY + "webhook_key"))), checked against the raw body in
// constant time; AJUDA_WEBHOOK_KEY holds that md5 (infra-config/freescout computes it).
//
// Two events matter, the ones that do not start in ajuda:
//   - convo.created: a new conversation (from the form, or an e-mail to the mailbox): everyone
//     who can see its box is told;
//   - convo.customer.reply.created: the person who asked answered: the assignee is told, or everyone
//     who can see the box when nobody holds it.
// The team's own actions in the panel are told by the panel itself (panel.go).

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" // #nosec G505 -- FreeScout signs webhooks with HMAC-SHA1; HMAC-SHA1 is still sound
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"
)

func (s *server) handleHook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !validHookSignature(s.cfg.webhookKey, body, r.Header.Get("X-FreeScout-Signature")) {
		log.Printf("hook: bad signature from %s", r.RemoteAddr)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	event := r.Header.Get("X-FreeScout-Event")
	var c fsConversation
	if err := json.Unmarshal(body, &c); err != nil || c.ID == 0 {
		log.Printf("hook: %s: unreadable body", event)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch event {
	case "convo.created", "convo.customer.reply.created":
		// the signature covers the body only: the same body again (a replay, or with another
		// event header) within the window is dropped
		if !s.firstHook(body, time.Now()) {
			log.Printf("hook: %s: same body seen in the last %s, dropped", event, hookWindow)
			break
		}
		select {
		case s.events <- hookEvent{Event: event, Conv: c}:
		default:
			log.Printf("hook: queue full, %s for conversation %d dropped", event, c.ID)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

const hookWindow = 30 * time.Minute

func (s *server) firstHook(body []byte, now time.Time) bool {
	sum := sha256.Sum256(body)
	k := string(sum[:])
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	if s.seenHook == nil {
		s.seenHook = map[string]time.Time{}
	}
	for key, at := range s.seenHook {
		if now.Sub(at) > hookWindow {
			delete(s.seenHook, key)
		}
	}
	if _, seen := s.seenHook[k]; seen {
		return false
	}
	s.seenHook[k] = now
	return true
}

func validHookSignature(key, body []byte, sig string) bool {
	if len(key) == 0 || sig == "" {
		return false
	}
	got, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	m := hmac.New(sha1.New, key)
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

type hookEvent struct {
	Event string
	Moved bool // made by a move in the panel: the box's people hear of it, the channel doesn't
	Conv  fsConversation
}

// eventLoop tells people, one event at a time (a burst waits in the channel).
func (s *server) eventLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-s.events:
			s.handleEvent(ctx, e)
		}
	}
}

func (s *server) handleEvent(ctx context.Context, e hookEvent) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	b, ok := s.policy.boxOf(e.Conv.MailboxID)
	if !ok {
		return
	}
	link := s.cfg.baseURL + "/c/" + strconv.Itoa(e.Conv.ID)
	var who []staffRow
	var subj, text string
	switch e.Event {
	case "convo.created":
		if e.Conv.Status == statusClosed {
			return // born closed: a request brought from the 0.x form, nobody needs to act
		}
		who = s.audience(ctx, b, 0)
		subj = fmt.Sprintf("Novo pedido #%d: %s", e.Conv.Number, e.Conv.Subject)
		text = fmt.Sprintf("Chegou um pedido novo na caixa %s.\n\n%s\n\n%s", boxLabelPT(b), e.Conv.Subject, link)
		if b == boxGeneral && !e.Moved {
			if err := s.mm.post(ctx, fmt.Sprintf("#### Novo pedido #%d\n%s\n%s", e.Conv.Number, mdEscape(e.Conv.Subject), link)); err != nil {
				log.Printf("notify: mattermost: %v", err)
			}
		}
	case "convo.customer.reply.created":
		assignee := 0
		if e.Conv.Assignee != nil {
			assignee = e.Conv.Assignee.ID
		}
		who = s.audience(ctx, b, assignee)
		subj = fmt.Sprintf("Resposta no pedido #%d: %s", e.Conv.Number, e.Conv.Subject)
		text = fmt.Sprintf("Quem pediu respondeu no pedido #%d (%s).\n\n%s", e.Conv.Number, e.Conv.Subject, link)
	}
	s.tellStaff(ctx, who, subj, text, fmt.Sprintf("%s-%d-%d", e.Event, e.Conv.ID, time.Now().Unix()))
}

// audience: who to tell about a conversation in a box. With an assignee, only them (if they
// still can see the box); otherwise every active member who can see it.
func (s *server) audience(ctx context.Context, b box, assignee int) []staffRow {
	all, err := s.store.allStaff(ctx)
	if err != nil {
		log.Printf("notify: staff: %v", err)
		return nil
	}
	var out []staffRow
	for _, m := range all {
		if !m.Active || !s.policy.canSeeBox(m.Role, b) {
			continue
		}
		if assignee > 0 && m.FSUserID != assignee {
			continue
		}
		out = append(out, m)
	}
	if assignee > 0 && len(out) == 0 {
		return s.audience(ctx, b, 0) // the assignee left the team: tell everyone
	}
	return out
}

// tellStaff: e-mail always (mandatory), DM unless the person turned it off.
func (s *server) tellStaff(ctx context.Context, who []staffRow, subject, text, key string) {
	for _, m := range who {
		if m.Email != "" && s.mail != nil {
			if err := s.mail.send(ctx, m.Email, "[ajuda] "+subject, text+"\n\n--\nAviso do ajuda.bolha.us. As DMs podem ser desligadas no painel; o e-mail não.", key+"-"+m.Acct); err != nil {
				log.Printf("notify: e-mail to %s: %v", m.Acct, err)
			}
		}
		if !m.DMOff && s.dm != nil {
			if err := s.dm.dm(ctx, "@"+m.Acct, subject+"\n\n"+text, "pt", key+"-"+m.Acct); err != nil {
				log.Printf("notify: DM to %s: %v", m.Acct, err)
			}
		}
	}
}

func boxLabelPT(b box) string { return translations["pt"]["box_"+string(b)] }
