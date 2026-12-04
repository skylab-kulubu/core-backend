package ticket_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Closing applying does not refuse Forms' answer (Yusuf, 2026-10-20, review
// B1): an answer sent in time and approved later, or reported late, earns
// its Ticket. Only an answer that says when it was sent (submittedAt) is
// judged by it, against when applying was closed by hand or by the
// deadline; a time to come counts as now. A cancelled Event is refused
// first. A form two Events list writes the open one's Ticket alone.
func TestRecordFormResponseOnAClosedOrCancelledEvent(t *testing.T) {
	t.Parallel()
	events, svc := setup(t)
	ctx := context.Background()
	now := time.Now()
	start, past, soon := now.Add(48*time.Hour), now.Add(-time.Hour), now.Add(time.Hour)
	create := func(name string, status event.Status, closed bool, closesAt *time.Time, formID uuid.UUID) event.Event {
		t.Helper()
		ev, err := events.Create(ctx, event.Event{
			Name: name, Location: "YTÜ", OwnerTeam: "WEBLAB", Status: status, StartDate: &start,
			RegistrationClosed: closed, RegistrationClosesAt: closesAt, FormURL: formAddress(formID),
		})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	closedForm, deadlineForm, cancelledForm, soonForm := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	sharedClosedForm, sharedCancelledForm := uuid.New(), uuid.New()
	closed := create("Elle kapalı", event.StatusPublished, true, nil, closedForm)
	deadline := create("Son tarih geçti", event.StatusPublished, false, &past, deadlineForm)
	cancelled := create("İptal ve kapalı", event.StatusCancelled, true, nil, cancelledForm)
	soonEvent := create("Son tarih yakın", event.StatusPublished, false, &soon, soonForm)
	sharedClosed := create("Ortak kapalı", event.StatusPublished, true, nil, sharedClosedForm)
	sharedOpen := create("Ortak açık", event.StatusPublished, false, nil, sharedClosedForm)
	sharedCancelled := create("Ortak iptal", event.StatusCancelled, false, nil, sharedCancelledForm)
	sharedLive := create("Ortak sürüyor", event.StatusPublished, false, nil, sharedCancelledForm)

	answer := func(formID uuid.UUID, submitted *time.Time) ticket.FormResponse {
		r := acceptedGuest(formID, "Ada", "Lovelace", uuid.NewString()+"@example.com")
		r.SubmittedAt = submitted
		return r
	}
	before, after, tomorrow := now.Add(-2*time.Hour), now.Add(time.Minute), now.Add(24*time.Hour)
	for _, tc := range []struct {
		name      string
		form      uuid.UUID
		ev        event.Event
		submitted *time.Time
		want      ticket.FormResponseOutcome
	}{
		{"closed by hand, no submittedAt", closedForm, closed, nil, ticket.FormResponseRecorded},
		{"closed by hand, sent before", closedForm, closed, &before, ticket.FormResponseRecorded},
		{"closed by hand, sent after", closedForm, closed, &after, ticket.FormResponseRegistrationClosed},
		{"deadline gone, no submittedAt", deadlineForm, deadline, nil, ticket.FormResponseRecorded},
		{"deadline gone, sent before", deadlineForm, deadline, &before, ticket.FormResponseRecorded},
		{"deadline gone, sent after", deadlineForm, deadline, &after, ticket.FormResponseRegistrationClosed},
		{"cancelled", cancelledForm, cancelled, nil, ticket.FormResponseEventCancelled},
		{"cancelled, sent after closing", cancelledForm, cancelled, &after, ticket.FormResponseEventCancelled},
		{"a day to come counts as now", soonForm, soonEvent, &tomorrow, ticket.FormResponseRecorded},
	} {
		count := len(ticketsOf(t, svc, tc.ev))
		got, err := svc.RecordFormResponse(ctx, formsService, answer(tc.form, tc.submitted))
		wrote := len(ticketsOf(t, svc, tc.ev)) - count
		if err != nil || got.Outcome != tc.want || (tc.want == ticket.FormResponseRecorded) != (wrote == 1) || wrote > 1 {
			t.Errorf("%s: %+v %v, %d Tickets", tc.name, got, err, wrote)
		}
	}

	if got, err := svc.RecordFormResponse(ctx, formsService, answer(sharedClosedForm, &after)); err != nil || got.Outcome != ticket.FormResponseRecorded {
		t.Fatalf("shared closed: %+v %v", got, err)
	}
	if len(ticketsOf(t, svc, sharedOpen)) != 1 || len(ticketsOf(t, svc, sharedClosed)) != 0 {
		t.Fatalf("shared closed: open %d closed %d", len(ticketsOf(t, svc, sharedOpen)), len(ticketsOf(t, svc, sharedClosed)))
	}
	if got, err := svc.RecordFormResponse(ctx, formsService, answer(sharedCancelledForm, nil)); err != nil || got.Outcome != ticket.FormResponseRecorded {
		t.Fatalf("shared cancelled: %+v %v", got, err)
	}
	if len(ticketsOf(t, svc, sharedLive)) != 1 || len(ticketsOf(t, svc, sharedCancelled)) != 0 {
		t.Fatalf("shared cancelled: live %d cancelled %d", len(ticketsOf(t, svc, sharedLive)), len(ticketsOf(t, svc, sharedCancelled)))
	}
}
