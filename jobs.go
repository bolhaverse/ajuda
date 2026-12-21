package main

// Background work, in the web process (decision 0008):
//   - staff: the team list from bolha.us, every 30 minutes, asked fresh each time (staff.go);
//   - autoclose: a conversation waiting on the person who asked (pending) with no change for
//     AJUDA_AUTOCLOSE_DAYS (14) is closed, with a note saying why (requirements of 2026-12-19);
//   - retention: closed conversations older than AJUDA_RETENTION_DAYS (365) are deleted in
//     FreeScout, with what ajuda kept about them; audit lines older than that go too.
//
// Autoclose and retention run under a PostgreSQL advisory lock, so two instances (a second
// replica, or the old and the new container overlapping in a deploy) never run them at the
// same time: two autocloses would each add their note to the same conversation. Each step is
// safe to repeat afterwards (a closed conversation is no longer pending; a deleted one is a
// 404, taken as done). The staff sync runs in every instance: it is idempotent and each one
// keeps its own copy of when the list was last fresh.

import (
	"context"
	"fmt"
	"log"
	"time"
)

// systemAcct acts for the jobs in FreeScout. The hyphen can't exist in a Mastodon username,
// so it never collides with a real account.
const systemAcct = "sistema-ajuda"

func (s *server) jobsLoop(ctx context.Context) {
	staff := time.NewTicker(30 * time.Minute)
	hourly := time.NewTicker(time.Hour)
	defer staff.Stop()
	defer hourly.Stop()
	s.refreshStaff(ctx)
	s.housekeeping(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-staff.C:
			s.refreshStaff(ctx)
		case <-hourly.C:
			s.housekeeping(ctx)
		}
	}
}

func (s *server) housekeeping(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	release, ok, err := s.store.tryLock(ctx, housekeepingLock)
	if err != nil {
		log.Printf("housekeeping: skipped, no lock: %v", err)
		return
	}
	if !ok {
		log.Printf("housekeeping: skipped, another instance is running it")
		return
	}
	defer release()
	if err := s.autoclose(ctx, time.Now()); err != nil {
		log.Printf("autoclose: %v", err)
	}
	if err := s.retention(ctx, time.Now()); err != nil {
		log.Printf("retention: %v", err)
	}
}

func (s *server) autoclose(ctx context.Context, now time.Time) error {
	if s.cfg.autocloseDays <= 0 {
		return nil
	}
	cutoff := now.Add(-time.Duration(s.cfg.autocloseDays) * 24 * time.Hour)
	sys, err := s.ensureFSUser(ctx, systemAcct, "ajuda.bolha.us")
	if err != nil {
		return err
	}
	closed := 0
	for _, b := range boxes {
		mb := s.policy.mailboxes[b]
		if mb == 0 {
			continue
		}
		for page := 1; page <= 20; page++ {
			list, pg, err := s.fs.listConversations(ctx, listFilter{MailboxID: mb, Statuses: []string{statusPending}, Page: page, PageSize: 100})
			if err != nil {
				return err
			}
			for _, c := range list {
				if c.UpdatedAt.After(cutoff) || c.Waiting.LatestReplyFrom == "customer" {
					continue
				}
				note := fmt.Sprintf("Fechado automaticamente: %d dias sem resposta de quem pediu.", s.cfg.autocloseDays)
				if err := s.fs.addNote(ctx, c.ID, sys, note); err != nil {
					return err
				}
				if err := s.fs.update(ctx, c.ID, sys, statusClosed, -1, 0); err != nil {
					return err
				}
				_ = s.store.audit(ctx, systemAcct, "", c.ID, "autoclose", fmt.Sprintf("%d dias", s.cfg.autocloseDays))
				closed++
			}
			if page >= pg.TotalPages {
				break
			}
		}
	}
	if closed > 0 {
		log.Printf("autoclose: %d closed", closed)
	}
	return nil
}

func (s *server) retention(ctx context.Context, now time.Time) error {
	if s.cfg.retentionDays <= 0 {
		return nil
	}
	cutoff := now.Add(-time.Duration(s.cfg.retentionDays) * 24 * time.Hour)
	deleted := 0
	for _, b := range boxes {
		mb := s.policy.mailboxes[b]
		if mb == 0 {
			continue
		}
		// oldest first; stop at the first one that is still inside the retention
		for round := 0; round < 20; round++ {
			list, _, err := s.fs.listConversationsAsc(ctx, mb, statusClosed, 100)
			if err != nil {
				return err
			}
			gone := 0
			for _, c := range list {
				if !c.UpdatedAt.Before(cutoff) {
					break
				}
				if err := s.fs.deleteConversation(ctx, c.ID); err != nil {
					return err
				}
				if err := s.store.forgetConversation(ctx, c.ID); err != nil {
					return err
				}
				gone++
			}
			deleted += gone
			if gone < len(list) || gone == 0 {
				break
			}
		}
	}
	n, err := s.store.pruneAudit(ctx, cutoff)
	if err != nil {
		return err
	}
	if deleted > 0 || n > 0 {
		log.Printf("retention: %d conversations and %d audit lines removed", deleted, n)
	}
	return nil
}
