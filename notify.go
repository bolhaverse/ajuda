package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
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

// Request is one help request, as stored and sent.
type Request struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Lang     string    `json:"lang"`
	Category string    `json:"category"`
	Service  string    `json:"service,omitempty"`
	Message  string    `json:"message"`
	Name     string    `json:"name"`
	Email    string    `json:"email"`
	Mastodon string    `json:"mastodon,omitempty"`
	WhatsApp string    `json:"whatsapp,omitempty"`
	IP       string    `json:"ip"`
	From     string    `json:"from,omitempty"` // page that linked here (bolha-bar ?from=)
}

type Notifier interface {
	Name() string
	Send(ctx context.Context, r Request) error
}

// categoryLabel is always in Portuguese: notifications go to the admins.
func categoryLabel(key string) string {
	for _, c := range categories {
		if c.Key == key {
			return c.Emoji + " " + i18n["pt"]["cat."+key]
		}
	}
	return key
}

// defang neutralises every @ followed by a word character in free text (message, name, service):
// no @user, @channel, @all or @here can survive, whatever precedes it. Validated contact fields
// (e-mail, profile link) are not passed through it; see contactLines.
var mentionRe = regexp.MustCompile(`@(\w)`)

func defang(s string) string { return mentionRe.ReplaceAllString(s, "@\u200b$1") }

func waLink(n string) string {
	if n == "" {
		return ""
	}
	return "https://wa.me/" + n
}

// mastodonLink turns @user@host into https://host/@user.
func mastodonLink(h string) string {
	p := strings.Split(strings.TrimPrefix(h, "@"), "@")
	if len(p) != 2 {
		return ""
	}
	return "https://" + p[1] + "/@" + p[0]
}

// contactLines: the "how to reach" block shared by all channels. Only the name is free text
// (escaped by esc). E-mail and Mastodon handle were validated in submit; the handle is shown
// without its leading @ so it never mentions (and never adds) anyone, plus a profile link
// (an @ after "/" is not a mention on Mastodon or Mattermost). code wraps them for Markdown.
func contactLines(r Request, esc, code func(string) string) []string {
	l := []string{"Nome: " + esc(r.Name), "E-mail: " + code(r.Email)}
	if r.Mastodon != "" {
		l = append(l, "Mastodon: "+code(strings.TrimPrefix(r.Mastodon, "@"))+" "+mastodonLink(r.Mastodon))
	}
	if r.WhatsApp != "" {
		l = append(l, "WhatsApp: +"+r.WhatsApp+" "+waLink(r.WhatsApp))
	}
	return l
}

// ---- e-mail -------------------------------------------------------------

type EmailNotifier struct {
	Host, Port, User, Password, From, To string
}

func (e *EmailNotifier) Name() string { return "email" }

func (e *EmailNotifier) Send(ctx context.Context, r Request) error {
	subject := fmt.Sprintf("[ajuda %s] %s — %s", r.ID, categoryLabel(r.Category), r.Name)
	var b strings.Builder
	b.WriteString(categoryLabel(r.Category) + "\n")
	if r.Service != "" {
		b.WriteString("Serviço: " + r.Service + "\n")
	}
	b.WriteString("\n" + r.Message + "\n\n---\n")
	for _, l := range contactLines(r, plain, plain) {
		b.WriteString(l + "\n")
	}
	if r.From != "" {
		b.WriteString("Veio de: " + r.From + "\n")
	}
	fmt.Fprintf(&b, "Pedido %s · %s · idioma %s · IP %s\n\nResponder este e-mail responde direto para a pessoa.\n",
		r.ID, r.Time.Format("2006-01-02 15:04 MST"), r.Lang, r.IP)

	msg := "From: " + e.From + "\r\n" +
		"To: " + e.To + "\r\n" +
		"Reply-To: " + (&mail.Address{Name: r.Name, Address: r.Email}).String() + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n" +
		"Date: " + r.Time.Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: <" + r.ID + "@ajuda.bolha.us>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"\r\n" + qp(b.String())

	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(e.Host, e.Port))
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, e.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err := c.StartTLS(&tls.Config{ServerName: e.Host}); err != nil {
		return err
	}
	if err := c.Auth(smtp.PlainAuth("", e.User, e.Password, e.Host)); err != nil {
		return err
	}
	if err := c.Mail(addrOnly(e.From)); err != nil {
		return err
	}
	if err := c.Rcpt(addrOnly(e.To)); err != nil {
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
	io.WriteString(w, strings.ReplaceAll(s, "\n", "\r\n"))
	w.Close()
	return buf.String()
}

