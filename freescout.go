package main

// The FreeScout API, the part of it ajuda uses. FreeScout is the hidden engine (decision 0002):
// it keeps the conversations, the mailbox (IMAP/SMTP), the history, the status and the assignee.
// Only ajuda talks to it, over the internal docker network, with one system key. That key sees
// every mailbox, so who may see what is decided here (policy.go), never by FreeScout.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// fsError is an answer from FreeScout that was not a success.
type fsError struct {
	status int
	msg    string
}

func (e *fsError) Error() string { return fmt.Sprintf("%s (status %d)", e.msg, e.status) }

// FreeScout status names, as the API spells them.
const (
	statusActive  = "active"  // waiting on the team
	statusPending = "pending" // waiting on the person who asked
	statusClosed  = "closed"
	statusSpam    = "spam"
)

var errNotFound = errors.New("freescout: not found")

type freescout struct {
	base   string // http://freescout (no trailing slash, no /api)
	key    string
	client *http.Client
}

func newFreescout(base, key string) *freescout {
	return &freescout{base: strings.TrimRight(base, "/"), key: key, client: &http.Client{Timeout: 15 * time.Second}}
}

// fsPerson is a customer or a user as FreeScout embeds them.
type fsPerson struct {
	ID        int    `json:"id"`
	Type      string `json:"type"` // "customer" | "user"
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	Email     string `json:"email"`
}

func (p *fsPerson) name() string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.FirstName + " " + p.LastName)
}

type fsThread struct {
	ID        int       `json:"id"`
	Type      string    `json:"type"` // customer | message | note | lineitem
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy *fsPerson `json:"createdBy"`
	Action    struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"action"`
	AssignedTo *fsPerson `json:"assignedTo"`
}

type fsConversation struct {
	ID            int       `json:"id"`
	Number        int       `json:"number"`
	Status        string    `json:"status"`
	State         string    `json:"state"`
	Subject       string    `json:"subject"`
	Preview       string    `json:"preview"`
	MailboxID     int       `json:"mailboxId"`
	Assignee      *fsPerson `json:"assignee"`
	Customer      *fsPerson `json:"customer"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	UserUpdatedAt time.Time `json:"userUpdatedAt"`
	ClosedAt      time.Time `json:"closedAt"`
	Waiting       struct {
		Time            time.Time `json:"time"`
		LatestReplyFrom string    `json:"latestReplyFrom"` // customer | user
	} `json:"customerWaitingSince"`
	Embedded struct {
		Threads []fsThread `json:"threads"`
	} `json:"_embedded"`
}

