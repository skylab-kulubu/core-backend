package event_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// Editing a draft, its days or its Sessions is answered as if the Event did
// not exist to who may not see it (ADR 0066): ErrNotFound. A Privileged
// reader (DK) sees the draft and is refused for who they are, as everyone
// is on a published Event.
func TestEditsOfAnUnseenDraftAreNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	outsider := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/AILAB"}}
	dk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/DK"}}
	type ids struct{ event, day, session uuid.UUID }
	session := func(day uuid.UUID) event.Session {
		return event.Session{EventDayID: day, Title: "Açılış", SpeakerName: "Ada", SessionType: "talk"}
	}
	changes := map[string]func(event.Service, authz.Principal, ids) error{
		"put": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.Update(ctx, p, id.event, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB"})
			return err
		},
		"patch": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.Patch(ctx, p, id.event, event.Patch{})
			return err
		},
		"create day": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.CreateDay(ctx, p, event.Day{EventID: id.event, Name: "2. gün"})
			return err
		},
		"update day": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.UpdateDay(ctx, p, id.day, event.Day{Name: "1. gün"})
			return err
		},
		"delete day": func(s event.Service, p authz.Principal, id ids) error { return s.DeleteDay(ctx, p, id.day) },
		"restore day": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.RestoreDay(ctx, p, id.day)
			return err
		},
		"create session": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.CreateSession(ctx, p, session(id.day))
			return err
		},
		"update session": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.UpdateSession(ctx, p, id.session, session(id.day), nil, event.SessionFeedback{})
			return err
		},
		"delete session": func(s event.Service, p authz.Principal, id ids) error { return s.DeleteSession(ctx, p, id.session) },
		"restore session": func(s event.Service, p authz.Principal, id ids) error {
			_, err := s.RestoreSession(ctx, p, id.session)
			return err
		},
	}
	cases := []struct {
		who    string
		p      authz.Principal
		status event.Status
		want   error
	}{
		{"outsider", outsider, event.StatusDraft, event.ErrNotFound},
		{"outsider", outsider, event.StatusPublished, event.ErrForbidden},
		{"DK", dk, event.StatusDraft, event.ErrForbidden},
	}
	for name, change := range changes {
		for _, c := range cases {
			store, svc := setup(t)
			created, err := store.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: c.status})
			if err != nil {
				t.Fatal(err)
			}
			day, err := store.CreateDay(ctx, event.Day{EventID: created.ID, Name: "1. gün"})
			if err != nil {
				t.Fatal(err)
			}
			sess, err := store.CreateSession(ctx, session(day.ID))
			if err != nil {
				t.Fatal(err)
			}
			err = change(svc, c.p, ids{created.ID, day.ID, sess.ID})
			if !errors.Is(err, c.want) || (c.want == event.ErrForbidden && errors.Is(err, event.ErrNotFound)) {
				t.Fatalf("%s by %s on a %s Event: %v, want %v", name, c.who, c.status, err, c.want)
			}
		}
	}
}
