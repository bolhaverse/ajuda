package main

// Outbound messages. Three transports, all optional (a missing one is logged at start):
//   - e-mail to team members (mandatory for them, requirements of 2026-12-19), sent from a
//     sender that is NOT the ajuda@ mailbox: a reply or a bounce to it must never become a
//     conversation (AJUDA_SMTP_FROM, e.g. avisos@bolha.us);
//   - Mastodon DM from @ajuda: to team members who did not turn DMs off, and to the person who
//     asked when they gave a Mastodon handle (together with FreeScout's own e-mail reply);
//   - Mattermost webhook: only for the general box (restricted complaints never go to a channel).
// Free text that a requester typed is defanged everywhere: no @mention can reach anyone.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"strings"
	"time"
)

type mailer struct {
	host, port, user, password, from string
}

// send writes one plain-text message to one address. Only the subject and body carry text
// from users; the subject is Q-encoded and the body quoted-printable with CRLF only.
func (m *mailer) send(ctx context.Context, to, subject, body, msgID string) error {
	if m == nil {
		return errors.New("e-mail not configured")
	}
	if _, err := mail.ParseAddress(to); err != nil {
		return fmt.Errorf("bad address")
	}
	msg := "From: " + m.from + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", oneLine(subject, 200)) + "\r\n" +
		"Date: " + time.Now().Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: <" + msgID + "@ajuda.bolha.us>\r\n" +
		"Auto-Submitted: auto-generated\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" + qp(body)
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(m.host, m.port))
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err := c.StartTLS(&tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS13}); err != nil {
		return err
	}
	if err := c.Auth(smtp.PlainAuth("", m.user, m.password, m.host)); err != nil {
		return err
	}
	if err := c.Mail(addrOnly(m.from)); err != nil {
		return err
	}
	if err := c.Rcpt(addrOnly(to)); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// qp encodes the body as quoted-printable with CRLF line breaks: no bare CR/LF reaches SMTP.
func qp(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	_, _ = io.WriteString(w, strings.ReplaceAll(s, "\n", "\r\n"))
	_ = w.Close()
	return buf.String()
}

func addrOnly(a string) string {
	if i := strings.LastIndex(a, "<"); i >= 0 {
		return strings.Trim(a[i:], "<> ")
	}
	return strings.TrimSpace(a)
}

// defang neutralises every @ followed by a word character in free text: no @user, @channel,
// @all or @here survives, whatever precedes it.
var mentionRe = regexp.MustCompile(`@(\w)`)

func defang(s string) string { return mentionRe.ReplaceAllString(s, "@​$1") }

var mdSpecial = regexp.MustCompile("([\\\\`*_{}\\[\\]()#+!|>~<])")

func mdEscape(s string) string { return defang(mdSpecial.ReplaceAllString(s, `\$1`)) }

// dmer posts direct messages from the @ajuda account (token with write:statuses only).
type dmer struct {
	instance, token string
	client          *http.Client
}

// dm sends a direct status to one local or remote handle (@name or @name@host, validated by the
// caller). The handle is the only mention; every mention in text is defanged here, so nobody
// else joins the conversation. Long texts are cut to fit 500 characters.
func (d *dmer) dm(ctx context.Context, handle, text, lang, key string) error {
	if d == nil {
		return errors.New("DM not configured")
	}
	// a local handle (@name) mentions an account on the instance itself; anything else must
	// be a full @name@host
	if h := strings.TrimPrefix(handle, "@"); localHandle.MatchString(h) {
		handle = "@" + h
	} else if !mastodonRe.MatchString(handle) {
		return errors.New("bad handle")
	}
	if !strings.HasPrefix(handle, "@") {
		handle = "@" + handle
	}
	text = defang(text)
	room := 480 - runeLen(handle) - 2
	if runeLen(text) > room {
		text = string([]rune(text)[:room-1]) + "…"
	}
	body, _ := json.Marshal(map[string]string{"status": handle + "\n\n" + text, "visibility": "direct", "language": lang})
	return postJSON(ctx, d.client, strings.TrimRight(d.instance, "/")+"/api/v1/statuses", d.token, key, body)
}

func runeLen(s string) int { return len([]rune(s)) }

type mattermost struct {
	webhook string
	client  *http.Client
}

func (m *mattermost) post(ctx context.Context, text string) error {
	if m == nil {
		return nil
	}
	body, _ := json.Marshal(map[string]string{"text": text, "username": "bolha ajuda"})
	return postJSON(ctx, m.client, m.webhook, "", "", body)
}

// postJSON never puts the URL in an error (the Mattermost webhook is a secret).
func postJSON(ctx context.Context, client *http.Client, url, bearer, idempotency string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return errors.New("bad request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "bolha-ajuda/"+version)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if idempotency != "" {
		req.Header.Set("Idempotency-Key", idempotency)
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) && ue.Unwrap() != nil {
			return ue.Unwrap()
		}
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	snip, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet(snip))
	}
	return nil
}