// UnmarshalJSON accepts FreeScout's null dates.
func (c *fsConversation) UnmarshalJSON(b []byte) error {
	type plain fsConversation
	var raw struct {
		plain
		ClosedAt any `json:"closedAt"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*c = fsConversation(raw.plain)
	if s, ok := raw.ClosedAt.(string); ok {
		c.ClosedAt, _ = time.Parse(time.RFC3339, s)
	}
	return nil
}

func (f *freescout) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	// base is AJUDA_FREESCOUT_URL (config); path is built here from integers and escaped values
	req, err := http.NewRequestWithContext(ctx, method, f.base+"/api"+path, body) // #nosec G704 -- see above
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-FreeScout-API-Key", f.key)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.client.Do(req) // #nosec G704 -- the configured FreeScout only
	if err != nil {
		return 0, fmt.Errorf("freescout %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("freescout %s %s: %w", method, path, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return resp.StatusCode, errNotFound
	}
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, &fsError{status: resp.StatusCode, msg: fmt.Sprintf("freescout %s %s: %s", method, path, snippet(data))}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("freescout %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// snippet keeps a short, single-line piece of an error body for the log (never for a page).
func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// newConversation is what the form sends. The text is plain; FreeScout stores HTML, so it is
// escaped and its line breaks kept.
type newConversation struct {
	MailboxID int
	Subject   string
	Name      string
	Email     string
	Text      string
	// for requests brought from the 0.x form (import.go): FreeScout sends no e-mail and no
	// notification for an imported conversation, which keeps its old date and status
	Imported  bool
	Status    string    // statusActive when empty
	CreatedAt time.Time // now when zero
}

// createConversation opens a conversation as if the person had written to the mailbox, and
// returns its id. FreeScout answers 201 with a Resource-ID header and an empty body.
func (f *freescout) createConversation(ctx context.Context, n newConversation) (int, error) {
	first, last, _ := strings.Cut(n.Name, " ")
	threads := []map[string]any{{
		"type": "customer", "text": textToHTML(n.Text),
		"customer": map[string]any{"email": n.Email},
	}}
	status := n.Status
	if status == "" {
		status = statusActive
	}
	// The note with what only the team sees (IP, contacts) is not stored in FreeScout: it lives in
	// ajuda's own table (store.go), so the 1-year retention covers it in one place.
	in := map[string]any{
		"type": "email", "mailboxId": n.MailboxID, "subject": n.Subject, "status": status,
		"customer": map[string]any{"email": n.Email, "firstName": first, "lastName": last},
		"threads":  threads,
	}
	if n.Imported {
		in["imported"] = true
	}
	if !n.CreatedAt.IsZero() {
		at := n.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")
		in["createdAt"] = at
		threads[0]["createdAt"] = at
		if n.Imported && status == statusClosed {
			in["closedAt"] = at // FreeScout reads it only on imported conversations
		}
	}
	req, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, f.base+"/api/conversations", bytes.NewReader(req))
	if err != nil {
		return 0, err
	}
	hreq.Header.Set("X-FreeScout-API-Key", f.key)
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	resp, err := f.client.Do(hreq)
	if err != nil {
		return 0, fmt.Errorf("freescout create: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return 0, &fsError{status: resp.StatusCode, msg: "freescout create: " + snippet(data)}
	}
	id, err := strconv.Atoi(resp.Header.Get("Resource-ID"))
	if err != nil {
		var c fsConversation
		if json.Unmarshal(data, &c) == nil && c.ID > 0 {
			return c.ID, nil
		}
		return 0, errors.New("freescout create: no Resource-ID")
	}
	return id, nil
}

func (f *freescout) conversation(ctx context.Context, id int) (*fsConversation, error) {
	var c fsConversation
	if _, err := f.do(ctx, http.MethodGet, "/conversations/"+strconv.Itoa(id)+"?embed=threads", nil, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// listFilter narrows listConversations. Zero values mean "any".
type listFilter struct {
	MailboxID     int
	Statuses      []string
	AssignedTo    int
	UpdatedBefore time.Time // filtered here: the API only has updatedSince
	Page          int
	PageSize      int
}

type fsPage struct {
	Size          int `json:"size"`
	TotalElements int `json:"totalElements"`
	TotalPages    int `json:"totalPages"`
	Number        int `json:"number"`
}

func (f *freescout) listConversations(ctx context.Context, lf listFilter) ([]fsConversation, fsPage, error) {
	q := url.Values{"sortField": {"updatedAt"}, "sortOrder": {"desc"}}
	if lf.MailboxID > 0 {
		q.Set("mailboxId", strconv.Itoa(lf.MailboxID))
	}
	if len(lf.Statuses) > 0 {
		q.Set("status", strings.Join(lf.Statuses, ","))
	}
	if lf.AssignedTo > 0 {
		q.Set("assignedTo", strconv.Itoa(lf.AssignedTo))
	}
	if lf.Page > 0 {
		q.Set("page", strconv.Itoa(lf.Page))
	}
	if lf.PageSize > 0 {
		q.Set("pageSize", strconv.Itoa(lf.PageSize))
	}
	var out struct {
		Embedded struct {
			Conversations []fsConversation `json:"conversations"`
		} `json:"_embedded"`
		Page fsPage `json:"page"`
	}
	if _, err := f.do(ctx, http.MethodGet, "/conversations?"+q.Encode(), nil, &out); err != nil {
		return nil, fsPage{}, err
	}
	list := out.Embedded.Conversations
	if !lf.UpdatedBefore.IsZero() {
		kept := list[:0]
		for _, c := range list {
			if c.UpdatedAt.Before(lf.UpdatedBefore) {
				kept = append(kept, c)
			}
		}
		list = kept
	}
	return list, out.Page, nil
}

// listConversationsAsc: the first page of one mailbox and status, least recently updated first
// (retention walks from the oldest).
func (f *freescout) listConversationsAsc(ctx context.Context, mailbox int, status string, size int) ([]fsConversation, fsPage, error) {
	q := url.Values{"sortField": {"updatedAt"}, "sortOrder": {"asc"}, "mailboxId": {strconv.Itoa(mailbox)},
		"status": {status}, "pageSize": {strconv.Itoa(size)}}
	var out struct {
		Embedded struct {
			Conversations []fsConversation `json:"conversations"`
		} `json:"_embedded"`
		Page fsPage `json:"page"`
	}
	if _, err := f.do(ctx, http.MethodGet, "/conversations?"+q.Encode(), nil, &out); err != nil {
		return nil, fsPage{}, err
	}
	return out.Embedded.Conversations, out.Page, nil
}

// reply sends a message to the person who asked, in the name of a team member (byUser), and
// sets the conversation's status in the same step (pending = waiting on them).
func (f *freescout) reply(ctx context.Context, conv, user int, text, status string) error {
	in := map[string]any{"type": "message", "text": textToHTML(text), "user": user}
	if status != "" {
		in["status"] = status
	}
	_, err := f.do(ctx, http.MethodPost, "/conversations/"+strconv.Itoa(conv)+"/threads", in, nil)
	return err
}

// addNote adds an internal note (never sent to the person who asked).
func (f *freescout) addNote(ctx context.Context, conv, user int, text string) error {
	_, err := f.do(ctx, http.MethodPost, "/conversations/"+strconv.Itoa(conv)+"/threads",
		map[string]any{"type": "note", "text": textToHTML(text), "user": user}, nil)
	return err
}

// update changes status, assignee or mailbox. FreeScout needs byUser for any of them; the
// user must be able to reach the mailbox (team members are FreeScout administrators, staff.go).
// assignTo -1 leaves the assignee alone, 0 unassigns.
func (f *freescout) update(ctx context.Context, conv, byUser int, status string, assignTo, mailbox int) error {
	in := map[string]any{"byUser": byUser}
	if status != "" {
		in["status"] = status
	}
	if assignTo >= 0 {
		in["assignTo"] = assignTo
	}
	if mailbox > 0 {
		in["mailboxId"] = mailbox
	}
	_, err := f.do(ctx, http.MethodPut, "/conversations/"+strconv.Itoa(conv), in, nil)
	return err
}

func (f *freescout) deleteConversation(ctx context.Context, conv int) error {
	_, err := f.do(ctx, http.MethodDelete, "/conversations/"+strconv.Itoa(conv), nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

type fsUser struct {
	ID        int    `json:"id"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	Email     string `json:"email"`
	Role      string `json:"role"`
}

func (f *freescout) userByEmail(ctx context.Context, email string) (*fsUser, error) {
	var out struct {
		Embedded struct {
			Users []fsUser `json:"users"`
		} `json:"_embedded"`
	}
	if _, err := f.do(ctx, http.MethodGet, "/users?email="+url.QueryEscape(email), nil, &out); err != nil {
		return nil, err
	}
	for _, u := range out.Embedded.Users {
		if strings.EqualFold(u.Email, email) {
			return &u, nil
		}
	}
	return nil, errNotFound
}

// createUser makes a FreeScout user with no password (nobody signs in to FreeScout). On PHP 8.5
// FreeScout answers 500 after creating it ("null as array offset"), so the caller always looks
// the user up by e-mail afterwards instead of trusting the answer.
func (f *freescout) createUser(ctx context.Context, first, last, email string) error {
	_, err := f.do(ctx, http.MethodPost, "/users", map[string]any{
		"firstName": first, "lastName": last, "email": email, "role": "user",
	}, nil)
	return err
}
