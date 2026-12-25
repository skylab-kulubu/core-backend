package httpx_test

import (
	"encoding/json"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

// The sample answers of the Group, Team audit record, public Team and
// forms report routes (api-belge 09, part C): each is called for real and
// its answer checked against the document.

// groupsSampleCreated is the id of the Group a sample answer created.
func groupsSampleCreated(t *testing.T, body []byte) string {
	t.Helper()
	var g identity.Group
	if err := json.Unmarshal(body, &g); err != nil {
		t.Fatal(err)
	}
	if g.ID == "" {
		t.Fatalf("no id in %s", body)
	}
	return g.ID
}

// YK manages the Groups: reads, creates, renames, opens a Sub-team and
// changes its code, names and removes Leaders, previews and makes a move,
// adds and removes a member, writes the Team settings and the client roles,
// and deletes the Sub-team.
func TestOpenAPISampleGroupsPrivileged(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	yk := e.token("yk")
	call := func(method, path, body string, status int, documented string) []byte {
		t.Helper()
		return wantDocumented(t, usersSampleCall(t, e.app, yk, method, path, body), status, method, documented)
	}
	weblab, mobilab, front := e.group("/UYELER/ARGE/WEBLAB"), e.group("/UYELER/ARGE/MOBILAB"), e.group("/UYELER/ARGE/WEBLAB/FRONT")

	call(fiber.MethodGet, "/v1/groups", "", fiber.StatusOK, "/groups")
	created := call(fiber.MethodPost, "/v1/groups", `{"name":"ROBOTLAB","parentId":"`+e.ids["/UYELER/ARGE"]+`"}`, fiber.StatusCreated, "/groups")
	robotlab := "/v1/groups/" + groupsSampleCreated(t, created)
	call(fiber.MethodPost, "/v1/groups", `{"name":""}`, fiber.StatusBadRequest, "/groups")
	call(fiber.MethodGet, weblab, "", fiber.StatusOK, "/groups/{groupId}")
	call(fiber.MethodGet, "/v1/groups/"+uuid.NewString(), "", fiber.StatusNotFound, "/groups/{groupId}")
	call(fiber.MethodPatch, robotlab, `{"name":"ROBOLAB","attributes":{"display_name_tr":"Robot Lab"}}`, fiber.StatusOK, "/groups/{groupId}")
	call(fiber.MethodPut, weblab+"/settings", `{"competitionManagers":"members"}`, fiber.StatusOK, "/groups/{groupId}/settings")
	call(fiber.MethodPut, weblab+"/settings", `{"membersManageCompetitors":true}`, fiber.StatusBadRequest, "/groups/{groupId}/settings")
	profile := weblab + "/profile"
	call(fiber.MethodPatch, profile, `{"displayNameTr":"Web Lab","descriptionEn":null,"logoMediaId":"`+e.logo("yk", nil).String()+`"}`, fiber.StatusOK, "/groups/{groupId}/profile")
	call(fiber.MethodPatch, profile, `{"public_listing":"true"}`, fiber.StatusBadRequest, "/groups/{groupId}/profile")
	call(fiber.MethodPatch, profile, `{"displayNameTr":"<b>"}`, fiber.StatusBadRequest, "/groups/{groupId}/profile")
	call(fiber.MethodPatch, profile, `{"logoMediaId":"`+e.logo("member", nil).String()+`"}`, fiber.StatusUnprocessableEntity, "/groups/{groupId}/profile")

	sub := call(fiber.MethodPost, weblab+"/children", `{"code":"WEBAPI","displayNameTr":"Web API"}`, fiber.StatusCreated, "/groups/{groupId}/children")
	webapi := "/v1/groups/" + groupsSampleCreated(t, sub)
	call(fiber.MethodPut, webapi+"/code", `{"code":"WEBSRV"}`, fiber.StatusOK, "/groups/{groupId}/code")
	call(fiber.MethodPut, webapi+"/code", `{"code":"web srv"}`, fiber.StatusUnprocessableEntity, "/groups/{groupId}/code")

	call(fiber.MethodGet, weblab+"/leaders", "", fiber.StatusOK, "/groups/{groupId}/leaders")
	call(fiber.MethodPost, mobilab+"/leaders", `{"userId":"`+e.people["newcomer"].String()+`","kind":"KOORDINATORLER"}`, fiber.StatusNoContent, "/groups/{groupId}/leaders")
	call(fiber.MethodDelete, mobilab+"/leaders/"+e.people["newcomer"].String(), "", fiber.StatusOK, "/groups/{groupId}/leaders/{userId}")
	call(fiber.MethodDelete, mobilab+"/leaders/"+e.people["newcomer"].String(), "", fiber.StatusNotFound, "/groups/{groupId}/leaders/{userId}")

	call(fiber.MethodGet, front+"/move-preview?parentId="+e.ids["/UYELER/ARGE/MOBILAB"], "", fiber.StatusOK, "/groups/{groupId}/move-preview")
	call(fiber.MethodGet, front+"/move-preview?parentId=MOBILAB", "", fiber.StatusBadRequest, "/groups/{groupId}/move-preview")
	call(fiber.MethodPost, front+"/move", `{"parentId":"`+e.ids["/UYELER/ARGE/MOBILAB"]+`"}`, fiber.StatusOK, "/groups/{groupId}/move")
	call(fiber.MethodPost, front+"/move", `{"parentId":"`+e.ids["/UYELER/ARGE/MOBILAB"]+`"}`, fiber.StatusConflict, "/groups/{groupId}/move")

	call(fiber.MethodGet, weblab+"/members", "", fiber.StatusOK, "/groups/{groupId}/members")
	call(fiber.MethodGet, weblab+"/member-candidates?q=newcomer", "", fiber.StatusOK, "/groups/{groupId}/member-candidates")
	call(fiber.MethodGet, weblab+"/member-candidates?q=ne", "", fiber.StatusBadRequest, "/groups/{groupId}/member-candidates")
	call(fiber.MethodGet, weblab+"/member-check/"+e.people["newcomer"].String(), "", fiber.StatusOK, "/groups/{groupId}/member-check/{userId}")
	call(fiber.MethodPost, weblab+"/members", `{"userId":"`+e.people["newcomer"].String()+`"}`, fiber.StatusNoContent, "/groups/{groupId}/members")
	call(fiber.MethodDelete, weblab+"/members/"+e.people["newcomer"].String(), "", fiber.StatusNoContent, "/groups/{groupId}/members/{userId}")
	call(fiber.MethodDelete, weblab+"/members/not-an-id", "", fiber.StatusBadRequest, "/groups/{groupId}/members/{userId}")

	call(fiber.MethodPut, e.group("/UYELER/ARGE")+"/client-roles", `[{"clientId":"forms","role":"skyforms:access"}]`, fiber.StatusConflict, "/groups/{groupId}/client-roles")
	call(fiber.MethodPut, robotlab+"/client-roles", `[{"clientId":"forms","role":"skyforms:access"}]`, fiber.StatusNoContent, "/groups/{groupId}/client-roles")
	call(fiber.MethodGet, robotlab+"/client-roles", "", fiber.StatusOK, "/groups/{groupId}/client-roles")

	call(fiber.MethodDelete, webapi, "", fiber.StatusNoContent, "/groups/{groupId}")
	call(fiber.MethodDelete, weblab, "", fiber.StatusForbidden, "/groups/{groupId}")
	wantDocumented(t, usersSampleCall(t, e.app, "", fiber.MethodGet, "/v1/groups", ""), fiber.StatusUnauthorized, fiber.MethodGet, "/groups")
}

// A Leader reads and writes only the Groups they manage; a member reads no
// Group.
func TestOpenAPISampleGroupsLeader(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	leader, member := e.token("webLeader"), e.token("member")
	wantDocumented(t, usersSampleCall(t, e.app, leader, fiber.MethodGet, e.group("/UYELER/ARGE/WEBLAB/FRONT")+"/members", ""),
		fiber.StatusOK, fiber.MethodGet, "/groups/{groupId}/members")
	wantDocumented(t, usersSampleCall(t, e.app, leader, fiber.MethodPost, e.group("/UYELER/ARGE/WEBLAB/SECURE")+"/members", `{"userId":"`+e.people["newcomer"].String()+`"}`),
		fiber.StatusForbidden, fiber.MethodPost, "/groups/{groupId}/members")
	wantDocumented(t, usersSampleCall(t, e.app, member, fiber.MethodGet, "/v1/groups", ""), fiber.StatusForbidden, fiber.MethodGet, "/groups")
}

// The audit:read role reads a page of the Team audit record; anyone else
// is refused.
func TestOpenAPISampleTeamAuditRecords(t *testing.T) {
	t.Parallel()
	e := newAuditReadEnv(t, "")
	wantStatus(t, "a row to read", e.add("yk", "/UYELER/ARGE/WEBLAB", "newcomer"), fiber.StatusNoContent, "")
	reader := e.auditToken("admin", "audit:read")
	body := wantDocumented(t, usersSampleCall(t, e.app, reader, fiber.MethodGet, auditRecordsPath+"?limit=10", ""),
		fiber.StatusOK, fiber.MethodGet, "/team-audit-records")
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil || len(page.Items) == 0 {
		t.Fatalf("page %s: %v", body, err)
	}
	wantDocumented(t, usersSampleCall(t, e.app, reader, fiber.MethodGet, auditRecordsPath+"?limit=0", ""),
		fiber.StatusBadRequest, fiber.MethodGet, "/team-audit-records")
	wantDocumented(t, usersSampleCall(t, e.app, e.token("webLeader"), fiber.MethodGet, auditRecordsPath, ""),
		fiber.StatusForbidden, fiber.MethodGet, "/team-audit-records")
}

// The public Team list and rosters answer without a token.
func TestOpenAPISampleTeams(t *testing.T) {
	t.Parallel()
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: uuid.NewString(), Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: map[string]string{"public_listing": "true", "display_name_tr": "Web Lab"}})
	member := uuid.New()
	dir.PutUser(identity.Person{ID: member, Email: "ayse@example.com", FirstName: "Ayşe", LastName: "Işık"})
	if err := dir.AddMember(t.Context(), "/UYELER/ARGE/WEBLAB", member); err != nil {
		t.Fatal(err)
	}
	app := httpx.New(memoryDepsOver(dir, identity.Options{}))
	wantDocumented(t, usersSampleCall(t, app, "", fiber.MethodGet, "/v1/teams", ""), fiber.StatusOK, fiber.MethodGet, "/teams")
	wantDocumented(t, usersSampleCall(t, app, "", fiber.MethodGet, "/v1/teams/WEBLAB/members", ""), fiber.StatusOK, fiber.MethodGet, "/teams/{team}/members")
	wantDocumented(t, usersSampleCall(t, app, "", fiber.MethodGet, "/v1/teams/WEBLAB/leaders", ""), fiber.StatusOK, fiber.MethodGet, "/teams/{team}/leaders")
	wantDocumented(t, usersSampleCall(t, app, "", fiber.MethodGet, "/v1/teams/MOBILAB/members", ""), fiber.StatusNotFound, fiber.MethodGet, "/teams/{team}/members")
	wantDocumented(t, usersSampleCall(t, app, "not-a-token", fiber.MethodGet, "/v1/teams", ""), fiber.StatusUnauthorized, fiber.MethodGet, "/teams")
}

