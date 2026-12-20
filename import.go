package main

// Requests of the 0.x form (one JSON object per line in its requests.jsonl, the same fields as
// formRequest) come into FreeScout once, at cutover: each becomes a closed conversation dated
// when it arrived, marked imported so FreeScout sends nothing to the person or the team, with
// its private part (IP, contacts, origin) in ajuda's table like a new request. Running it again
// skips what is already there (form_id is unique).

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

func (s *server) importV0(ctx context.Context, path string) (created, skipped int, err error) {
	f, err := os.Open(path) // #nosec G304 -- an operator's argument, read once at cutover
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for line := 1; sc.Scan(); line++ {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var r formRequest
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil || r.ID == "" || r.Email == "" || r.Time.IsZero() {
			return created, skipped, fmt.Errorf("line %d: not a request", line)
		}
		if _, ok := categoryOf(r.Category); !ok {
			r.Category = "other" // 0.x had "help"
		}
		if _, ok := translations[r.Lang]; !ok {
			r.Lang = "pt"
		}
		if _, ok, err := s.store.convForForm(ctx, r.ID); err != nil {
			return created, skipped, err
		} else if ok {
			skipped++
			continue
		}
		mb := s.policy.mailboxes[r.box()]
		if mb == 0 {
			return created, skipped, fmt.Errorf("line %d: no mailbox for box %s", line, r.box())
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		id, err := s.fs.createConversation(cctx, newConversation{
			MailboxID: mb, Subject: s.subjectFor(r), Name: r.Name, Email: r.Email, Text: s.bodyFor(r),
			Imported: true, Status: statusClosed, CreatedAt: r.Time,
		})
		if err == nil {
			err = s.store.saveRequest(cctx, requestMeta{
				ConvID: id, FormID: r.ID, Box: r.box(), Category: r.Category, Service: r.Service,
				Lang: r.Lang, IP: r.IP, Mastodon: r.Mastodon, WhatsApp: r.WhatsApp, Origin: r.From, CreatedAt: r.Time,
			})
		}
		cancel()
		if err != nil {
			return created, skipped, fmt.Errorf("line %d (%s): %w", line, r.ID, err)
		}
		created++
	}
	return created, skipped, sc.Err()
}
