package httpx_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

const (
	mobileLab   = "/UYELER/ARGE/MOBILAB"
	accessAttr  = "team_problem_report_access"
	allMembers  = `{"problemReportAccess":"members"}`
	onlyLeaders = `{"problemReportAccess":"leaders"}`
)

func TestProblemReportAccessGeneralGroupWrites(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true})
	patch := func(body string) {
		t.Helper()
		got := e.send(e.token("yk"), fiber.MethodPatch, e.group(mobileLab), body)
		wantStatus(t, "ordinary group update", got, fiber.StatusOK, "")
	}
	patch(`{"attributes":{"team_problem_report_access":"members","description_tr":"test"}}`)
	if e.attribute(mobileLab, accessAttr) != "" || e.attribute(mobileLab, "description_tr") != "test" {
		t.Fatal("an ordinary update set the report access or dropped another attribute")
	}
	e.setAttribute(mobileLab, accessAttr, "members")
	for _, body := range []string{`{"attributes":{}}`, `{"attributes":{"team_problem_report_access":"leaders"}}`} {
		patch(body)
		if e.attribute(mobileLab, accessAttr) != "members" {
			t.Fatalf("lost the setting on %s", body)
		}
	}
	// The register names the owner's code, so its rename is refused. A
	// rename that carries attributes keeps a stored choice elsewhere too.
	wantStatus(t, "owner rename", e.send(e.token("yk"), fiber.MethodPatch, e.group(mobileLab), `{"name":"MOBILE","attributes":{}}`), fiber.StatusConflict, "code_in_use")
	front := "/UYELER/ARGE/WEBLAB/FRONT"
	e.setAttribute(front, accessAttr, "members")
	wantStatus(t, "rename", e.send(e.token("yk"), fiber.MethodPatch, e.group(front), `{"name":"FRONTX","attributes":{}}`), fiber.StatusOK, "")
	if e.attribute(mobileLab, accessAttr) != "members" || e.attribute(front, accessAttr) != "members" {
		t.Fatal("lost the setting on a rename")
	}
	created := e.send(e.token("yk"), fiber.MethodPost, "/v1/groups", `{"parentId":"`+e.ids["/UYELER/ARGE"]+`","name":"MOBILE2","attributes":{"team_problem_report_access":"members"}}`)
	wantStatus(t, "ordinary create", created, fiber.StatusCreated, "")
	var group identity.Group
	if json.Unmarshal(created.body, &group) != nil || group.Attributes[accessAttr] != "" {
		t.Fatal("create took a report setting")
	}
}

func TestProblemReportAccessDisabled(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true})
	e.setAttribute(mobileLab, accessAttr, "leaders")
	for _, as := range []string{"yk", "mobLeader"} {
		wantStatus(t, "off", e.setting(as, mobileLab, allMembers), fiber.StatusBadRequest, "")
	}
	got := e.setting("yk", mobileLab, `{"competitionManagers":"members"}`)
	wantStatus(t, "other setting", got, fiber.StatusOK, "")
	if strings.Contains(string(got.body), "problemReportAccess") || e.attribute(mobileLab, accessAttr) != "leaders" {
		t.Fatal("disabled setting exposed or changed")
	}
}

func TestProblemReportAccessSetting(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true, problemReports: true, teamTree: true})
	e.person("mobMember", mobileLab)
	coord := mobileLab + "/KOORDINATORLER"
	e.ids[coord] = uuid.NewString()
	e.dir.PutGroup(identity.Group{ID: e.ids[coord], Name: "KOORDINATORLER", Path: coord})
	e.person("mobCoord", coord)
	e.setAttribute(mobileLab, "description_tr", "test")
	set := func(as, body, want string) {
		t.Helper()
		got := e.setting(as, mobileLab, body)
		wantStatus(t, "report access", got, fiber.StatusOK, "")
		if got.problem()["problemReportAccess"] != want || e.attribute(mobileLab, "description_tr") != "test" {
			t.Fatalf("wrong access or unrelated attribute lost: %s", got.body)
		}
	}

	for _, as := range []string{"mobMember", "webLeader", "outsider"} {
		wantStatus(t, as, e.setting(as, mobileLab, allMembers), fiber.StatusForbidden, "")
	}
	wantStatus(t, "DK", e.send(e.token("outsider", "/UYELER/DK"), fiber.MethodPut, e.group(mobileLab)+"/settings", allMembers), fiber.StatusForbidden, "")
	if e.attribute(mobileLab, accessAttr) != "" {
		t.Fatal("denied request wrote the setting")
	}
	for _, bad := range []string{
		`{"problemReportAccess":"all"}`, `{"problemReportAccess":"members "}`, `{"problemReportAccess":"MEMBERS"}`,
		`{"problemReportAccess":true}`, `{"problemReportAccess":""}`, `{"problemReportAccess":null,"competitionManagers":"members"}`,
		`{"problemReportAccess":"leaders","problemReportAccess":"members"}`, `{"team_problem_report_access":"members"}`,
	} {
		wantStatus(t, "invalid setting", e.setting("yk", mobileLab, bad), fiber.StatusBadRequest, "")
	}
	e.setAttribute(mobileLab, accessAttr, "malformed-old-value")
	before := len(e.audit.Rows())
	forgotten := e.tree.forgotten()
	set("mobLeader", allMembers, "members")
	rows := e.audit.Rows()[before:]
	if len(rows) != 1 || rows[0].Action != teamaudit.ActionGroupAttributes || rows[0].Actor.Basis != teamaudit.BasisLeader || rows[0].Outcome != teamaudit.OutcomeOK ||
		rows[0].Before == nil || rows[0].Before.Attributes[accessAttr] != "leaders" || rows[0].After == nil || rows[0].After.Attributes[accessAttr] != "members" {
		t.Fatalf("expected a report access change with only valid choices: %+v", rows)
	}
	if e.tree.forgotten() == forgotten {
		t.Fatal("team tree still cached")
	}

	set("mobCoord", onlyLeaders, "leaders")
	if e.attribute(mobileLab, accessAttr) != "leaders" {
		t.Fatal("coordinator could not narrow access")
	}
	e.audit.SetUnavailable(true)
	wantStatus(t, "no audit", e.setting("yk", mobileLab, allMembers), fiber.StatusServiceUnavailable, "audit_unavailable")
	if e.attribute(mobileLab, accessAttr) != "leaders" {
		t.Fatal("unaudited change")
	}
}

