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

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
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
	mu       sync.Mutex // one lookup at a time
}

// teamSource is the sign-in provider whose accounts the team list names (bolha.us, Mastodon).
// Only a session from it reaches the panel, and only a token owned by one of its accounts acts
// as a member: another provider's "bia" is not the team's bia.
const teamSource = "mastodon"

// staleAfter: with no successful sync for this long (kept in the database, so restarts don't
// reset it), personal tokens pause (the list may still
// name someone bolha.us removed) and the team is told once. The panel keeps working: it caps
// the session's role by the same list, and locking the team out while bolha.us is down would
// hurt more than it protects.
const staleAfter = 2 * time.Hour

var localHandle = regexp.MustCompile(`^[a-z0-9_]{1,30}$`)

// members asks bolha.us for the team, every time: no cache, so the 30-minute job really looks
// again and a removal shows within one period (decision 0005). With no token configured it
// returns nothing (loadConfig requires one).
func (d *directory) members(ctx context.Context) ([]member, error) {
	if d == nil || d.token == "" {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fetch(ctx)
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

// refreshStaff keeps the staff table in step with the instance (the job, every 30 minutes, and
// a sign-in not on the list, once a minute at most). After a successful sync it ends the panel
// sessions and deletes the personal tokens of whoever is no longer on the list; after a failure
// it checks staleness.
func (s *server) refreshStaff(ctx context.Context) {
	team, err := s.dir.members(ctx)
	if err == nil && len(team) == 0 {
		return // no lookup token
	}
	var left []string
	if err == nil {
		left, err = s.store.syncStaff(ctx, team)
	}
	if err != nil {
		log.Printf("staff: %v", err)
		s.alertIfStale(ctx)
		return
	}
	s.setStaffSynced(time.Now())
	for _, acct := range left {
		s.endSessions(acct)
	}
	s.revokeLeftTokens(ctx)
}

// endSessions ends every panel session a member holds (goweb RevokeSessions), so one taken off
// the team list is out at once and coming back later does not revive an old cookie. onTeam
// already refuses them while they are off the list; this keeps their sessions from outliving
// it. Called on the change (syncStaff's left), not on every sync: each call keeps an entry in
// sessions.json for another SessionTTL.
func (s *server) endSessions(acct string) {
	if err := s.auth.RevokeSessions(teamSource + ":" + acct); err != nil {
		log.Printf("staff: sessions of %s ended in memory only: %v", acct, err)
		return
	}
	log.Printf("staff: %s left the team list, sessions ended", acct)
}

func (s *server) setStaffSynced(t time.Time) {
	s.staffMu.Lock()
	defer s.staffMu.Unlock()
	s.staffSynced, s.staleAlerted = t, false
}

// staffStale: the team list has not been synced for staleAfter.
func (s *server) staffStale() bool {
	s.staffMu.Lock()
	defer s.staffMu.Unlock()
	return time.Since(s.staffSynced) > staleAfter
}

// alertIfStale tells the team once (until the next good sync) that the list is stale.
func (s *server) alertIfStale(ctx context.Context) {
	s.staffMu.Lock()
	since := s.staffSynced
	send := time.Since(since) > staleAfter && !s.staleAlerted
	if send {
		s.staleAlerted = true
	}
	s.staffMu.Unlock()
	if send {
		s.alert(ctx, "lista da equipe desatualizada", fmt.Sprintf(
			"A lista da equipe não é atualizada pelo bolha.us desde %s (o token de consulta ou o bolha.us estão fora?). Enquanto isso os tokens pessoais da API estão suspensos; o painel segue funcionando com a última lista. Tudo volta sozinho na próxima atualização que der certo.",
			since.In(time.Local).Format("02/01 15:04")))
	}
}

// revokeLeftTokens deletes every personal token whose member is not active on the team list, so
// coming back later does not revive an old token. A sweep, not a hook on the change: it also
// catches a crash between the sync and the tokens file, and members who left before 1.4.0.
func (s *server) revokeLeftTokens(ctx context.Context) {
	toks, err := s.tokens.List()
	if err != nil {
		log.Printf("staff: tokens: %v", err)
		return
	}
	for _, tok := range toks {
		acct, ok := ownerAcct(tok.Owner)
		if !ok {
			continue
		}
		row, err := s.store.staff(ctx, acct)
		if err != nil {
			log.Printf("staff: tokens of %s: %v", acct, err)
			continue
		}
		if row == nil || !row.Active {
			if err := s.tokens.Revoke(tok.ID); err != nil {
				log.Printf("staff: revoke %s of %s: %v", tok.ID, acct, err)
				continue
			}
			log.Printf("staff: %s left the team list, token %s deleted", acct, tok.ID)
			s.endSessions(acct) // pairs with the token: also covers a crash between the sync and here
		}
	}
}

// teamRoleMap is the role map of the team's sign-in provider: who may sign in (AJUDA_ROLES).
func teamRoleMap(c auth.Config) auth.RoleMap {
	ps := c.Providers
	if c.Provider != nil {
		ps = append([]auth.Provider{c.Provider}, ps...)
	}
	for _, p := range ps {
		if m, ok := p.(*auth.Mastodon); ok && (m.ID == "" || m.ID == teamSource) {
			if len(m.Roles) > 0 {
				return m.Roles
			}
			return c.Roles
		}
	}
	return nil
}

// teamRole is a staff row's role if it counts: active, and a role the sign-in lets in. A member
// moved on bolha.us to a role outside AJUDA_ROLES loses the panel and the API, as they would at
// their next sign-in.
func (s *server) teamRole(row *staffRow) string {
	if row == nil || !row.Active || row.Role == "" || s.teamRoles.Level(row.Role) == auth.None {
		return ""
	}
	return row.Role
}
