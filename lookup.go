package main

import (
	"context"
	"sync"

	"gitlab.gutocarvalho.net/open/base/goweb/lookup"
)

// enrich asks goweb's lookups about the requester, in parallel and within lookup.Timeout:
// where the form's IP is, the e-mail in public breaches, the IP and e-mail in spam and
// abuse databases, and the e-mail's domain. Only the conversation page calls it, and only
// while the conversation is open; answers stay a day in memory and are never stored.
func (s *server) enrich(ctx context.Context, ip, email string) (*lookup.Origin, []lookup.Breach, []lookup.Rep, *lookup.Domain) {
	if s.lookup == nil || !s.lookup.Enabled() {
		return nil, nil, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookup.Timeout)
	defer cancel()
	var (
		origin   *lookup.Origin
		breaches []lookup.Breach
		rep      []lookup.Rep
		dom      *lookup.Domain
		wg       sync.WaitGroup
	)
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
	if ip != "" {
		run(func() { origin = s.lookup.Origin(ctx, ip) })
	}
	if email != "" && s.lookup.AsksBreaches() {
		run(func() { breaches = s.lookup.Breaches(ctx, email) })
	}
	if s.lookup.AsksReputation() {
		run(func() { rep = s.lookup.Reputation(ctx, ip, email) })
	}
	if email != "" && s.lookup.AsksDomain() {
		run(func() { dom = s.lookup.Domain(ctx, email) })
	}
	wg.Wait()
	return origin, breaches, rep, dom
}

// verdict is the one-line summary at the head of a lookup card. Parts are
// translation keys; a key with a %d takes N.
type verdict struct {
	Tone  string // ok | warn | bad | muted: the pill's color
	Parts []vpart
}

type vpart struct {
	Key  string
	N    int
	Text string // shown as is, before any key (a place name)
}

// summaries holds the verdict of each card and what the reputation card says
// about the IP's network below its table.
type summaries struct {
	Origin, Breaches, Rep, Domain *verdict
	RepUsage                      string
	RepNetwork                    string // CleanTalk's network type, a rep_net_* key suffix
	RepTor                        bool
}

func summarize(o *lookup.Origin, bs []lookup.Breach, rs []lookup.Rep, d *lookup.Domain) summaries {
	var s summaries
	if o != nil {
		switch {
		case o.InfoDown:
			s.Origin = &verdict{Tone: "muted", Parts: []vpart{{Key: "src_down"}}}
		case o.Place != "":
			s.Origin = &verdict{Tone: "info", Parts: []vpart{{Text: o.Place}}}
		case o.Country != "":
			s.Origin = &verdict{Tone: "info", Parts: []vpart{{Text: o.Country}}}
		}
	}
	if len(bs) > 0 {
		most, answered := 0, false
		for _, b := range bs {
			if b.Off || b.Down {
				continue
			}
			answered = true
			most = max(most, b.Count)
		}
		switch {
		case !answered:
			s.Breaches = &verdict{Tone: "muted", Parts: []vpart{{Key: "src_down"}}}
		case most == 0:
			s.Breaches = &verdict{Tone: "ok", Parts: []vpart{{Key: "v_breaches_none"}}}
		default:
			s.Breaches = &verdict{Tone: "ok", Parts: []vpart{{Key: "v_breaches_n", N: most}}}
		}
	}
	if len(rs) > 0 {
		reports, listed, answered := 0, false, false
		for _, r := range rs {
			if r.Off || r.Down {
				continue
			}
			answered = true
			for _, h := range []*lookup.Hit{r.IP, r.Email} {
				if h != nil && h.Listed {
					listed = true
					reports += max(h.Reports, 1)
				}
			}
			if r.Usage != "" && s.RepUsage == "" {
				s.RepUsage = r.Usage
			}
			if r.Network != "" && s.RepNetwork == "" {
				s.RepNetwork = r.Network
			}
			s.RepTor = s.RepTor || r.Tor
		}
		v := &verdict{Tone: "ok"}
		switch {
		case !answered:
			v = &verdict{Tone: "muted", Parts: []vpart{{Key: "src_down"}}}
		case listed:
			k := "v_rep_n"
			if reports == 1 {
				k = "v_rep_1"
			}
			v.Tone, v.Parts = "bad", []vpart{{Key: k, N: reports}}
		default:
			v.Parts = []vpart{{Key: "rep_none"}}
		}
		if answered {
			if s.RepTor {
				v.Parts = append(v.Parts, vpart{Key: "rep_tor"})
			} else if s.RepNetwork != "" {
				v.Parts = append(v.Parts, vpart{Key: "v_net_" + s.RepNetwork})
			}
			if !listed && len(v.Parts) > 1 {
				v.Tone = "warn"
			}
		}
		s.Rep = v
	}
	if d != nil {
		switch {
		case d.Common:
			s.Domain = &verdict{Tone: "muted", Parts: []vpart{{Key: "v_domain_common"}}}
		case d.Down:
			s.Domain = &verdict{Tone: "muted", Parts: []vpart{{Key: "src_down"}}}
		case d.Unregistered:
			s.Domain = &verdict{Tone: "bad", Parts: []vpart{{Key: "v_domain_unregistered"}}}
		case d.Site == lookup.SiteParked:
			s.Domain = &verdict{Tone: "bad", Parts: []vpart{{Key: "v_domain_parked"}}}
		case d.AgeDays >= 730:
			s.Domain = &verdict{Tone: "ok", Parts: []vpart{{Key: "v_domain_years", N: d.AgeDays / 365}}}
		case d.AgeDays >= 365:
			s.Domain = &verdict{Tone: "ok", Parts: []vpart{{Key: "v_domain_year"}}}
		case d.AgeDays > 0 && d.AgeDays < 30:
			s.Domain = &verdict{Tone: "warn", Parts: []vpart{{Key: "v_domain_days", N: d.AgeDays}}}
		case d.AgeDays > 0:
			s.Domain = &verdict{Tone: "ok", Parts: []vpart{{Key: "v_domain_days", N: d.AgeDays}}}
		case d.Unknown:
			s.Domain = &verdict{Tone: "muted", Parts: []vpart{{Key: "domain_unknown"}}}
		}
	}
	return s
}
