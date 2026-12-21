package main

// Who sees and does what. The FreeScout key sees every mailbox, so this is the only gate
// (decision 0003). Every handler that takes a conversation id loads the conversation, maps its
// mailbox to a box and asks canSee before showing or changing anything; the webhook fan-out
// asks the same question for each person it would tell.

import (
	"slices"

	"gitlab.gutocarvalho.net/open/base/goweb/auth"
)

// A box is one FreeScout mailbox with its own audience (requirements of 2026-12-19):
//   - general: the whole team (the roles that review in aprova);
//   - council: complaints about someone on the team; the council (Sábios) and the founder;
//   - founder: complaints about someone on the council; the founder only.
type box string

const (
	boxGeneral box = "general"
	boxCouncil box = "council"
	boxFounder box = "founder"
)

var boxes = []box{boxGeneral, boxCouncil, boxFounder}

// policy holds the role names (as bolha.us spells them) and the mailbox of each box.
type policy struct {
	council   []string // e.g. Sábios
	founder   []string // e.g. Fundador
	mailboxes map[box]int
}

func (p *policy) role(u *auth.User) string {
	if u == nil || len(u.Roles) == 0 {
		return ""
	}
	return u.Roles[0]
}

func (p *policy) isCouncil(role string) bool { return role != "" && slices.Contains(p.council, role) }
func (p *policy) isFounder(role string) bool { return role != "" && slices.Contains(p.founder, role) }

// canSeeBox: the general box is for every signed-in team member (the sign-in only lets in the
// roles in AJUDA_ROLES); the other two are restricted.
func (p *policy) canSeeBox(role string, b box) bool {
	switch b {
	case boxGeneral:
		return role != ""
	case boxCouncil:
		return p.isCouncil(role) || p.isFounder(role)
	case boxFounder:
		return p.isFounder(role)
	}
	return false
}

// boxOf maps a FreeScout mailbox to its box; ok is false for a mailbox ajuda does not manage
// (nobody sees those through ajuda).
func (p *policy) boxOf(mailbox int) (box, bool) {
	for _, b := range boxes { // in order: the answer never depends on map iteration
		if id := p.mailboxes[b]; id == mailbox && id > 0 {
			return b, true
		}
	}
	return "", false
}

func (p *policy) canSee(role string, mailbox int) bool {
	b, ok := p.boxOf(mailbox)
	return ok && p.canSeeBox(role, b)
}

// visibleBoxes lists, in order, the boxes a role can open.
func (p *policy) visibleBoxes(role string) []box {
	var out []box
	for _, b := range boxes {
		if p.mailboxes[b] > 0 && p.canSeeBox(role, b) {
			out = append(out, b)
		}
	}
	return out
}

// canTakeOver: taking a conversation that someone else holds is for the council and the
// founder only; anyone on the team takes a free one or their own.
func (p *policy) canTakeOver(role string) bool { return p.isCouncil(role) || p.isFounder(role) }

// canMove: whoever can see a conversation may send it up, to a box at least as restricted
// (a complaint filed in the wrong box goes up; from then on they may no longer see it). Only
// the founder sends one down to a wider box: that would show a complaint to the people it may
// be about. Taking it away from someone else's hold is checked by the caller (canTakeOver).
func (p *policy) canMove(role string, from int, to box) bool {
	fb, ok := p.boxOf(from)
	if !ok || !p.canSeeBox(role, fb) || p.mailboxes[to] == 0 {
		return false
	}
	return p.isFounder(role) || boxRank(to) >= boxRank(fb)
}

func boxRank(b box) int {
	switch b {
	case boxCouncil:
		return 1
	case boxFounder:
		return 2
	}
	return 0
}

// roleRank orders roles by what they see, to keep the narrower of two.
func (p *policy) roleRank(role string) int {
	switch {
	case p.isFounder(role):
		return 3
	case p.isCouncil(role):
		return 2
	case role != "":
		return 1
	}
	return 0
}