// Who may create an Event reads every Team for the panel's Owner team
// pickers; a plain member is refused, no token is 401.
func TestOpenAPISampleOwnerTeams(t *testing.T) {
	t.Parallel()
	e := newDelegationEnv(t, delegationSetup{on: true})
	for _, who := range []string{"yk", "webLeader"} {
		body := wantDocumented(t, usersSampleCall(t, e.app, e.token(who), fiber.MethodGet, "/v1/owner-teams", ""), fiber.StatusOK, fiber.MethodGet, "/owner-teams")
		var teams []identity.OwnerTeam
		if err := json.Unmarshal(body, &teams); err != nil || len(teams) == 0 {
			t.Fatalf("%s: %s %v", who, body, err)
		}
		for _, team := range teams {
			if team.Team == "LIDERLER" || team.Team == "YK" || team.Team == "ARGE" {
				t.Fatalf("%s: %+v is no Team", who, team)
			}
		}
	}
	wantDocumented(t, usersSampleCall(t, e.app, e.token("member"), fiber.MethodGet, "/v1/owner-teams", ""), fiber.StatusForbidden, fiber.MethodGet, "/owner-teams")
	wantDocumented(t, usersSampleCall(t, e.app, "", fiber.MethodGet, "/v1/owner-teams", ""), fiber.StatusUnauthorized, fiber.MethodGet, "/owner-teams")
}

// The forms service's old report is 204 for Forms' account with
// ticket:forms, 403 for a person.
func TestOpenAPISampleFormResponses(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	deps := memoryDeps()
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	path := "/v1/forms/" + uuid.NewString() + "/responses"
	wantDocumented(t, usersSampleCall(t, app, serviceToken(t, keys, "forms", "ticket:forms"), fiber.MethodPost, path, `{"status":"accepted"}`),
		fiber.StatusNoContent, fiber.MethodPost, "/forms/{formId}/responses")
	wantDocumented(t, usersSampleCall(t, app, groupToken(t, keys, uuid.NewString(), "/UYELER/YK"), fiber.MethodPost, path, `{}`),
		fiber.StatusForbidden, fiber.MethodPost, "/forms/{formId}/responses")
	wantDocumented(t, usersSampleCall(t, app, "", fiber.MethodPost, path, `{}`),
		fiber.StatusUnauthorized, fiber.MethodPost, "/forms/{formId}/responses")
}
