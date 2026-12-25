package handlers_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

type clubMembershipMails struct {
	id, by uuid.UUID
	m      membership.Membership
	err    error
}

func (s *clubMembershipMails) ResendMail(_ context.Context, id, by uuid.UUID) (membership.Membership, error) {
	s.id, s.by = id, by
	return s.m, s.err
}

// recorders lets the holders of one role record memberships.
type recorders struct{ authz.Authorizer }

func (recorders) Allow(p authz.Principal, r authz.Resource, a authz.Action) bool {
	return r.Type == authz.TypeMembership && a == authz.Create && len(p.Roles) == 1 && p.Roles[0] == "records"
}

func TestResendMembershipMail(t *testing.T) {
	t.Parallel()
	person, record := uuid.New(), uuid.New()
	last := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	written := membership.Membership{ID: record, Name: "Ada Örnek", Email: "ada@example.test", MailSends: 2, MailLastAt: &last}
	may, mayNot := authn.Identity{ID: person, Roles: []string{"records"}}, authn.Identity{ID: person}
	for _, tc := range []struct {
		name   string
		who    *authn.Identity
		id     string
		err    error
		status int
		code   string
	}{
		{"sent", &may, record.String(), nil, 202, ""},
		{"no token", nil, record.String(), nil, 401, "token_missing"},
		{"no right", &mayNot, record.String(), nil, 403, "forbidden"},
		{"a service", &authn.Identity{ID: person, Roles: may.Roles, ServiceAccount: true}, record.String(), nil, 403, "forbidden"},
		{"no id", &may, "bir", nil, 400, "invalid_id"},
		{"no record", &may, record.String(), membership.ErrNotFound, 404, "not_found"},
		{"an inactive account", &may, record.String(), membership.ErrForbidden, 403, "forbidden"},
		{"cancelled", &may, record.String(), membership.ErrAlreadyCancelled, 409, "membership_already_cancelled"},
		{"linked", &may, record.String(), membership.ErrNotUnlinked, 409, "membership_not_unlinked"},
		{"the last one went", &may, record.String(), membership.ErrMailLimit, 409, "membership_mail_limit"},
		{"too soon", &may, record.String(), membership.ErrMailTooSoon, 429, "membership_mail_too_soon"},
		{"a broken database", &may, record.String(), errors.New("broken"), 500, ""},
	} {
		mails := &clubMembershipMails{m: written, err: tc.err}
		app := fiber.New()
		app.Post("/v1/memberships/:id/resend-mail", func(c fiber.Ctx) error {
			if tc.who != nil {
				c.Locals(authn.LocalsIdentity, *tc.who)
			}
			return c.Next()
		}, handlers.NewClubMembershipMailHandler(mails, recorders{}).Resend)
		res, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/memberships/"+tc.id+"/resend-mail", nil))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var body struct{ Code string }
		if res.StatusCode < 500 && json.Unmarshal(raw, &body) != nil || res.StatusCode != tc.status || body.Code != tc.code {
			t.Errorf("%s: %d %s", tc.name, res.StatusCode, raw)
		}
		if asked := mails.id == record && mails.by == person; asked != (tc.status == 202 || tc.err != nil) {
			t.Errorf("%s: asked for %s by %s", tc.name, mails.id, mails.by)
		}
		if tc.status == 202 && string(raw) != `{"id":"`+record.String()+`","mailSends":2,"mailLastAt":"2026-12-25T09:00:00Z"}` || strings.Contains(string(raw), "ada@") {
			t.Errorf("%s: answered %s", tc.name, raw)
		}
	}
}
