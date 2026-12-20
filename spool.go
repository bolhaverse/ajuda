package main

// The spool: requests from the form wait here, one JSON file each, until FreeScout has them.
// Local disk only, so the form works with FreeScout and the database down. Two folders:
//   - pending/: delivered by the worker (now, and every 30 s until it works);
//   - held/: over the global budget; they wait for someone on the council to release them
//     (a flood must not reach 20+ inboxes), see handleRelease.
// A file is removed once its conversation is saved in ajuda's database. Between "created in
// FreeScout" and "saved", the conversation id is written into the file first, so a crash in
// between never creates the conversation twice. Bounded per folder: past maxSpoolFiles pending
// or maxHeldFiles held nothing new goes into that folder (the form answers 503). Held requests
// have their own, smaller ceiling so a held flood can't stop new requests from being kept once
// the hourly budget allows them again; reaching it alerts the team (alertHeldFull).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxSpoolFiles = 2000             // pending
	maxHeldFiles  = 300              // held: a flood waits here for the council, so the ceiling is low
	alertAfter    = 15 * time.Minute // undelivered this long: tell AJUDA_ALERT_TO
)

type spoolRecord struct {
	Req     formRequest `json:"request"`
	ConvID  int         `json:"conv_id,omitempty"`
	Alerted bool        `json:"alerted,omitempty"`
	Tries   int         `json:"tries,omitempty"`
}

type spool struct {
	dir     string
	mu      sync.Mutex
	maxPend int
	maxHeld int
}

// errHeldFull: the held folder is at its ceiling.
var errHeldFull = errors.New("held requests at their ceiling")

var spoolName = regexp.MustCompile(`^[0-9]{4}-[0-9A-F]{6}\.json$`)

func newSpool(dataDir string) (*spool, error) {
	s := &spool{dir: dataDir, maxPend: maxSpoolFiles, maxHeld: maxHeldFiles}
	for _, d := range []string{"pending", "held"} {
		if err := os.MkdirAll(filepath.Join(dataDir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *spool) count() (pending, held int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.list("pending")), len(s.list("held"))
}

func (s *spool) list(folder string) []string {
	ents, err := os.ReadDir(filepath.Join(s.dir, folder))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && spoolName.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// put writes a new request durably (temp file, fsync, rename).
func (s *spool) put(r formRequest, held bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	folder := "pending"
	if held {
		if len(s.list("held")) >= s.maxHeld {
			return errHeldFull
		}
		folder = "held"
	} else if len(s.list("pending")) >= s.maxPend {
		return errors.New("spool full")
	}
	return s.write(folder, &spoolRecord{Req: r})
}

func (s *spool) write(folder string, rec *spoolRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	name := rec.Req.ID + ".json"
	if !spoolName.MatchString(name) {
		return fmt.Errorf("bad id %q", rec.Req.ID)
	}
	tmp, err := os.CreateTemp(filepath.Join(s.dir, folder), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.dir, folder, name))
}

func (s *spool) read(folder, name string) (*spoolRecord, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, folder, name)) // #nosec G304 -- name matched spoolName
	if err != nil {
		return nil, err
	}
	var rec spoolRecord
	return &rec, json.Unmarshal(b, &rec)
}

func (s *spool) remove(folder, name string) error {
	return os.Remove(filepath.Join(s.dir, folder, name))
}

