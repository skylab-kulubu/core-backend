package problemreport

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

type owners map[string]uuid.UUID

func (o owners) ProblemReportOwner(_ context.Context, app string) (uuid.UUID, error) {
	if app == "down" {
		return uuid.Nil, errors.New("directory detail")
	}
	return o[app], nil
}

type capture struct {
	reporter, team uuid.UUID
	hash           []byte
	input          Input
}

func (s *capture) Create(_ context.Context, person, team uuid.UUID, in Input, hash []byte) (Report, error) {
	s.reporter, s.team, s.input, s.hash = person, team, in, hash
	return Report{}, nil
}
func (s *capture) Mine(_ context.Context, person uuid.UUID) ([]Report, error) {
	s.reporter = person
	return nil, nil
}

func TestProblemReportOwnerAndIdentity(t *testing.T) {
	ctx := context.Background()
	person, team := uuid.New(), uuid.New()
	p := authz.Principal{ID: person.String()}
	store := &capture{}
	svc := NewService(store, owners{"skyapp": team})
	in := Input{App: "skyapp", Kind: "bug", Description: " Uygulama açılmıyor. "}
	for _, bad := range []authz.Principal{{}, {ID: "not-a-person"}, {ID: uuid.Nil.String()}, {ID: p.ID, ServiceAccount: true}, {ID: p.ID, Product: "service"}} {
		if _, err := svc.Create(ctx, bad, in, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("create: %v", err)
		}
		if _, err := svc.Mine(ctx, bad); !errors.Is(err, ErrForbidden) {
			t.Fatalf("mine: %v", err)
		}
	}
	for app, want := range map[string]error{"unknown": ErrAppUnknown, "down": ErrUnavailable} {
		bad := in
		bad.App = app
		if _, err := svc.Create(ctx, p, bad, ""); err != want {
			t.Fatalf("owner: %v", err)
		}
	}
	if store.reporter != uuid.Nil {
		t.Fatal("rejected request reached the store")
	}
	if _, err := svc.Create(ctx, p, in, " key "); err != nil {
		t.Fatal(err)
	}
	if store.reporter != person || store.team != team || store.input.Description != "Uygulama açılmıyor." || len(store.hash) != 32 {
		t.Fatal("wrong subject, owner, text or digest")
	}
	store.reporter = uuid.Nil
	if _, err := svc.Mine(ctx, p); err != nil || store.reporter != person {
		t.Fatalf("mine: %v", err)
	}
}

func TestProblemReportValidation(t *testing.T) {
	ctx := context.Background()
	p := authz.Principal{ID: uuid.NewString()}
	svc := NewService(&capture{}, owners{"skyapp": uuid.New()})
	valid := Input{App: "skyapp", Kind: "suggestion", Description: strings.Repeat("ş", 10)}
	for _, n := range []int{10, 2000} {
		in := valid
		in.Description = strings.Repeat("🌙", n)
		in.Context.Screen = strings.Repeat("ş", 100)
		if _, err := svc.Create(ctx, p, in, strings.Repeat("a", 128)); err != nil {
			t.Fatal(err)
		}
	}
	tooLong := strings.Repeat("ş", 101)
	for _, field := range []string{"appVersion", "platform", "osVersion", "device", "locale", "screen"} {
		in := valid
		if err := json.Unmarshal([]byte(`{"`+field+`":"`+tooLong+`"}`), &in.Context); err != nil {
			t.Fatal(err)
		}
		_, err := svc.Create(ctx, p, in, "")
		var invalid *InvalidError
		if !errors.As(err, &invalid) || len(invalid.Fields) != 1 || invalid.Fields[0] != "context."+field {
			t.Errorf("accepted context field %s", field)
		}
	}
	for _, change := range []func(*Input){
		func(in *Input) { in.Description = " 123456789 " },
		func(in *Input) { in.Description = strings.Repeat("ş", 2001) },
		func(in *Input) { in.Description = "sensitive body\x00" },
		func(in *Input) { in.Kind = "unknown" },
		func(in *Input) { in.MediaIDs = []uuid.UUID{uuid.New()} },
	} {
		in := valid
		change(&in)
		_, err := svc.Create(ctx, p, in, "")
		var invalid *InvalidError
		if !errors.As(err, &invalid) || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("invalid input: %v", err)
		}
	}
	if _, err := svc.Create(ctx, p, valid, strings.Repeat("k", 129)); err == nil {
		t.Fatal("long key")
	}
	for _, body := range []string{`{"reporterId":"not me"}`, `{"context":{"userAgent":"private"}}`, `{"context":{"ip":"private"}}`, `{} {}`, `null`, `[]`} {
		var in Input
		if err := json.Unmarshal([]byte(body), &in); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("unrecognized input was accepted or echoed")
		}
	}
}