func addrOnly(a string) string {
	if i := strings.LastIndex(a, "<"); i >= 0 {
		return strings.Trim(a[i:], "<> ")
	}
	return strings.TrimSpace(a)
}

// ---- Mattermost ---------------------------------------------------------

type MattermostNotifier struct{ Webhook string }

func (m *MattermostNotifier) Name() string { return "mattermost" }

func (m *MattermostNotifier) Send(ctx context.Context, r Request) error {
	body, _ := json.Marshal(map[string]string{"text": mmText(r), "username": "bolha ajuda"})
	return postJSON(ctx, m.Webhook, "", "", body)
}

func mmText(r Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#### %s · pedido `%s`\n", categoryLabel(r.Category), r.ID)
	if r.Service != "" {
		b.WriteString("**Serviço:** " + mdEscape(r.Service) + "\n")
	}
	// user text inside a fenced block: no markdown, no links, no mentions
	b.WriteString("```\n" + strings.ReplaceAll(defang(r.Message), "```", "'''") + "\n```\n")
	for _, l := range contactLines(r, mdEscape, mdCode) {
		b.WriteString("- " + l + "\n")
	}
	if r.From != "" {
		b.WriteString("- Veio de: " + mdEscape(r.From) + "\n")
	}
	b.WriteString("\nResponda pelo e-mail (Reply-To já aponta para a pessoa).")
	return b.String()
}

var mdSpecial = regexp.MustCompile("([\\\\`*_{}\\[\\]()#+!|>~<])")

func mdEscape(s string) string { return defang(mdSpecial.ReplaceAllString(s, `\$1`)) }

// mdCode: inline code for validated values (no Markdown, no autolink, no mention); they can't hold a backtick.
func mdCode(s string) string { return "`" + strings.ReplaceAll(s, "`", "") + "`" }

func plain(s string) string { return s }

// ---- Mastodon -----------------------------------------------------------

type MastodonNotifier struct {
	Instance, Token, Mention string
}

func (m *MastodonNotifier) Name() string { return "mastodon" }

func (m *MastodonNotifier) Send(ctx context.Context, r Request) error {
	head := fmt.Sprintf("%s %s · pedido %s\n", m.Mention, categoryLabel(r.Category), r.ID)
	var tail strings.Builder
	if r.Service != "" {
		tail.WriteString("Serviço: " + defang(r.Service) + "\n")
	}
	for _, l := range contactLines(r, defang, plain) {
		tail.WriteString(l + "\n")
	}
	msg := defang(r.Message)
	// 500 chars on bolha.us; links count as 23, so stay well below
	room := 480 - runeLen(head) - runeLen(tail.String()) - 4
	if room < 40 {
		room = 40
	}
	if runeLen(msg) > room {
		msg = string([]rune(msg)[:room-1]) + "…"
	}
	status := head + "\n" + msg + "\n\n" + tail.String()
	body, _ := json.Marshal(map[string]string{"status": status, "visibility": "direct", "language": "pt"})
	return postJSON(ctx, strings.TrimRight(m.Instance, "/")+"/api/v1/statuses", m.Token, r.ID, body)
}

func runeLen(s string) int { return len([]rune(s)) }

func postJSON(ctx context.Context, url, bearer, idempotency string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "bolha-ajuda/1.0")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if idempotency != "" {
		req.Header.Set("Idempotency-Key", idempotency)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// never leak the URL (the Mattermost webhook is a secret)
		if ue, ok := err.(interface{ Unwrap() error }); ok && ue.Unwrap() != nil {
			return ue.Unwrap()
		}
		return fmt.Errorf("request failed")
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return fmt.Errorf("HTTP %d (server %q): %q", resp.StatusCode, resp.Header.Get("Server"), snippet)
	}
	return nil
}