// release moves every held request to pending; returns how many.
func (s *spool) release() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, name := range s.list("held") {
		if err := os.Rename(filepath.Join(s.dir, "held", name), filepath.Join(s.dir, "pending", name)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// discardHeld deletes the held requests (a flood the council looked at and threw away).
func (s *spool) discardHeld() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, name := range s.list("held") {
		if err := os.Remove(filepath.Join(s.dir, "held", name)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ---- delivery ---------------------------------------------------------------

func (s *server) kickDelivery() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// deliveryLoop delivers the pending folder now and then every 30 s.
func (s *server) deliveryLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.deliverPending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

func (s *server) deliverPending(ctx context.Context) {
	s.spool.mu.Lock()
	names := s.spool.list("pending")
	s.spool.mu.Unlock()
	var late []string
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		rec, err := s.spool.read("pending", name)
		if err != nil {
			log.Printf("spool: %s unreadable: %v", name, err)
			continue
		}
		if err := s.deliver(ctx, rec); err != nil {
			rec.Tries++
			if !rec.Alerted && time.Since(rec.Req.Time) > alertAfter {
				late = append(late, rec.Req.ID)
				rec.Alerted = true
			}
			if werr := s.spool.write("pending", rec); werr != nil {
				log.Printf("spool: %s: %v", name, werr)
			}
			log.Printf("spool: %s not delivered (try %d): %v", rec.Req.ID, rec.Tries, err)
			var fe *fsError
			if errors.As(err, &fe) && (fe.status == http.StatusBadRequest || fe.status == http.StatusUnprocessableEntity) {
				continue // refused for this request alone: keep it (the alert names it), go on
			}
			break // FreeScout or the database is down: the rest waits for the next round
		}
		if err := s.spool.remove("pending", name); err != nil {
			log.Printf("spool: %s delivered, not removed: %v", name, err)
		}
	}
	if len(late) > 0 {
		s.alert(ctx, "pedidos esperando entrega", fmt.Sprintf(
			"%d pedido(s) do formulário estão guardados no disco há mais de %s sem chegar ao FreeScout (FreeScout ou banco fora?). Nada se perdeu: a entrega segue tentando a cada 30 s.\n\nPedidos: %s",
			len(late), alertAfter, strings.Join(late, ", ")))
	}
}

// deliver creates the conversation (once) and saves the private part.
func (s *server) deliver(ctx context.Context, rec *spoolRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r := rec.Req
	if rec.ConvID == 0 {
		if _, ok, err := s.store.convForForm(ctx, r.ID); err != nil {
			return err
		} else if ok {
			return nil // saved before; the file was left behind
		}
		mb := s.policy.mailboxes[r.box()]
		if mb == 0 { // loadConfig requires all three: never fall back to a wider box
			return fmt.Errorf("no mailbox for box %s", r.box())
		}
		id, err := s.fs.createConversation(ctx, newConversation{
			MailboxID: mb, Subject: s.subjectFor(r), Name: r.Name, Email: r.Email, Text: s.bodyFor(r),
		})
		if err != nil {
			return err
		}
		rec.ConvID = id
		if err := s.spool.write("pending", rec); err != nil {
			return fmt.Errorf("conversation %d created, spool not updated: %w", id, err)
		}
	}
	return s.store.saveRequest(ctx, requestMeta{
		ConvID: rec.ConvID, FormID: r.ID, Box: r.box(), Category: r.Category, Service: r.Service,
		Lang: r.Lang, IP: r.IP, Mastodon: r.Mastodon, WhatsApp: r.WhatsApp, Origin: r.From, CreatedAt: r.Time,
	})
}

// subjectFor: category and the start of the message, in the requester's language (it is the
// subject of the e-mails they get back).
func (s *server) subjectFor(r formRequest) string {
	T := translations[r.Lang]
	if T == nil {
		T = translations["pt"]
	}
	first := oneLine(strings.SplitN(r.Message, "\n", 2)[0], 60)
	return oneLine(T["cat_"+r.Category]+" · "+first, 120) + " [" + r.ID + "]"
}

func (s *server) bodyFor(r formRequest) string {
	T := translations[r.Lang]
	if T == nil {
		T = translations["pt"]
	}
	body := r.Message
	if r.Service != "" {
		body = T["service"] + ": " + r.Service + "\n\n" + body
	}
	return body
}

// alertHeld tells, at most once an hour, that requests are being held.
func (s *server) alertHeld() {
	if !s.heldAlerted.allow("*") {
		return
	}
	go s.alert(context.Background(), "pedidos retidos", "Chegaram mais pedidos do que o limite por hora. Os que passaram do limite estão retidos no disco, sem ir para a equipe, até alguém do conselho liberar no painel (Equipe > Retidos).")
}

// alertHeldFull tells, at most once an hour, that the held folder is full and the form is
// refusing what goes over the budget.
func (s *server) alertHeldFull() {
	if !s.heldFullAlerted.allow("*") {
		return
	}
	go s.alert(context.Background(), "limite de pedidos retidos atingido", fmt.Sprintf(
		"Há %d pedidos retidos no disco, o limite. Enquanto alguém do conselho não liberar ou descartar os retidos no painel (Equipe > Retidos), o formulário recusa os pedidos que passam do limite por hora (os que cabem no limite continuam chegando). Pode ser uma enxurrada de pedidos.", s.spool.maxHeld))
}

// alert goes to AJUDA_ALERT_TO by e-mail and to Mattermost. It never carries a request's text.
func (s *server) alert(ctx context.Context, subject, text string) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if s.cfg.alertTo != "" && s.mail != nil {
		if err := s.mail.send(ctx, s.cfg.alertTo, "[ajuda] "+subject, text, "alert-"+newID()); err != nil {
			log.Printf("alert: e-mail: %v", err)
		}
	}
	if err := s.mm.post(ctx, "#### ajuda: "+subject+"\n"+mdEscape(text)); err != nil {
		log.Printf("alert: mattermost: %v", err)
	}
}
