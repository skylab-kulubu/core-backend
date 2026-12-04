package event_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// A change to a draft by someone who may not see it is answered as if the
// Event did not exist (ADR 0066): ErrNotFound, not ErrForbidden. The same
// person changing a published Event is refused for who they are.
func TestChangesToAnUnseenDraftAreNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	outsider := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/AILAB"}}
	media := []uuid.UUID{uuid.New()}
	changes := map[string]func(event.Service, uuid.UUID) error{
		"delete":  func(s event.Service, id uuid.UUID) error { return s.Delete(ctx, outsider, id) },
		"restore": func(s event.Service, id uuid.UUID) error { _, err := s.Restore(ctx, outsider, id); return err },
		"add images": func(s event.Service, id uuid.UUID) error {
			_, err := s.AddImages(ctx, outsider, id, media)
			return err
		},
		"remove images": func(s event.Service, id uuid.UUID) error {
			_, err := s.RemoveImages(ctx, outsider, id, media)
			return err
		},
		"add files": func(s event.Service, id uuid.UUID) error {
			_, err := s.AddFiles(ctx, outsider, id, event.Files, media)
			return err
		},
		"remove videos": func(s event.Service, id uuid.UUID) error {
			_, err := s.RemoveFiles(ctx, outsider, id, event.Videos, media)
			return err
		},
		"order files": func(s event.Service, id uuid.UUID) error {
			_, err := s.OrderFiles(ctx, outsider, id, event.Files, media)
			return err
		},
		"video poster": func(s event.Service, id uuid.UUID) error {
			_, err := s.SetVideoPoster(ctx, outsider, id, media[0], nil)
			return err
		},
		"season": func(s event.Service, id uuid.UUID) error {
			season := uuid.New()
			_, err := s.AssignSeason(ctx, outsider, id, &season)
			return err
		},
	}
	for name, change := range changes {
		for status, want := range map[event.Status]error{event.StatusDraft: event.ErrNotFound, event.StatusPublished: event.ErrForbidden} {
			store, svc := setup(t)
			created, err := store.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: status})
			if err != nil {
				t.Fatal(err)
			}
			if err := change(svc, created.ID); !errors.Is(err, want) || (want == event.ErrForbidden && errors.Is(err, event.ErrNotFound)) {
				t.Fatalf("%s on a %s Event: %v, want %v", name, status, err, want)
			}
		}
	}
}
