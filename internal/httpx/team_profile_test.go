package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"maps"
	"mime/multipart"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

const logoCDN = "https://cdn.example.test"

const (
	profileWeb    = "/UYELER/ARGE/WEBLAB"
	profileFront  = "/UYELER/ARGE/WEBLAB/FRONT"
	profileMobi   = "/UYELER/ARGE/MOBILAB"
	profileSecure = "/UYELER/ARGE/WEBLAB/SECURE"
)

func (e *delegationEnv) profile(as, path, body string) rawResponse {
	e.t.Helper()
	return e.send(e.token(as), fiber.MethodPatch, e.group(path)+"/profile", body)
}

// logo is a Media the person uploaded, a square team_logo but for change.
func (e *delegationEnv) logo(by string, change func(*media.Media)) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	m := media.Media{ID: id, Name: "logo.png", Type: "image/png", Kind: media.KindImage, Key: "images/" + id.String() + ".png",
		UploadedBy: e.people[by], Purpose: media.PurposeTeamLogo, Width: 600, Height: 600}
	if change != nil {
		change(&m)
	}
	if _, err := e.media.Create(context.Background(), m); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *delegationEnv) mediaStatus(id uuid.UUID) media.Status {
	e.t.Helper()
	m, err := e.media.GetIncludingDeleted(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m.Status
}

func (e *delegationEnv) attributes(path string) map[string]string {
	e.t.Helper()
	g, err := e.dir.GetGroup(context.Background(), e.ids[path])
	if err != nil {
		e.t.Fatal(err)
	}
	return maps.Clone(g.Attributes)
}

func logoBody(id uuid.UUID) string { return `{"logoMediaId":"` + id.String() + `"}` }

// Who writes a Team's profile: its Leader and coordinator, the Leader of a
// Team above and Privileged; never a Sub-team's Leader above them, a
// sibling's, a member, or a Leader on a protected Group.
func TestTeamProfileAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		as, path string
		status   int
		code     string
	}{
		{"webLeader", profileWeb, fiber.StatusOK, ""},
		{"webCoord", profileWeb, fiber.StatusOK, ""},
		{"webLeader", profileFront, fiber.StatusOK, ""},
		{"frontLeader", profileFront, fiber.StatusOK, ""},
		{"yk", profileMobi, fiber.StatusOK, ""},
		{"yk", profileSecure, fiber.StatusOK, ""},
		{"frontLeader", profileWeb, fiber.StatusForbidden, ""},
		{"mobLeader", profileWeb, fiber.StatusForbidden, ""},
		{"webLeader", profileMobi, fiber.StatusForbidden, ""},
		{"member", profileWeb, fiber.StatusForbidden, ""},
		{"frontMember", profileFront, fiber.StatusForbidden, ""},
		{"outsider", profileWeb, fiber.StatusForbidden, ""},
		{"webLeader", profileSecure, fiber.StatusForbidden, authz.RefusalProtectedGroup},
		// Only a Team has a profile.
		{"yk", "/UYELER/ARGE", fiber.StatusBadRequest, ""},
		{"yk", "/UYELER/YK", fiber.StatusBadRequest, ""},
		{"yk", profileWeb + "/LIDERLER", fiber.StatusBadRequest, ""},
	} {
		e := newDelegationEnv(t, delegationSetup{on: true})
		name := tc.as + " on " + tc.path
		before := e.attributes(tc.path)
		wantStatus(t, name, e.profile(tc.as, tc.path, `{"descriptionTr":"Kısa açıklama"}`), tc.status, tc.code)
		// A logo of their own opens nothing either.
		wantStatus(t, name+", logo", e.profile(tc.as, tc.path, logoBody(e.logo(tc.as, nil))), tc.status, tc.code)
		if tc.status != fiber.StatusOK && !maps.Equal(before, e.attributes(tc.path)) {
			t.Errorf("%s: a refused write left %v", name, e.attributes(tc.path))
		}
	}

	e := newDelegationEnv(t, delegationSetup{on: true})
	wantStatus(t, "no token", e.send("", fiber.MethodPatch, e.group(profileWeb)+"/profile", `{"displayNameTr":"X"}`), fiber.StatusUnauthorized, "")
	wantStatus(t, "a Privileged reader", e.send(e.token("outsider", "/UYELER/DK"), fiber.MethodPatch, e.group(profileWeb)+"/profile", `{"displayNameTr":"X"}`), fiber.StatusForbidden, "")
	off := newDelegationEnv(t, delegationSetup{on: false})
	wantStatus(t, "delegation off, the Leader", off.profile("webLeader", profileWeb, `{"displayNameTr":"X"}`), fiber.StatusForbidden, "")
	wantStatus(t, "delegation off, YK", off.profile("yk", profileWeb, `{"displayNameTr":"X"}`), fiber.StatusOK, "")
}

