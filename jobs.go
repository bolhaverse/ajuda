package main

// Background work, in the web process (decision 0011, which supersedes 0008):
//   - staff: the team list from bolha.us, every 30 minutes, asked fresh each time (staff.go). It
//     stays a plain ticker: it ends sessions and deletes tokens in files this process owns;
//   - housekeeping, a goweb jobs.Runner job, hourly by default (the schedule is in the database,
//     written on the first tick):
//   - autoclose: a conversation waiting on the person who asked (pending) with no change for
//     AJUDA_AUTOCLOSE_DAYS (14) is closed, with a note saying why (requirements of 2026-12-19);
//   - retention: closed conversations older than AJUDA_RETENTION_DAYS (365) are deleted in
//     FreeScout, with what ajuda kept about them; audit lines older than that go too.
//
// The queue's unique slot keys run each hour once, whatever the number of instances. The job
// also takes the PostgreSQL advisory lock 1.4.x's hourly ticker takes, so while the old
// container overlaps a deploy the two never run at the same time: two autocloses would each add
// their note to the same conversation. Each step is safe to repeat afterwards (a closed
// conversation is no longer pending; a deleted one is a 404, taken as done).

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/jobs"
)

// systemAcct acts for the jobs in FreeScout. The hyphen can't exist in a Mastodon username,
// so it never collides with a real account.
const systemAcct = "sistema-ajuda"

const (
	jobHousekeeping = "housekeeping" // the periodic job: autoclose, then retention
	jobDaily        = "daily"        // the schedule's daily job: off; if turned on, the same work

	jobsTick = time.Minute
	// housekeepingTimeout bounds one run; jobsLease is how long goweb jobs waits before it takes
	// a running job as dead and runs it again. It never renews a lease, so a run must end well
	// inside it (TestJobsFitTheLease).
	housekeepingTimeout = 20 * time.Minute
	jobsLease           = time.Hour
)

// staffLoop refreshes the team list at start and every 30 minutes.
func (s *server) staffLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Minute)
	defer t.Stop()
	s.refreshStaff(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.refreshStaff(ctx)
		}
	}
}

// runner is goweb's jobs loop with ajuda's job. Hourly at minute 0: the first tick on a new
// database queues the current hour's slot only (it runs at once, as 1.4's run at start did),
// never the hours before it.
func (s *server) runner() *jobs.Runner {
	return &jobs.Runner{
		Store:    s.store.jobs,
		Periodic: jobHousekeeping,
		Daily:    jobDaily,
		Default:  jobs.Schedule{EveryHours: 1, Minute: 0, TZ: "America/Sao_Paulo"},
		LastRun: func() (time.Time, error) {
			return s.store.lastJob(context.Background(), jobHousekeeping)
		},
		Handlers: map[string]jobs.Handler{jobHousekeeping: s.housekeepingJob, jobDaily: s.housekeepingJob},
		Tick:     jobsTick,
		Lease:    jobsLease,
	}
}

// housekeepingJob runs autoclose, then retention (retention even if autoclose failed). The
// result is stored in the jobs table: counts only, the errors go to the log.
func (s *server) housekeepingJob(ctx context.Context, _ *jobs.Job, _ jobs.Schedule) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, housekeepingTimeout)
	defer cancel()
	release, ok, err := s.store.tryLock(ctx, housekeepingLock)
	if err != nil {
		log.Printf("housekeeping: no lock: %v", err)
		return "database error (see the log)", false
	}
	if !ok {
		// another instance is doing this same work right now (1.4.x's ticker in a deploy
		// overlap): this slot is covered, the next one runs as usual
		log.Printf("housekeeping: skipped, another instance is running it")
		return "skipped: another instance holds the housekeeping lock", true
	}
	defer release()
	var out []string
	good := true
	now := time.Now()
	if n, err := s.autoclose(ctx, now); err != nil {
		log.Printf("autoclose: %v", err)
		out, good = append(out, "autoclose failed (see the log)"), false
	} else {
		out = append(out, fmt.Sprintf("autoclose: %d closed", n))
	}
	if n, a, err := s.retention(ctx, now); err != nil {
		log.Printf("retention: %v", err)
		out, good = append(out, "retention failed (see the log)"), false
	} else {
		out = append(out, fmt.Sprintf("retention: %d conversations, %d audit lines removed", n, a))
	}
	return strings.Join(out, "; "), good
}

func (s *server) autoclose(ctx context.Context, now time.Time) (int, error) {
	if s.cfg.autocloseDays <= 0 {
		return 0, nil
	}
	cutoff := now.Add(-time.Duration(s.cfg.autocloseDays) * 24 * time.Hour)
	sys, err := s.ensureFSUser(ctx, systemAcct, "ajuda.bolha.us")
	if err != nil {
		return 0, err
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
				return closed, err
			}
			for _, c := range list {
				if c.UpdatedAt.After(cutoff) || c.Waiting.LatestReplyFrom == "customer" {
					continue
				}
				note := fmt.Sprintf("Fechado automaticamente: %d dias sem resposta de quem pediu.", s.cfg.autocloseDays)
				if err := s.fs.addNote(ctx, c.ID, sys, note); err != nil {
					return closed, err
				}
				if err := s.fs.update(ctx, c.ID, sys, statusClosed, -1, 0); err != nil {
					return closed, err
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
	return closed, nil
}

func (s *server) retention(ctx context.Context, now time.Time) (int, int64, error) {
	if s.cfg.retentionDays <= 0 {
		return 0, 0, nil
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
				return deleted, 0, err
			}
			gone := 0
			for _, c := range list {
				if !c.UpdatedAt.Before(cutoff) {
					break
				}
				if err := s.fs.deleteConversation(ctx, c.ID); err != nil {
					return deleted, 0, err
				}
				if err := s.store.forgetConversation(ctx, c.ID); err != nil {
					return deleted, 0, err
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
		return deleted, 0, err
	}
	if deleted > 0 || n > 0 {
		log.Printf("retention: %d conversations and %d audit lines removed", deleted, n)
	}
	return deleted, n, nil
}
