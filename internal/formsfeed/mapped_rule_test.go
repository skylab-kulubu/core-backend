package formsfeed_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

type mappingRows []formsfeed.Mapping

func (m mappingRows) ForForm(_ context.Context, formID uuid.UUID) ([]formsfeed.Mapping, error) {
	var out []formsfeed.Mapping
	for _, r := range m {
		if r.FormID == formID {
			out = append(out, r)
		}
	}
	return out, nil
}

// An anonymous answer, through the mapping, by the one Ticket rule (the
// steps Recorder.Response takes for an event or a pull without the
// Unticketed respondents): a guest Ticket; the same e-mail again writes no
// second one; a declined answer marks the Ticket it wrote (K6); a second
// Event listing the form without a mapping gets no guest.
func TestAnAnonymousAnswerThroughTheMapping(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 0, false, 0)
	other, err := w.events.Create(ctx, event.Event{Name: "Eski", Location: "YTÜ", OwnerTeam: "WEBLAB", FormURL: "https://forms.yildizskylab.com/" + w.formID.String()})
	if err != nil {
		t.Fatal(err)
	}
	first, second, third := uuid.New(), uuid.New(), uuid.New()
	answers := map[uuid.UUID]map[string]string{
		first:  {"n": "Ada Lovelace", "e": "Ada@Example.com", "phone": "555"},
		second: {"n": "Ada King", "e": "ada@example.com"},
		third:  {"n": "Ada", "e": "solo@example.com"},
	}
	m := &formsfeed.MappedGuests{
		Store:  mappingRows{{EventID: w.ev.ID, FormID: w.formID, FullName: "n", Email: "e"}},
		Events: w.events.(formsfeed.EventLister),
	}
	record := func(ctx context.Context, r ticket.FormResponse) (ticket.FormResponseResult, error) {
		return w.svc.RecordFormResponse(ctx, formsService, r)
	}
	// through is who the answer names (an accepted one through the
	// mappings), then the rule.
	through := func(m *formsfeed.MappedGuests, id uuid.UUID, status ticket.FormResponseStatus) (ticket.FormResponseResult, error) {
		var mappings []formsfeed.Mapping
		if status == ticket.FormResponseAccepted {
			var err error
			if mappings, err = m.Mappings(ctx, w.formID); err != nil {
				return ticket.FormResponseResult{}, err
			}
		}
		respondents, outcome := formsfeed.ResolveRespondents(nil, nil, answers[id], mappings)
		if outcome != "" {
			return ticket.FormResponseResult{Outcome: outcome}, nil
		}
		return formsfeed.RecordRespondents(ctx, record, ticket.FormResponse{FormID: w.formID, ResponseID: id, Status: status}, respondents)
	}
	report := func(id uuid.UUID, status ticket.FormResponseStatus) ticket.FormResponseResult {
		t.Helper()
		got, err := through(m, id, status)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	yk := authz.Principal{ID: "yk", Groups: []string{"/UYELER/YK"}}
	tickets := func(eventID uuid.UUID) []ticket.Ticket {
		t.Helper()
		got, err := w.svc.ListByEventStatus(ctx, yk, eventID, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := report(first, ticket.FormResponseAccepted); got.Outcome != ticket.FormResponseMappedGuest || got.TicketsWritten != 1 || got.ListingEvents != 2 {
		t.Fatalf("first: %+v", got)
	}
	held := tickets(w.ev.ID)
	if len(held) != 1 || held[0].GuestEmail != "ada@example.com" || held[0].GuestFirstName != "Ada" || held[0].GuestLastName != "Lovelace" {
		t.Fatalf("tickets %+v", held)
	}
	if len(tickets(other.ID)) != 0 {
		t.Fatal("the Event without a mapping got the guest")
	}
	// The same person's second answer: no second Ticket, no rename.
	if got := report(second, ticket.FormResponseAccepted); got.TicketsWritten != 0 {
		t.Fatalf("second: %+v", got)
	}
	if held = tickets(w.ev.ID); len(held) != 1 || held[0].GuestLastName != "Lovelace" {
		t.Fatalf("after the second answer %+v", held)
	}
	if got := report(third, ticket.FormResponseAccepted); got.Outcome != ticket.FormResponseMappingIncomplete {
		t.Fatalf("one word: %+v", got)
	}
	// K6 (#460): the second accepted answer did not take the Ticket over
	// (the first still stands), so its decline does not reach it; the
	// first's marks it and cancels nothing.
	if got := report(second, ticket.FormResponseDeclined); got.Outcome != ticket.FormResponseNotAccepted {
		t.Fatalf("the second answer declined: %+v", got)
	}
	if got := report(first, ticket.FormResponseDeclined); got.Outcome != ticket.FormResponseFormsRejected || got.TicketsMarked != 1 {
		t.Fatalf("declined: %+v", got)
	}
	if held = tickets(w.ev.ID); len(held) != 1 || held[0].StatusOf() == ticket.StatusCancelled || held[0].FormsRejectedAt == nil {
		t.Fatalf("after the decline %+v", held)
	}

	// Without a mapping the answer is no_respondent, as before.
	none := &formsfeed.MappedGuests{Store: mappingRows{}, Events: w.events.(formsfeed.EventLister)}
	if got, err := through(none, uuid.New(), ticket.FormResponseAccepted); err != nil || got.Outcome != ticket.FormResponseNoRespondent {
		t.Fatalf("no mapping: %+v %v", got, err)
	}
}