// Only the profile's own fields are taken: an attribute that stays
// Privileged's, alone or beside a good field, is 400 and nothing is written.
func TestTeamProfileRefusesOtherFields(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	before, rows := e.attributes(profileWeb), len(e.audit.Rows())
	for _, field := range []string{
		`"public_listing":"true"`, `"publicListing":true`, `"public_leaders":"true"`, `"publicLeaders":true`,
		`"team_door_scan":"true"`, `"teamDoorScan":true`, `"competitionManagers":"members"`, `"team_competition_manage":"true"`,
		`"display_name_tr":"X"`, `"logo_media_id":"` + uuid.NewString() + `"`, `"name":"X"`, `"attributes":{"public_listing":"true"}`, `"x":"1"`,
	} {
		for _, as := range []string{"webLeader", "yk"} {
			for _, body := range []string{`{` + field + `}`, `{"displayNameTr":"Yeni ad",` + field + `}`} {
				wantStatus(t, as+" "+body, e.profile(as, profileWeb, body), fiber.StatusBadRequest, "invalid_body")
			}
		}
	}
	for body, code := range map[string]string{
		``: "invalid_body", `[]`: "invalid_body", `{"displayNameTr":5}`: "invalid_body", `{"logoMediaId":"logo"}`: "invalid_body",
		`{"displayNameTr":"X"}{"displayNameTr":"Y"}`: "invalid_body",
		// Read, but it asks for nothing.
		`{}`: "", `null`: "",
	} {
		wantStatus(t, body, e.profile("yk", profileWeb, body), fiber.StatusBadRequest, code)
	}
	if after := e.attributes(profileWeb); !maps.Equal(before, after) || len(e.audit.Rows()) != rows {
		t.Fatalf("a 400 wrote %v, %d rows", after, len(e.audit.Rows())-rows)
	}
}

// A profile's texts are short plain text; the refusal names the field.
func TestTeamProfileTexts(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	for _, tc := range []struct {
		field, value, reason string
		max                  float64
	}{
		{"displayNameTr", strings.Repeat("ş", 65), identity.ProfileTooLong, 64},
		{"displayNameEn", strings.Repeat("a", 65), identity.ProfileTooLong, 64},
		{"descriptionTr", strings.Repeat("ş", 256), identity.ProfileTooLong, 255},
		{"descriptionEn", strings.Repeat("a", 256), identity.ProfileTooLong, 255},
		{"displayNameTr", "Web<b>Lab</b>", identity.ProfileInvalidCharacters, 0},
		{"descriptionTr", "iki\nsatır", identity.ProfileInvalidCharacters, 0},
		{"descriptionEn", "nul\x00", identity.ProfileInvalidCharacters, 0},
		{"displayNameEn", "Web\u202eLab", identity.ProfileInvalidCharacters, 0},
	} {
		body, err := json.Marshal(map[string]string{tc.field: tc.value})
		if err != nil {
			t.Fatal(err)
		}
		got := e.profile("webLeader", profileWeb, string(body))
		wantStatus(t, tc.field+" "+tc.reason, got, fiber.StatusBadRequest, "team_profile_invalid")
		problem := got.problem()
		if max, _ := problem["max"].(float64); problem["field"] != tc.field || problem["reason"] != tc.reason || max != tc.max {
			t.Errorf("%s: %s", tc.field, got.body)
		}
	}
	name, about := strings.Repeat("ş", 64), strings.Repeat("ğ", 255)
	got := e.profile("webLeader", profileWeb, `{"displayNameTr":"  `+name+` ","descriptionTr":"`+about+`"}`)
	wantStatus(t, "the longest", got, fiber.StatusOK, "")
	if attrs := e.attributes(profileWeb); attrs["display_name_tr"] != name || attrs["description_tr"] != about {
		t.Errorf("stored %v", attrs)
	}
}

