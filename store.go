package main

// ajuda's own data, in PostgreSQL (pg-kuma, database ajuda). FreeScout keeps the conversations;
// this keeps only what FreeScout has no place for (decision 0002):
//   - requests: what the form collected that only the team sees (IP, Mastodon, WhatsApp, origin),
//     by FreeScout conversation id;
//   - staff: each team member, their FreeScout user and whether they want DMs;
//   - audit: who did what in the panel.
// Everything here follows the 1-year retention (jobs.go).

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log"
	"slices"
	"sort"
	"time"

	"gitlab.gutocarvalho.net/open/base/goweb/confkit"
	"gitlab.gutocarvalho.net/open/base/goweb/jobs"
	"gitlab.gutocarvalho.net/open/base/goweb/pgkit"
)

var migrations = []pgkit.Migration{{Name: "ajuda-1", SQL: `
CREATE TABLE requests (
  conv_id    integer PRIMARY KEY,
  form_id    text NOT NULL UNIQUE,
  box        text NOT NULL,
  category   text NOT NULL,
  service    text NOT NULL DEFAULT '',
  lang       text NOT NULL DEFAULT 'pt',
  ip         text NOT NULL DEFAULT '',
  mastodon   text NOT NULL DEFAULT '',
  whatsapp   text NOT NULL DEFAULT '',
  origin     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL
);
CREATE TABLE staff (
  acct        text PRIMARY KEY,
  name        text NOT NULL DEFAULT '',
  role        text NOT NULL DEFAULT '',
  email       text NOT NULL DEFAULT '',
  fs_user_id  integer,
  dm_off      boolean NOT NULL DEFAULT false,
  active      boolean NOT NULL DEFAULT true,
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE audit (
  id        bigserial PRIMARY KEY,
  at        timestamptz NOT NULL DEFAULT now(),
  acct      text NOT NULL,
  conv_id   integer NOT NULL,
  action    text NOT NULL,
  detail    text NOT NULL DEFAULT ''
);
CREATE INDEX audit_conv ON audit (conv_id, at);
CREATE INDEX audit_at ON audit (at);
`}, {Name: "ajuda-2", SQL: `
-- where a change came from: api:<token id> for the API, empty for the panel and the jobs
ALTER TABLE audit ADD COLUMN via text NOT NULL DEFAULT '';
`}, {Name: "ajuda-3", SQL: `
-- when the team list last synced with bolha.us (staff.go staleAfter): kept here so a restart
-- doesn't restart the clock
CREATE TABLE sync_state (
  name text PRIMARY KEY,
  at   timestamptz NOT NULL
);
`}}

// schema is the order the steps run in: ajuda's (ajuda-1..3, all 1.4.x had), then, from 1.5.0,
// goweb-confkit-1 (the last good ajuda.yaml, one row; it holds no secret, only settings and
// variable names) and goweb-jobs-1 (the housekeeping schedule and queue: settings, settings_log,
// jobs, jobs_meta; decision 0011). Steps only append: a new step goes at the end, never in
// between, and a released one is never edited.
var schema = slices.Concat(migrations, confkit.PostgresMigrations, jobs.PostgresMigrations)

type store struct {
	db   *sql.DB
	jobs *jobs.Store // the housekeeping schedule and queue (goweb jobs)
}

func openStore(dsn string) (*store, error) {
	db, err := pgkit.Open(dsn, pgkit.Options{}, schema...)
	if err != nil {
		return nil, err
	}
	return &store{db: db, jobs: &jobs.Store{DB: db}}, nil
}

// requestMeta is the private part of a request made through the form.
type requestMeta struct {
	ConvID    int
	FormID    string
	Box       box
	Category  string
	Service   string
	Lang      string
	IP        string
	Mastodon  string
	WhatsApp  string
	Origin    string
	CreatedAt time.Time
}

