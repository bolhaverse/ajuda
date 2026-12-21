package main

import (
	"strings"
	"testing"

	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
)

func TestSummarize(t *testing.T) {
	s := summarize(nil, nil, nil, nil)
	if s.Origin != nil || s.Breaches != nil || s.Rep != nil || s.Domain != nil {
		t.Fatalf("no lookups gave verdicts: %+v", s)
	}
	s = summarize(
		&lookup.Origin{IP: "203.0.113.9", Place: "Piscataway, New Jersey, US"},
		[]lookup.Breach{{Provider: lookup.HIBP, Count: 3}, {Provider: lookup.XON, Down: true}},
		[]lookup.Rep{
			{Provider: lookup.SFS, IP: &lookup.Hit{}, Email: &lookup.Hit{}},
			{Provider: lookup.CleanTalk, IP: &lookup.Hit{}, Network: "hosting"},
		},
		&lookup.Domain{Domain: "example.org", AgeDays: 2295},
	)
	if s.Origin.Parts[0].Text != "Piscataway, New Jersey, US" {
		t.Errorf("origin: %+v", s.Origin)
	}
	if b := s.Breaches; b.Tone != "ok" || b.Parts[0].Key != "v_breaches_n" || b.Parts[0].N != 3 {
		t.Errorf("breaches: %+v", b)
	}
	if r := s.Rep; r.Tone != "warn" || len(r.Parts) != 2 || r.Parts[0].Key != "rep_none" || r.Parts[1].Key != "v_net_hosting" {
		t.Errorf("rep, hosting but clean: %+v", r)
	}
	if d := s.Domain; d.Parts[0].Key != "v_domain_years" || d.Parts[0].N != 6 {
		t.Errorf("domain: %+v", d)
	}

	s = summarize(nil, []lookup.Breach{{Provider: lookup.HIBP, Off: true}},
		[]lookup.Rep{{Provider: lookup.AbuseIPDB, IP: &lookup.Hit{Listed: true, Reports: 1}}},
		&lookup.Domain{Domain: "new.example", AgeDays: 5})
	if s.Breaches.Tone != "muted" {
		t.Errorf("breaches with no answer: %+v", s.Breaches)
	}
	if r := s.Rep; r.Tone != "bad" || r.Parts[0].Key != "v_rep_1" {
		t.Errorf("rep listed once: %+v", r)
	}
	if d := s.Domain; d.Tone != "warn" || d.Parts[0].Key != "v_domain_days" {
		t.Errorf("new domain: %+v", d)
	}
	for _, d := range []*lookup.Domain{{Unregistered: true}, {Site: lookup.SiteParked, AgeDays: 900}} {
		if v := summarize(nil, nil, nil, d).Domain; v.Tone != "bad" {
			t.Errorf("%+v: %+v", d, v)
		}
	}
	// every key a verdict can use exists in both languages
	for _, k := range []string{"v_breaches_none", "v_breaches_n", "v_rep_n", "v_rep_1", "v_net_hosting", "v_net_paid_vpn", "v_net_public",
		"v_domain_common", "v_domain_unregistered", "v_domain_parked", "v_domain_years", "v_domain_year", "v_domain_days", "lk_source", "lk_result"} {
		for lang, m := range translations {
			if m[k] == "" {
				t.Errorf("%s: missing %s", lang, k)
			}
		}
	}
}

func TestLookupsRender(t *testing.T) {
	tpl, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	o := &lookup.Origin{IP: "203.0.113.9", Place: "Piscataway, New Jersey, US"}
	bs := []lookup.Breach{{Provider: lookup.HIBP, Count: 2, Names: []string{"A", "B"}, Oldest: "2015", Newest: "2019"}, {Provider: lookup.XON, Off: true}}
	rs := []lookup.Rep{
		{Provider: lookup.SFS, IP: &lookup.Hit{Listed: true, Reports: 4, Last: "2026-12-01"}, Email: &lookup.Hit{Disposable: true}},
		{Provider: lookup.AbuseIPDB, IP: &lookup.Hit{}, Usage: "Data Center/Web Hosting/Transit"},
		{Provider: lookup.CleanTalk, Down: true},
	}
	d := &lookup.Domain{Domain: "example.org", Created: "2020-09-06", AgeDays: 2295, Site: lookup.SiteParked}
	v := convView{Origin: o, Breaches: bs, Rep: rs, Domain: d, Sum: summarize(o, bs, rs, d)}
	var b strings.Builder
	if err := tpl.ExecuteTemplate(&b, "lookups", map[string]any{"T": translations["pt"], "Conv": v}); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	for _, want := range []string{
		`class="lk-verdict v-info">Piscataway, New Jersey, US`,
		`class="lk-verdict v-ok">em 2 vazamentos`,
		`class="lk-verdict v-bad">4 denúncias`,
		`<span class="yes">4 denúncias</span>, última em 2026-12-01`,
		"serviço de e-mail descartável",
		`<td colspan="2"><span class="muted">indisponível no momento</span>`,
		"uso: Data Center/Web Hosting/Transit",
		`class="lk-verdict v-bad">domínio estacionado`,
		"desligada (falta a chave da API)",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("lookups lack %q", want)
		}
	}
}
