package competition_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

func TestSubmissionInputIsCheckedFirst(t *testing.T) {
	t.Parallel()
	subs, c := submissionsOver(t)
	person := authz.Principal{ID: uuid.NewString()}
	refused := func(name string, in competition.SubmissionInput, want competition.InvalidReason) {
		t.Helper()
		if _, _, err := subs.Submit(t.Context(), person, c.ID, c.Stages[0].ID, in); !errors.Is(err, want) || !errors.Is(err, competition.ErrInvalid) {
			t.Errorf("%s: %v, want %s", name, err, want)
		}
	}
	for name, address := range map[string]string{
		"empty": " ", "http": "http://example.com", "no scheme": "example.com/x", "script": "javascript:alert(1)", "data": "data:text/html,x",
		"file": "file:///etc/passwd", "no host": "https:///x", "only a port": "https://:443/x", "credentials": "https://ada:pw@example.com",
		"a name": "https://ada@example.com", "a space": "https://example.com/a b", "a line": "https://example.com/a\nb",
		"turned text": "https://example.com/\u202egpj.exe", "too long": "https://example.com/" + strings.Repeat("a", competition.MaxSubmissionLinkRunes),
	} {
		refused(name, competition.SubmissionInput{Links: []string{address}}, competition.ErrLinkInvalid)
	}
	refused("nothing", competition.SubmissionInput{}, competition.ErrSubmissionEmpty)
	refused("many links", competition.SubmissionInput{Links: slices.Repeat([]string{"https://example.com"}, competition.MaxSubmissionLinks+1)}, competition.ErrTooManyLinks)
	file := uuid.New()
	refused("a file twice", competition.SubmissionInput{Files: []uuid.UUID{file, file}}, competition.ErrDuplicateFile)
	refused("many files", competition.SubmissionInput{Files: make([]uuid.UUID, competition.MaxSubmissionFiles+1)}, competition.ErrTooManyFiles)

	if _, _, err := subs.Submit(t.Context(), authz.Principal{ID: uuid.NewString(), ServiceAccount: true}, c.ID, c.Stages[0].ID,
		competition.SubmissionInput{Links: []string{"https://example.com"}}); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a service account: %v", err)
	}
}
