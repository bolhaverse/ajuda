package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The 0.x requests come in closed, imported (FreeScout stays quiet), with their old date and
// their private part; a second run adds nothing, and a conversation born closed tells nobody.
func TestImportV0(t *testing.T) {
	h := newHarness(t)
	h.staff("guto", "Fundador", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.jsonl")
	lines := `{"id":"2610-E241AE","time":"2026-10-17T16:26:53.4-03:00","lang":"pt","category":"help","service":"ajuda.bolha.us","message":"preciso de ajuda","name":"Ana Souza","email":"ana@example.org","mastodon":"@ana@bolha.us","ip":"203.0.113.9","from":"https://pusher.bolha.tools/","delivered":{"email":"ok"}}

{"id":"2611-8CE7DE","time":"2026-11-07T08:36:00-03:00","lang":"en","category":"account","service":"bolha.network","message":"lost my account","name":"Bo","email":"bo@example.net","ip":"198.51.100.7"}
`
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	created, skipped, err := h.s.importV0(context.Background(), path)
	if err != nil || created != 2 || skipped != 0 {
		t.Fatalf("first run: %d created, %d skipped, %v", created, skipped, err)
	}
	if h.fs.imported != 2 {
		t.Fatalf("%d of 2 sent as imported", h.fs.imported)
	}
	id, ok, err := h.s.store.convForForm(context.Background(), "2610-E241AE")
	if err != nil || !ok {
		t.Fatalf("request not saved: %v", err)
	}
	c := h.fs.get(strconv.Itoa(id))
	if c.Status != statusClosed || c.CreatedAt.Year() != 2026 || c.CreatedAt.Month() != 10 || !strings.Contains(c.Subject, "[2610-E241AE]") {
		t.Fatalf("conversation: status %s, created %s, subject %q", c.Status, c.CreatedAt, c.Subject)
	}
	m, err := h.s.store.request(context.Background(), id)
	if err != nil || m.IP != "203.0.113.9" || m.Category != "other" || m.Mastodon != "@ana@bolha.us" {
		t.Fatalf("private part: %+v, %v", m, err)
	}
	created, skipped, err = h.s.importV0(context.Background(), path)
	if err != nil || created != 0 || skipped != 2 {
		t.Fatalf("second run: %d created, %d skipped, %v", created, skipped, err)
	}

	body, _ := json.Marshal(map[string]any{"id": id, "number": id, "subject": c.Subject, "mailboxId": mbGeneral, "status": "closed"})
	req, _ := http.NewRequest("POST", h.app.URL+"/hooks/freescout", strings.NewReader(string(body)))
	req.Header.Set("X-FreeScout-Event", "convo.created")
	req.Header.Set("X-FreeScout-Signature", sign([]byte("whkey"), body))
	res, err := h.app.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	h.s.handleEvent(context.Background(), <-h.s.events)
	if n := len(h.masto.sent()); n != 0 {
		t.Fatalf("%d DMs for a conversation born closed", n)
	}

	if err := os.WriteFile(path, []byte("{not json}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.s.importV0(context.Background(), path); err == nil {
		t.Fatal("a broken line went through")
	}
}