// saveRequest is idempotent on form_id: a spool retry after a crash between "created in
// FreeScout" and "saved here" doesn't duplicate.
func (s *store) saveRequest(ctx context.Context, m requestMeta) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO requests
	  (conv_id, form_id, box, category, service, lang, ip, mastodon, whatsapp, origin, created_at)
	  VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
	  ON CONFLICT (form_id) DO NOTHING`,
		m.ConvID, m.FormID, string(m.Box), m.Category, m.Service, m.Lang, m.IP, m.Mastodon, m.WhatsApp, m.Origin, m.CreatedAt)
	return err
}

// convForForm says whether a form request already became a conversation (spool retries).
func (s *store) convForForm(ctx context.Context, formID string) (int, bool, error) {
	var id int
	err := s.db.QueryRowContext(ctx, `SELECT conv_id FROM requests WHERE form_id=$1`, formID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

func (s *store) request(ctx context.Context, conv int) (*requestMeta, error) {
	var m requestMeta
	var b string
	err := s.db.QueryRowContext(ctx, `SELECT conv_id, form_id, box, category, service, lang, ip,
	  mastodon, whatsapp, origin, created_at FROM requests WHERE conv_id=$1`, conv).
		Scan(&m.ConvID, &m.FormID, &b, &m.Category, &m.Service, &m.Lang, &m.IP, &m.Mastodon, &m.WhatsApp, &m.Origin, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // a conversation that came by e-mail has no form data
	}
	m.Box = box(b)
	return &m, err
}

// requestsFor is the form data of several conversations at once (the queue), by conversation id.
func (s *store) requestsFor(ctx context.Context, convs []int) (map[int]requestMeta, error) {
	out := map[int]requestMeta{}
	if len(convs) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT conv_id, category, mastodon FROM requests WHERE conv_id = ANY($1)`, convs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m requestMeta
		if err := rows.Scan(&m.ConvID, &m.Category, &m.Mastodon); err != nil {
			return nil, err
		}
		out[m.ConvID] = m
	}
	return out, rows.Err()
}

type staffRow struct {
	Acct     string
	Name     string
	Role     string
	Email    string
	FSUserID int
	DMOff    bool
	Active   bool
}

func (s *store) staff(ctx context.Context, acct string) (*staffRow, error) {
	var r staffRow
	var fs sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT acct, name, role, email, fs_user_id, dm_off, active FROM staff WHERE acct=$1`, acct).
		Scan(&r.Acct, &r.Name, &r.Role, &r.Email, &fs, &r.DMOff, &r.Active)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.FSUserID = int(fs.Int64)
	return &r, err
}

func (s *store) allStaff(ctx context.Context) ([]staffRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT acct, name, role, email, fs_user_id, dm_off, active FROM staff ORDER BY acct`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []staffRow
	for rows.Next() {
		var r staffRow
		var fs sql.NullInt64
		if err := rows.Scan(&r.Acct, &r.Name, &r.Role, &r.Email, &fs, &r.DMOff, &r.Active); err != nil {
			return nil, err
		}
		r.FSUserID = int(fs.Int64)
		out = append(out, r)
	}
	return out, rows.Err()
}

// syncStaff records the team as the instance lists it: everyone listed is active with their
// current role and e-mail; whoever is no longer listed becomes inactive (kept, with their
// FreeScout user, so the history keeps their name). DM preferences survive. It returns who was
// active and is no longer listed, so their sessions can end (refreshStaff).
func (s *store) syncStaff(ctx context.Context, team []member) (left []string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // after Commit it is a no-op
	rows, err := tx.QueryContext(ctx, `UPDATE staff SET active=false WHERE active RETURNING acct`)
	if err != nil {
		return nil, err
	}
	was := map[string]bool{}
	for rows.Next() {
		var acct string
		if err := rows.Scan(&acct); err != nil {
			rows.Close()
			return nil, err
		}
		was[acct] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sync_state (name, at) VALUES ('staff', now())
	  ON CONFLICT (name) DO UPDATE SET at=EXCLUDED.at`); err != nil {
		return nil, err
	}
	for _, m := range team {
		if _, err := tx.ExecContext(ctx, `INSERT INTO staff (acct, name, role, email, active, updated_at)
		  VALUES ($1,$2,$3,$4,true,now())
		  ON CONFLICT (acct) DO UPDATE SET name=EXCLUDED.name, role=EXCLUDED.role, email=EXCLUDED.email,
		  active=true, updated_at=now()`, m.Acct, m.Name, m.Role, m.Email); err != nil {
			return nil, err
		}
		delete(was, m.Acct)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for acct := range was {
		left = append(left, acct)
	}
	sort.Strings(left)
	return left, nil
}

// staffSyncedAt is when the team list last synced (zero if never).
func (s *store) staffSyncedAt(ctx context.Context) (time.Time, error) {
	var at time.Time
	err := s.db.QueryRowContext(ctx, `SELECT at FROM sync_state WHERE name='staff'`).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return at, err
}

// syncOne adds one member who signed in without being in the directory yet; an existing row
// keeps what the directory wrote.
func (s *store) syncOne(ctx context.Context, m member) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO staff (acct, name, role, email) VALUES ($1,$2,$3,$4)
	  ON CONFLICT (acct) DO NOTHING`, m.Acct, m.Name, m.Role, m.Email)
	return err
}

