package eventmessage

import (
	"bytes"
	"iter"
	"net/mail"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Recipient is for delivery only. Record every TicketID together, and skip
// the recipient on retry if any of those Tickets was already reached.
// Only a guest needs an address and the first Ticket's private link.
type Recipient struct {
	Sub       uuid.UUID   `json:"-"`
	TicketIDs []uuid.UUID `json:"-"`
	Email     string      `json:"-"`
	AccessKey string      `json:"-"`
}

// SelectRecipients reads one Event snapshot, including Tickets outside the
// chosen audience. Owners include the verified holders of unlinked addresses
// and the known primary addresses of inactive accounts. An owner lookup
// failure must be retried before calling this function.
//
// For every unlinked guest in the audience, supply the normalized address
// and its VerifiedAddressOf result. Store a successful negative lookup as
// the zero value. A missing lookup fails the pass before any send.
func SelectRecipients(eventID uuid.UUID, audience []Group, tickets []ticket.Ticket, owners map[uuid.UUID]user.User, verified map[string]commpref.VerifiedAddress) ([]Recipient, error) {
	if eventID == uuid.Nil || !validAudience(audience) {
		return nil, nil
	}
	// A known address can prevent guest fallback. It cannot establish
	// membership, grant a Ticket, or supply another person's private link.
	known := make(map[string]bool)
	disabled := make(map[uuid.UUID]bool)
	for _, v := range verified {
		if len(v.Holders) == 1 && !v.Enabled {
			disabled[v.Holders[0]] = true
		}
	}
	var selected []*ticket.Ticket
	for i := range tickets {
		t := &tickets[i]
		if t.EventID != eventID || t.ID == uuid.Nil {
			continue
		}
		if t.OwnerID != nil {
			known[recipientEmail(owners[*t.OwnerID].Email)] = true
			if t.TicketType == ticket.Guest {
				known[recipientEmail(t.GuestEmail)] = true
			}
		}
		if slices.Contains(audience, Group(t.StatusOf())) {
			selected = append(selected, t)
		}
	}
	// Input order (even the order of two Tickets created together) may
	// change between attempts. The first eligible guest Ticket names the send.
	slices.SortFunc(selected, func(a, b *ticket.Ticket) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	var out []Recipient
	bySub := make(map[uuid.UUID]int)
	byEmail := make(map[string]int)
	addMember := func(sub, id uuid.UUID) {
		u, ok := owners[sub]
		if !ok || sub == uuid.Nil || sub == user.DeletedSubject || u.ID != sub || u.AccountState != user.AccountActive || disabled[sub] {
			return
		}
		i, found := bySub[sub]
		if !found {
			i = len(out)
			bySub[sub] = i
			out = append(out, Recipient{Sub: sub})
		}
		out[i].TicketIDs = append(out[i].TicketIDs, id)
	}
	for _, t := range selected {
		if t.OwnerID != nil {
			if t.TicketType == ticket.Registered || t.TicketType == ticket.Guest {
				addMember(*t.OwnerID, t.ID)
			}
			continue
		}
		if t.TicketType != ticket.Guest {
			continue
		}
		email := recipientEmail(t.GuestEmail)
		if email == "" {
			continue
		}
		v, checked := verified[email]
		if !checked {
			return nil, commpref.ErrAddressDirectoryUnavailable
		}
		if sub, ok := v.Owner(); ok {
			addMember(sub, t.ID)
			continue
		}
		// A disabled, shared or otherwise known address must never get a
		// second chance as guest mail, bypassing a member's preferences.
		if len(v.Holders) != 0 || known[email] {
			continue
		}
		i, found := byEmail[email]
		if !found {
			if !ticket.ValidAccessKey(t.AccessKey) {
				continue
			}
			i = len(out)
			byEmail[email] = i
			out = append(out, Recipient{Email: email, AccessKey: t.AccessKey})
		}
		out[i].TicketIDs = append(out[i].TicketIDs, t.ID)
	}
	return out, nil
}

func recipientEmail(raw string) string {
	email, ok := consent.NormalizeEmail(raw)
	if !ok {
		return ""
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		return ""
	}
	return email
}

// MemberBatches yields the subjects for KindMessages preference reads.
// Each member appears once. Guest mail never asks for account preferences.
func MemberBatches(recipients []Recipient) iter.Seq[[]uuid.UUID] {
	var subs []uuid.UUID
	for _, r := range recipients {
		if r.Sub != uuid.Nil {
			subs = append(subs, r.Sub)
		}
	}
	return slices.Chunk(subs, commpref.MaxEventRecipients)
}
