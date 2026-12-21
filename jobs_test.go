package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/pgkit"
)

// staleConv adds a general-box conversation waiting on its requester for 15 days: the next
// housekeeping closes it.
func staleConv(h *harness) string {
	id := h.fs.add(mbGeneral, "velho")
	h.fs.mu.Lock()
	c := h.fs.convs[id]
	c.Status, c.Waiting.LatestReplyFrom = statusPending, "user"
	c.UpdatedAt = time.Now().Add(-15 * 24 * time.Hour)
	h.fs.mu.Unlock()
	return itoa(id)
}

func notes(h *harness, id string) int {
	n := 0
	for _, th := range h.fs.get(id).Embedded.Threads {
		if th.Type == "note" {
			n++
		}
	}
	return n
}

type jobRow struct{ key, state, by, result string }

func jobRows(t *testing.T, h *harness) []jobRow {
	t.Helper()
	rows, err := h.s.store.db.Query(`SELECT coalesce(unique_key, ''), state, created_by, result FROM jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []jobRow
	for rows.Next() {
		var r jobRow
		if err := rows.Scan(&r.key, &r.state, &r.by, &r.result); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// TestHousekeepingRunsOnce: while another instance holds the housekeeping lock (1.4.x's ticker
// in a deploy overlap, or a second replica) the job skips its slot, done and not failed, and
// adds no second autoclose note; the next slot runs it, once; the lock is given back.
func TestHousekeepingRunsOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	old := staleConv(h)
	release, ok, err := h.s.store.tryLock(ctx, housekeepingLock)
	if err != nil || !ok {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	if _, again, err := h.s.store.tryLock(ctx, housekeepingLock); err != nil || again {
		t.Fatalf("the lock was taken twice: %v %v", again, err)
	}
	now := time.Date(2026, 12, 21, 10, 7, 0, 0, time.UTC)
	r := h.s.runner()
	r.Now = func() time.Time { return now }
	if !r.TickOnce(ctx) {
		t.Fatal("a skipped slot counted as a failure")
	}
	if h.fs.get(old).Status != statusPending || notes(h, old) != 0 {
		t.Fatal("housekeeping ran while another instance held the lock")
	}
	if js := jobRows(t, h); len(js) != 1 || js[0].state != "done" || !strings.HasPrefix(js[0].result, "skipped") {
		t.Fatalf("skipped slot: %+v", js)
	}
	release()
	r.TickOnce(ctx) // same hour: its slot is covered, nothing runs again
	if h.fs.get(old).Status != statusPending {
		t.Fatal("a covered slot ran again")
	}
	now = now.Add(time.Hour)
	r.TickOnce(ctx)
	r.TickOnce(ctx)
	if c := h.fs.get(old); c.Status != statusClosed || notes(h, old) != 1 {
		t.Errorf("after the lock: status %s, %d notes", c.Status, notes(h, old))
	}
	js := jobRows(t, h)
	if len(js) != 2 || js[1].state != "done" || !strings.Contains(js[1].result, "autoclose: 1 closed") {
		t.Errorf("jobs: %+v", js)
	}
	if r, ok, err := h.s.store.tryLock(ctx, housekeepingLock); err != nil || !ok {
		t.Errorf("lock not released: %v %v", ok, err)
	} else {
		r()
	}
}

// TestFirstTickNoCatchUp: on a database that never ran the job (the first 1.5.0 start), the
// first tick writes the default schedule and runs the current hour's slot at once, as 1.4's
// run at start did, and nothing for the hours before; a restart in the same hour runs nothing;
// five hours later there is one run, not five.
func TestFirstTickNoCatchUp(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	old := staleConv(h)
	now := time.Date(2026, 12, 21, 13, 40, 0, 0, time.UTC)
	r := h.s.runner()
	r.Now = func() time.Time { return now }
	if !r.TickOnce(ctx) {
		t.Fatal("first tick failed")
	}
	js := jobRows(t, h)
	if len(js) != 1 || js[0].key != "housekeeping@2026-12-21T13:00:00Z" || js[0].by != "schedule" || js[0].state != "done" {
		t.Fatalf("first tick: %+v", js)
	}
	if h.fs.get(old).Status != statusClosed {
		t.Fatal("the first tick did not run housekeeping")
	}
	sc, saved, err := h.s.store.jobs.Schedule()
	if err != nil || !saved || sc.EveryHours != 1 || sc.Minute != 0 || sc.Daily {
		t.Fatalf("schedule: %+v %v %v", sc, saved, err)
	}
	if log, err := h.s.store.jobs.ScheduleLog(5); err != nil || len(log) != 1 || log[0].By != "install" {
		t.Fatalf("schedule log: %+v %v", log, err)
	}
	r2 := h.s.runner() // a restart in the same hour
	r2.Now = r.Now
	r2.TickOnce(ctx)
	if n := len(jobRows(t, h)); n != 1 {
		t.Fatalf("a restart in the same hour ran again: %d jobs", n)
	}
	now = now.Add(5 * time.Hour)
	r2.TickOnce(ctx)
	if js := jobRows(t, h); len(js) != 2 || js[1].key != "housekeeping@2026-12-21T18:00:00Z" {
		t.Fatalf("after 5 hours: %+v", js)
	}
}

// TestJobsFitTheLease: goweb jobs never renews a lease, so a run, bounded by its own timeout,
// must end well before the lease takes it as dead and runs it again.
func TestJobsFitTheLease(t *testing.T) {
	if housekeepingTimeout+15*time.Minute > jobsLease {
		t.Fatalf("housekeepingTimeout %v (+ margin) does not fit in jobsLease %v", housekeepingTimeout, jobsLease)
	}
	h := newHarness(t)
	r := h.s.runner()
	if r.Lease != jobsLease || r.Tick != jobsTick {
		t.Errorf("runner lease %v tick %v", r.Lease, r.Tick)
	}
	if err := r.Default.Validate(); err != nil {
		t.Errorf("default schedule: %v", err)
	}
}

// TestUpgradeFrom143: a database 1.4.3 migrated (ajuda-1..3 only) opens with 1.5.0's schema,
// keeping its rows and gaining the config and jobs tables.
func TestUpgradeFrom143(t *testing.T) {
	dsn := testDB(t)
	db, err := pgkit.Open(dsn, pgkit.Options{}, migrations...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO staff (acct, name) VALUES ('ana', 'Ana')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := openStore(dsn)
	if err != nil {
		t.Fatalf("1.5.0 on a 1.4.3 database: %v", err)
	}
	defer st.db.Close()
	var name string
	if err := st.db.QueryRow(`SELECT name FROM staff WHERE acct = 'ana'`).Scan(&name); err != nil || name != "Ana" {
		t.Fatalf("1.4.3's rows: %q %v", name, err)
	}
	for _, table := range []string{"confkit_last_good", "jobs", "jobs_meta", "settings", "settings_log"} {
		if _, err := st.db.Exec(`SELECT 1 FROM ` + table + ` LIMIT 1`); err != nil {
			t.Errorf("table %s: %v", table, err)
		}
	}
	if last, err := st.lastJob(context.Background(), jobHousekeeping); err != nil || !last.IsZero() {
		t.Errorf("lastJob on a new queue: %v %v", last, err)
	}
}