func TestProblemReportAccessOwnerOnly(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true, problemReports: true})
	web := "/UYELER/ARGE/WEBLAB"
	for _, path := range []string{web, web + "/FRONT", mobileLab + "/LIDERLER"} {
		wantStatus(t, "not the app owner", e.setting("yk", path, allMembers), fiber.StatusBadRequest, "")
	}
	// Only the Group at the configured path owns the app, whatever else
	// has its name.
	elsewhere := "/UYELER/ORGANIZASYON/MOBILAB"
	e.ids[elsewhere] = uuid.NewString()
	e.dir.PutGroup(identity.Group{ID: e.ids[elsewhere], Name: "MOBILAB", Path: elsewhere})
	wantStatus(t, "same name in another area", e.setting("yk", elsewhere, allMembers), fiber.StatusBadRequest, "")
	if e.attribute(elsewhere, accessAttr) != "" {
		t.Fatal("a Group outside the configured path took the setting")
	}
	wantStatus(t, "configured owner", e.setting("yk", mobileLab, allMembers), fiber.StatusOK, "")
}

// An owner Core cannot read is an outage (503), never a refusal (400).
func TestProblemReportAccessOwnerUnreadable(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true, problemReports: true})
	e.ownerReadsDown = true
	for _, as := range []string{"yk", "mobLeader"} {
		wantStatus(t, as, e.setting(as, mobileLab, allMembers), fiber.StatusServiceUnavailable, "problem_report_unavailable")
	}
	if e.attribute(mobileLab, accessAttr) != "" {
		t.Fatal("wrote the setting without a verified owner")
	}
	wantStatus(t, "not an owner", e.setting("yk", "/UYELER/ARGE/WEBLAB", allMembers), fiber.StatusBadRequest, "")
	wantStatus(t, "other setting", e.setting("yk", mobileLab, `{"competitionManagers":"members"}`), fiber.StatusOK, "")
	e.ownerReadsDown = false
	wantStatus(t, "owner readable again", e.setting("yk", mobileLab, allMembers), fiber.StatusOK, "")
}

func TestProblemReportAccessDelegation(t *testing.T) {
	for _, on := range []bool{false, true} {
		e := newDelegationEnv(t, delegationSetup{on: on, problemReports: true})
		code := ""
		if on {
			if err := e.dir.SetGroupClientRoles(t.Context(), e.ids[mobileLab], []identity.ClientRole{{ClientID: "core", Role: authz.RoleEventManage}}); err != nil {
				t.Fatal(err)
			}
			code = "protected_group"
		}
		wantStatus(t, "leader", e.setting("mobLeader", mobileLab, allMembers), fiber.StatusForbidden, code)
		wantStatus(t, "YK", e.setting("yk", mobileLab, allMembers), fiber.StatusOK, "")
	}
}

func TestProblemReportAccessRejectsTrailingData(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true, problemReports: true})
	for _, tail := range []string{"]", "}", "{}", "null", "xyz"} {
		wantStatus(t, "trailing data", e.setting("yk", mobileLab, allMembers+tail), fiber.StatusBadRequest, "")
	}
	if e.attribute(mobileLab, accessAttr) != "" {
		t.Fatal("malformed request widened access")
	}
	wantStatus(t, "trailing space", e.setting("yk", mobileLab, allMembers+" \n"), fiber.StatusOK, "")
}

func TestProblemReportAccessUnrelatedSettings(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true, problemReports: true, newsWorkflow: true})
	e.setAttribute(mobileLab, accessAttr, "members")
	reads := func(before int, op string) int {
		n := 0
		for _, done := range e.dir.Ops[before:] {
			if done == op {
				n++
			}
		}
		return n
	}
	var unrelated int
	for as, body := range map[string]string{
		"mobLeader": `{"newsMemberAuthoring":"members"}`,
		"yk":        `{"competitionManagers":"members"}`,
	} {
		before := len(e.dir.Ops)
		got := e.setting(as, mobileLab, body)
		wantStatus(t, "other setting", got, fiber.StatusOK, "")
		if reads(before, "ListGroups") != 0 {
			t.Fatal("unrelated setting read the whole directory")
		}
		if as == "yk" {
			unrelated = reads(before, "GetGroup")
		}
		if _, ok := got.problem()["problemReportAccess"]; ok || e.attribute(mobileLab, accessAttr) != "members" {
			t.Fatal("unrelated write echoed an unchecked setting or reset it")
		}
	}
	// The owner check is one more read of a Group, by its path.
	before := len(e.dir.Ops)
	wantStatus(t, "explicit choice", e.setting("yk", mobileLab, onlyLeaders), fiber.StatusOK, "")
	if reads(before, "ListGroups") != 0 || reads(before, "GetGroup") != unrelated+1 {
		t.Fatalf("explicit choice read %v", e.dir.Ops[before:])
	}
}
