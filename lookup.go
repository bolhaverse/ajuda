package main

import (
	"context"
	"sync"

	"gitlab.gutocarvalho.net/open/gcn/goweb/lookup"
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
