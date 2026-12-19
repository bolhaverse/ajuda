package main

// The team. Who is on it comes from bolha.us: the accounts holding the roles that review in
// aprova (AJUDA_STAFF_ROLE_IDS), listed through the admin API with a read-only token
// (admin:read:accounts). That list gives each member's role name and e-mail, which the sign-in
// (scope profile) does not.
//
// Each member acts in FreeScout through a FreeScout user of their own, so replies and notes
// carry their name and FreeScout's history is the audit trail (decision 0002). Those users have
// no password, an address under the reserved .invalid domain (FreeScout can never mail anyone
// with it) and the administrator role, so they can be assigned in any mailbox: who sees what
// is decided by ajuda (policy.go). FreeScout's API can't set the role or drop the default
// notification subscriptions, so ajuda does those two things with a narrow database grant on
// FreeScout's database (UPDATE of users.role, DELETE on subscriptions; infra-config/freescout).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// member is one team member as the instance lists them.
type member struct {
	Acct  string // local username, lowercase
	Name  string
	Role  string // role name, e.g. Protetores
	Email string
}

type directory struct {
	instance string
	token    string
	roleIDs  []int
	client   *http.Client

	mu      sync.Mutex
	team    []member
	fetched time.Time
}

const directoryTTL = 30 * time.Minute

var localHandle = regexp.MustCompile(`^[a-z0-9_]{1,30}$`)

// members returns the team, from a cache of 30 minutes. With no token configured it returns
// nothing (the panel still works; notifications then reach only who signed in before).
func (d *directory) members(ctx context.Context) ([]member, error) {
	if d == nil || d.token == "" {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.team != nil && time.Since(d.fetched) < directoryTTL {
		return d.team, nil
	}
	team, err := d.fetch(ctx)
	if err != nil {
		if d.team != nil {
			log.Printf("staff: lookup failed, keeping the last list: %v", err)
			return d.team, nil
		}
		return nil, err
	}
	d.team, d.fetched = team, time.Now()
	return team, nil
}

type adminAccount struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Role     *struct {
		ID   json.RawMessage `json:"id"`
		Name string          `json:"name"`
	} `json:"role"`
	Account struct {
		DisplayName string `json:"display_name"`
	} `json:"account"`
}

func (d *directory) fetch(ctx context.Context) ([]member, error) {
	q := url.Values{"origin": {"local"}, "status": {"active"}, "limit": {"200"}}
	for _, id := range d.roleIDs {
		q.Add("role_ids[]", strconv.Itoa(id))
	}
	base, err := url.Parse(d.instance)
	if err != nil {
		return nil, err
	}
	next := strings.TrimRight(d.instance, "/") + "/api/v2/admin/accounts?" + q.Encode()
	var team []member
	for page := 0; next != "" && page < 20; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+d.token)
		resp, err := d.client.Do(req)
		if err != nil {
			return nil, err
		}
		var list []adminAccount
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("staff lookup: status %d", resp.StatusCode)
		}
		if err != nil {
			return nil, fmt.Errorf("staff lookup: %w", err)
		}
		for _, a := range list {
			h := strings.ToLower(a.Username)
			if a.Role == nil || !localHandle.MatchString(h) {
				continue
			}
			id, err := strconv.Atoi(strings.Trim(string(a.Role.ID), `"`))
			if err != nil || !containsInt(d.roleIDs, id) {
				continue
			}
			team = append(team, member{Acct: h, Name: oneLine(a.Account.DisplayName, 80), Role: a.Role.Name, Email: strings.TrimSpace(a.Email)})
		}
		next = ""
		if u, ok := nextLink(resp.Header.Get("Link")); ok {
			if nu, err := url.Parse(u); err == nil && nu.Scheme == base.Scheme && nu.Host == base.Host {
				next = u
			}
		}
	}
	if len(team) == 0 {
		return nil, errors.New("staff lookup: nobody holds the roles")
	}
	return team, nil
}

var linkNext = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="next"`)

func nextLink(h string) (string, bool) {
	m := linkNext.FindStringSubmatch(h)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// fsdb is the narrow grant on FreeScout's own database.
type fsdb struct{ db *sql.DB }

// promote makes a FreeScout user an administrator (role 2) and removes its notification
// subscriptions, so FreeScout never e-mails team members itself (ajuda does, notify.go).
func (f *fsdb) promote(ctx context.Context, id int) error {
	if f == nil || f.db == nil {
		return errors.New("no FreeScout database grant (AJUDA_FREESCOUT_DB)")
	}
	if _, err := f.db.ExecContext(ctx, `UPDATE users SET role=2 WHERE id=$1 AND role<>2`, id); err != nil {
		return err
	}
	_, err := f.db.ExecContext(ctx, `DELETE FROM subscriptions WHERE user_id=$1`, id)
	return err
}

// fsAddress is the address of a member's FreeScout user: reserved .invalid domain (RFC 2606),
// so nothing FreeScout sends can reach a person.
func fsAddress(acct string) string { return acct + "@equipe.ajuda.invalid" }

// ensureFSUser returns the member's FreeScout user id, creating and promoting the user the
// first time. Safe to call on every action: after the first time it is one database read.
func (s *server) ensureFSUser(ctx context.Context, acct, name string) (int, error) {
	row, err := s.store.staff(ctx, acct)
	if err != nil {
		return 0, err
	}
	if row != nil && row.FSUserID > 0 {
		return row.FSUserID, nil
	}
	if row == nil {
		// signed in before the directory listed them (or no lookup token): keep a row anyway
		if err := s.store.syncOne(ctx, member{Acct: acct, Name: name}); err != nil {
			return 0, err
		}
	}
	addr := fsAddress(acct)
	u, err := s.fs.userByEmail(ctx, addr)
	if errors.Is(err, errNotFound) {
		first, last := splitName(name, acct)
		if err := s.fs.createUser(ctx, first, last, addr); err != nil {
			log.Printf("staff: create FreeScout user for %s answered: %v (checking anyway)", acct, err)
		}
		u, err = s.fs.userByEmail(ctx, addr)
	}
	if err != nil {
		return 0, fmt.Errorf("FreeScout user for %s: %w", acct, err)
	}
	if err := s.fsdb.promote(ctx, u.ID); err != nil {
		return 0, fmt.Errorf("promote FreeScout user for %s: %w", acct, err)
	}
	if err := s.store.setFSUser(ctx, acct, u.ID); err != nil {
		return 0, err
	}
	return u.ID, nil
}

func splitName(name, acct string) (string, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return acct, "(bolha.us)"
	}
	first, last, _ := strings.Cut(name, " ")
	if last == "" {
		last = "@" + acct
	}
	return first, last
}

// refreshStaff keeps the staff table in step with the instance (called by a job).
func (s *server) refreshStaff(ctx context.Context) {
	team, err := s.dir.members(ctx)
	if err != nil {
		log.Printf("staff: %v", err)
		return
	}
	if len(team) == 0 {
		return
	}
	if err := s.store.syncStaff(ctx, team); err != nil {
		log.Printf("staff: sync: %v", err)
	}
}