// A text sent as it is stored is not checked: a value older than the rules
// does not refuse a logo sent along with it, and stays as it is.
func TestTeamProfileKeepsAnOlderText(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	older := map[string]string{"display_name_tr": strings.Repeat("ş", 70), "description_tr": " iki\nsatır "}
	for name, value := range older {
		e.setAttribute(profileWeb, name, value)
	}
	body := func(name, about string, logo uuid.UUID) string {
		b, err := json.Marshal(map[string]any{"displayNameTr": name, "descriptionTr": about, "logoMediaId": logo})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	logo := e.logo("webLeader", nil)
	wantStatus(t, "a new older-style text", e.profile("webLeader", profileWeb, body(older["display_name_tr"], "üç\nsatır", logo)),
		fiber.StatusBadRequest, "team_profile_invalid")
	if attrs := e.attributes(profileWeb); attrs["logo_media_id"] != "" || e.mediaStatus(logo) == media.StatusAttached {
		t.Fatalf("a 400 linked the logo: %v", attrs)
	}
	wantStatus(t, "the whole form with a new logo", e.profile("webLeader", profileWeb, body(older["display_name_tr"], "iki\nsatır", logo)), fiber.StatusOK, "")
	attrs := e.attributes(profileWeb)
	if attrs["logo_media_id"] != logo.String() || attrs["display_name_tr"] != older["display_name_tr"] || attrs["description_tr"] != older["description_tr"] {
		t.Errorf("attributes %v", attrs)
	}
}

// Keycloak stores 255 characters of an attribute value, bytes aside: a
// longer one in the whole map is a 400 that names it, with no row.
func TestGroupAttributeTooLong(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	before, rows := e.attributes(profileWeb), len(e.audit.Rows())
	send := func(value string) rawResponse {
		return e.send(e.token("yk"), fiber.MethodPatch, e.group(profileWeb), `{"attributes":{"note":"`+value+`"}}`)
	}
	got := send(strings.Repeat("ş", 256))
	wantStatus(t, "256 characters", got, fiber.StatusBadRequest, "group_attribute_too_long")
	if problem := got.problem(); problem["attribute"] != "note" || problem["max"] != float64(255) {
		t.Errorf("problem %s", got.body)
	}
	if !maps.Equal(before, e.attributes(profileWeb)) || len(e.audit.Rows()) != rows {
		t.Error("a 400 wrote")
	}
	wantStatus(t, "255 characters", send(strings.Repeat("ş", 255)), fiber.StatusOK, "")
}

// A write keeps every attribute it does not name, clears what null or ""
// names, and is a team.profile row with what changed; one that changes
// nothing writes neither.
func TestTeamProfileMergesAndRecords(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	kept := map[string]string{"public_listing": "true", "public_leaders": "true", "team_door_scan": "true",
		"team_competition_manage": "true", "hand_made": "x"}
	for name, value := range kept {
		e.setAttribute(profileWeb, name, value)
	}
	e.setAttribute(profileWeb, "display_name_tr", "Eski ad")
	e.setAttribute(profileWeb, "description_en", "Old")

	got := e.profile("webLeader", profileWeb, `{"displayNameTr":"Yeni ad","descriptionTr":"Kısa","descriptionEn":null}`)
	wantStatus(t, "write", got, fiber.StatusOK, "")
	if want := `{"displayNameTr":"Yeni ad","displayNameEn":"","descriptionTr":"Kısa","descriptionEn":""}`; string(got.body) != want {
		t.Errorf("answer %s, want %s", got.body, want)
	}
	want := maps.Clone(kept)
	want["display_name_tr"], want["description_tr"] = "Yeni ad", "Kısa"
	if attrs := e.attributes(profileWeb); !maps.Equal(attrs, want) {
		t.Errorf("attributes %v, want %v", attrs, want)
	}
	rows := e.audit.Rows()
	row := rows[len(rows)-1]
	if row.Action != teamaudit.ActionTeamProfile || row.Outcome != teamaudit.OutcomeOK || row.GroupPath != profileWeb ||
		row.Actor.Basis != teamaudit.BasisLeader || row.Actor.ID != e.people["webLeader"] {
		t.Errorf("row %+v", row)
	}
	if want := map[string]string{"display_name_tr": "Eski ad", "description_en": "Old"}; !maps.Equal(nonEmpty(row.Before.Attributes), want) {
		t.Errorf("before %v", row.Before.Attributes)
	}
	if want := map[string]string{"display_name_tr": "Yeni ad", "description_tr": "Kısa"}; !maps.Equal(nonEmpty(row.After.Attributes), want) {
		t.Errorf("after %v", row.After.Attributes)
	}
	if len(row.Before.OtherAttributes) != 0 {
		t.Errorf("others %v", row.Before.OtherAttributes)
	}

	ops := len(e.dir.Ops)
	wantStatus(t, "the same again", e.profile("webLeader", profileWeb, `{"displayNameTr":"Yeni ad","descriptionEn":""}`), fiber.StatusOK, "")
	if len(e.audit.Rows()) != len(rows) || slices.Contains(e.dir.Ops[ops:], "UpdateGroup") {
		t.Error("a write that changes nothing was written")
	}

	wantStatus(t, "a sibling's Leader", e.profile("mobLeader", profileWeb, `{"displayNameTr":"Olmaz"}`), fiber.StatusForbidden, "")
	rows = e.audit.Rows()
	if row := rows[len(rows)-1]; row.Action != teamaudit.ActionTeamProfile || row.Outcome != teamaudit.OutcomeDenied {
		t.Errorf("the refusal's row %+v", row)
	}
}

func nonEmpty(attrs map[string]string) map[string]string {
	out := maps.Clone(attrs)
	maps.DeleteFunc(out, func(_, value string) bool { return value == "" })
	return out
}

// Profile writes, settings writes and Privileged's whole-map writes of one
// Team at the same time: each reads the Group again under the lock, so none
// puts another's old value back.
func TestTeamProfileWritesDoNotLoseEachOther(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	leader, yk := e.token("webLeader"), e.token("yk")
	group := e.group(profileWeb)
	for round := range 20 {
		name, about := fmt.Sprintf("Ad %d", round), fmt.Sprintf("About %d", round)
		managers := []string{"leaders", "members"}[round%2]
		var wg sync.WaitGroup
		for _, w := range []struct{ token, method, path, body string }{
			{leader, fiber.MethodPatch, group + "/profile", `{"displayNameTr":"` + name + `"}`},
			{yk, fiber.MethodPatch, group + "/profile", `{"descriptionEn":"` + about + `"}`},
			{yk, fiber.MethodPut, group + "/settings", `{"competitionManagers":"` + managers + `"}`},
		} {
			wg.Go(func() {
				if got := e.send(w.token, w.method, w.path, w.body); got.status != fiber.StatusOK {
					t.Errorf("%s: %d %s", w.body, got.status, got.body)
				}
			})
		}
		wg.Wait()
		attrs := e.attributes(profileWeb)
		if attrs["display_name_tr"] != name || attrs["description_en"] != about || attrs["team_competition_manage"] != fmt.Sprint(managers == "members") {
			t.Fatalf("round %d: %v", round, attrs)
		}
	}
}

// A logo is the caller's own upload, whoever they are; someone else's is
// refused exactly as one that does not exist.
func TestTeamProfileLogoIsTheCallersOwn(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	archived := e.logo("webLeader", nil)
	if err := e.media.Archive(context.Background(), archived, nil); err != nil {
		t.Fatal(err)
	}
	before, rows := e.attributes(profileWeb), len(e.audit.Rows())
	unknown := uuid.New()
	for _, tc := range []struct {
		name, as string
		id       uuid.UUID
		code     string
	}{
		{"no such Media", "webLeader", unknown, "media_not_linkable"},
		{"a member's logo", "webLeader", e.logo("member", nil), "media_not_linkable"},
		{"another Leader's logo", "webLeader", e.logo("mobLeader", nil), "media_not_linkable"},
		{"YK with the Leader's logo", "yk", e.logo("webLeader", nil), "media_not_linkable"},
		{"someone else's file of another purpose", "webLeader", e.logo("member", func(m *media.Media) { m.Purpose = media.PurposeEventCover }), "media_not_linkable"},
		{"an upload whose uploader is erased", "webLeader", e.logo("webLeader", func(m *media.Media) { m.UploadedBy = uuid.Nil }), "media_not_linkable"},
		{"an archived one", "webLeader", archived, "media_not_linkable"},
		{"their own cover", "webLeader", e.logo("webLeader", func(m *media.Media) { m.Purpose = media.PurposeEventCover }), "media_purpose_mismatch"},
		{"their own upload without a purpose", "webLeader", e.logo("webLeader", func(m *media.Media) { m.Purpose = media.PurposeLegacy }), "media_purpose_mismatch"},
		{"a wide one", "webLeader", e.logo("webLeader", func(m *media.Media) { m.Width = 601 }), "media_not_square"},
	} {
		got := e.profile(tc.as, profileWeb, `{"displayNameTr":"Yeni ad","logoMediaId":"`+tc.id.String()+`"}`)
		wantStatus(t, tc.name, got, fiber.StatusUnprocessableEntity, tc.code)
		problem := got.problem()
		if problem["mediaId"] != tc.id.String() || problem["role"] != "team_logo" {
			t.Errorf("%s: %s", tc.name, got.body)
		}
		if _, told := problem["purpose"]; told != (tc.code == "media_purpose_mismatch") {
			t.Errorf("%s: %s tells the purpose", tc.name, got.body)
		}
		// Privileged's whole-map route passes the same check.
		if tc.as == "yk" {
			wantStatus(t, tc.name+", PATCH /v1/groups", e.send(e.token("yk"), fiber.MethodPatch, e.group(profileWeb),
				`{"attributes":{"logo_media_id":"`+tc.id.String()+`"}}`), fiber.StatusUnprocessableEntity, tc.code)
		}
		if tc.id != unknown && e.mediaStatus(tc.id) == media.StatusAttached {
			t.Errorf("%s: linked", tc.name)
		}
	}
	if after := e.attributes(profileWeb); !maps.Equal(before, after) || len(e.audit.Rows()) != rows {
		t.Fatalf("a refused logo wrote %v, %d rows", after, len(e.audit.Rows())-rows)
	}
}

type logoAnswer struct {
	Team      string                        `json:"team"`
	LogoURL   string                        `json:"logoUrl"`
	LogoSizes map[string]media.ImageAddress `json:"logoSizes"`
}

func (e *delegationEnv) publicTeam(code string) (logoAnswer, string) {
	e.t.Helper()
	got := e.send("", fiber.MethodGet, "/v1/teams", "")
	var teams []logoAnswer
	if err := json.Unmarshal(got.body, &teams); err != nil || got.status != fiber.StatusOK {
		e.t.Fatalf("teams: %d %s", got.status, got.body)
	}
	i := slices.IndexFunc(teams, func(team logoAnswer) bool { return team.Team == code })
	if i < 0 {
		e.t.Fatalf("%s is not in %s", code, got.body)
	}
	return teams[i], string(got.body)
}

// The logo's way: linked, shown on the public lists, replaced (the old one
// is let go), sent again by another manager, removed; and Privileged's
// whole-map write moves the link the same way.
func TestTeamProfileLogoLifecycle(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	e.setAttribute(profileWeb, "public_listing", "true")
	if _, body := e.publicTeam("WEBLAB"); strings.Contains(body, "logo") {
		t.Fatalf("a Team without a logo: %s", body)
	}

	first := e.logo("webLeader", nil)
	got := e.profile("webLeader", profileWeb, logoBody(first))
	wantStatus(t, "first logo", got, fiber.StatusOK, "")
	url := logoCDN + "/images/" + first.String() + ".png"
	var answer struct {
		LogoMediaID uuid.UUID `json:"logoMediaId"`
		logoAnswer
	}
	if err := json.Unmarshal(got.body, &answer); err != nil || answer.LogoMediaID != first || answer.LogoURL != url {
		t.Fatalf("answer %s %v", got.body, err)
	}
	rows := e.audit.Rows()
	if row := rows[len(rows)-1]; row.Action != teamaudit.ActionTeamProfile || row.After.Attributes["logo_media_id"] != first.String() {
		t.Errorf("row %+v", row)
	}
	if e.mediaStatus(first) != media.StatusAttached {
		t.Fatalf("the logo is %s", e.mediaStatus(first))
	}
	if team, body := e.publicTeam("WEBLAB"); team.LogoURL != url || team.LogoSizes["card"].URL == "" || team.LogoSizes["page"].URL == "" {
		t.Errorf("teams %s", body)
	}
	var roster logoAnswer
	if got := e.send("", fiber.MethodGet, "/v1/teams/WEBLAB/members", ""); json.Unmarshal(got.body, &roster) != nil || roster.LogoURL != url || len(roster.LogoSizes) != 2 {
		t.Errorf("roster %d %s", got.status, got.body)
	}

	// A form that sends the whole profile keeps the logo another uploaded.
	wantStatus(t, "the coordinator sends it again", e.profile("webCoord", profileWeb,
		`{"displayNameTr":"Web Lab","logoMediaId":"`+first.String()+`"}`), fiber.StatusOK, "")
	wantStatus(t, "YK sends the map again", e.send(e.token("yk"), fiber.MethodPatch, e.group(profileWeb),
		`{"attributes":{"public_listing":"true","logo_media_id":"`+first.String()+`"}}`), fiber.StatusOK, "")
	if e.mediaStatus(first) != media.StatusAttached {
		t.Fatal("sent again, the logo was let go")
	}
	// On another Team it is a new link, and not theirs to make.
	wantStatus(t, "the coordinator on a Sub-team", e.profile("webCoord", profileFront, logoBody(first)), fiber.StatusUnprocessableEntity, "media_not_linkable")

	second := e.logo("webCoord", nil)
	wantStatus(t, "second logo", e.profile("webCoord", profileWeb, logoBody(second)), fiber.StatusOK, "")
	if e.mediaStatus(first) != media.StatusDetached || e.mediaStatus(second) != media.StatusAttached {
		t.Fatalf("replaced: first %s, second %s", e.mediaStatus(first), e.mediaStatus(second))
	}
	third := e.logo("yk", nil)
	wantStatus(t, "YK's logo by the map", e.send(e.token("yk"), fiber.MethodPatch, e.group(profileWeb),
		`{"attributes":{"public_listing":"true","logo_media_id":"`+third.String()+`"}}`), fiber.StatusOK, "")
	if e.mediaStatus(second) != media.StatusDetached || e.mediaStatus(third) != media.StatusAttached {
		t.Fatalf("by the map: second %s, third %s", e.mediaStatus(second), e.mediaStatus(third))
	}
	wantStatus(t, "not an id by the map", e.send(e.token("yk"), fiber.MethodPatch, e.group(profileWeb),
		`{"attributes":{"public_listing":"true","logo_media_id":"logo.svg"}}`), fiber.StatusBadRequest, "")
	wantStatus(t, "removed", e.profile("webLeader", profileWeb, `{"logoMediaId":null}`), fiber.StatusOK, "")
	if _, body := e.publicTeam("WEBLAB"); e.mediaStatus(third) != media.StatusDetached || strings.Contains(body, "logo") {
		t.Errorf("removed: %s, %s", e.mediaStatus(third), body)
	}

	// An attribute written past core names a logo nothing linked: not shown.
	e.setAttribute(profileWeb, "logo_media_id", e.logo("member", nil).String())
	if _, body := e.publicTeam("WEBLAB"); strings.Contains(body, "logo") {
		t.Errorf("an unlinked logo is shown: %s", body)
	}
}

// A logo's link follows what the directory holds when the write fails.
func TestTeamProfileLogoOfAFailedWrite(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	first, second := e.logo("webLeader", nil), e.logo("webLeader", nil)
	wantStatus(t, "first", e.profile("webLeader", profileWeb, logoBody(first)), fiber.StatusOK, "")
	e.audit.SetUnavailable(true)
	wantStatus(t, "audit down", e.profile("webLeader", profileWeb, logoBody(second)), fiber.StatusServiceUnavailable, "audit_unavailable")
	if e.attributes(profileWeb)["logo_media_id"] != first.String() || e.mediaStatus(first) != media.StatusAttached || e.mediaStatus(second) == media.StatusAttached {
		t.Fatalf("after the failure: %v, first %s, second %s", e.attributes(profileWeb), e.mediaStatus(first), e.mediaStatus(second))
	}
	e.audit.SetUnavailable(false)
	// A rename refused after the logo's check leaves no link either.
	mine := e.logo("yk", nil)
	wantStatus(t, "a taken name", e.send(e.token("yk"), fiber.MethodPatch, e.group(profileWeb),
		`{"name":"MOBILAB","attributes":{"logo_media_id":"`+mine.String()+`"}}`), fiber.StatusConflict, "name_taken")
	if e.mediaStatus(mine) == media.StatusAttached || e.mediaStatus(first) != media.StatusAttached {
		t.Fatalf("after the refused rename: first %s, new %s", e.mediaStatus(first), e.mediaStatus(mine))
	}
}

// A Team deleted with the Groups under it lets its logo go.
func TestTeamLogoGoesWithTheTeam(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	created := e.send(e.token("webLeader"), fiber.MethodPost, e.group(profileWeb)+"/children", `{"code":"DOCS","displayNameTr":"Belgeler"}`)
	wantStatus(t, "Sub-team", created, fiber.StatusCreated, "")
	docs := profileWeb + "/DOCS"
	e.ids[docs] = groupsSampleCreated(t, created.body)
	logo := e.logo("webLeader", nil)
	wantStatus(t, "logo", e.profile("webLeader", docs, logoBody(logo)), fiber.StatusOK, "")
	wantStatus(t, "delete", e.send(e.token("webLeader"), fiber.MethodDelete, e.group(docs), ""), fiber.StatusNoContent, "")
	if got := e.mediaStatus(logo); got != media.StatusDetached {
		t.Fatalf("the deleted Team's logo is %s", got)
	}
}

// A logo is uploaded as a team_logo by anyone signed in: PNG and WebP, 1
// MiB, never an SVG; and what core stored is what the profile links.
func TestTeamLogoUpload(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	upload := func(as string, file []byte) rawResponse {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		err := form.WriteField("purpose", "team_logo")
		part, partErr := form.CreateFormFile("file", "logo")
		_, writeErr := part.Write(file)
		if err := errors.Join(err, partErr, writeErr, form.Close()); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(fiber.MethodPost, "/v1/media", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+e.token(as))
		resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw bytes.Buffer
		if _, err := raw.ReadFrom(resp.Body); err != nil {
			t.Fatal(err)
		}
		return rawResponse{status: resp.StatusCode, body: raw.Bytes()}
	}
	picture := func(w, h int) []byte {
		t.Helper()
		var out bytes.Buffer
		if err := png.Encode(&out, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	stored := func(got rawResponse) uuid.UUID {
		t.Helper()
		wantStatus(t, "upload", got, fiber.StatusCreated, "")
		var m struct {
			ID uuid.UUID `json:"id"`
		}
		if err := json.Unmarshal(got.body, &m); err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	wantStatus(t, "an SVG", upload("webLeader", []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"/>`)), fiber.StatusUnsupportedMediaType, "media_type_not_allowed")
	wantStatus(t, "past 1 MiB", upload("webLeader", append(picture(8, 8), make([]byte, 1<<20)...)), fiber.StatusRequestEntityTooLarge, "media_too_large")
	wantStatus(t, "square", e.profile("webLeader", profileWeb, logoBody(stored(upload("webLeader", picture(300, 300))))), fiber.StatusOK, "")
	wantStatus(t, "wide", e.profile("webLeader", profileWeb, logoBody(stored(upload("webLeader", picture(300, 200))))), fiber.StatusUnprocessableEntity, "media_not_square")
	wantStatus(t, "a member's", e.profile("webLeader", profileWeb, logoBody(stored(upload("member", picture(300, 300))))), fiber.StatusUnprocessableEntity, "media_not_linkable")
}