func (s *store) setFSUser(ctx context.Context, acct string, id int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE staff SET fs_user_id=$2 WHERE acct=$1`, acct, id)
	return err
}

// acctForFSUser maps a FreeScout user back to the team member (for assignee names and webhooks).
func (s *store) acctForFSUser(ctx context.Context, id int) (string, error) {
	var acct string
	err := s.db.QueryRowContext(ctx, `SELECT acct FROM staff WHERE fs_user_id=$1`, id).Scan(&acct)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return acct, err
}

func (s *store) setDMOff(ctx context.Context, acct string, off bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE staff SET dm_off=$2 WHERE acct=$1`, acct, off)
	return err
}

// audit records a change; via is api:<token id> for the API, empty for the panel and the jobs.
func (s *store) audit(ctx context.Context, acct, via string, conv int, action, detail string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit (acct, via, conv_id, action, detail) VALUES ($1,$2,$3,$4,$5)`, acct, via, conv, action, detail)
	return err
}

type auditRow struct {
	At     time.Time
	Acct   string
	Via    string
	Action string
	Detail string
}

func (s *store) auditFor(ctx context.Context, conv int) ([]auditRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT at, acct, via, action, detail FROM audit WHERE conv_id=$1 ORDER BY at, id`, conv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.At, &r.Acct, &r.Via, &r.Action, &r.Detail); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// forgetConversation removes what ajuda kept about a conversation (retention).
func (s *store) forgetConversation(ctx context.Context, conv int) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM requests WHERE conv_id=$1`, conv); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM audit WHERE conv_id=$1`, conv)
	return err
}

// pruneAudit drops audit lines older than the retention, whatever their conversation.
func (s *store) pruneAudit(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM audit WHERE at < $1`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *store) ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// lastJob is when a job of the kind was last queued for (zero: never), the Runner's LastRun.
// The queue's own record: ajuda has no other.
func (s *store) lastJob(ctx context.Context, kind string) (time.Time, error) {
	var at sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT max(run_at) FROM jobs WHERE kind = $1`, kind).Scan(&at)
	return at.Time, err
}

// housekeepingLock is the PostgreSQL advisory lock key of the housekeeping (autoclose and
// retention): "ajuda-hk" as a number. Only one instance runs it at a time. 1.4.x's hourly ticker
// takes the same key, so the job keeps it while an old container may overlap a deploy
// (decision 0011).
const housekeepingLock int64 = 0x616a7564612d686b

// tryLock takes a session advisory lock on its own connection, without waiting. ok is false
// when another instance holds it. The lock goes with the connection, so a process that dies
// mid-run frees it; release unlocks and returns the connection to the pool.
func (s *store) tryLock(ctx context.Context, key int64) (release func(), ok bool, err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil || !ok {
		conn.Close()
		return nil, false, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
			// never hand a connection that may still hold the lock back to the pool
			log.Printf("unlock %d: %v; connection dropped", key, err)
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		conn.Close()
	}, true, nil
}
