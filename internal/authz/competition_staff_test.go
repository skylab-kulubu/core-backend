package authz

import "testing"

// everyAction are the actions a decision may ask, a staff's rights checked
// against each.
var everyAction = []Action{
	Read, Create, Update, Delete, Validate, ReadMe, Upload, List, Issue, Revoke, Assign, Approve, Publish, ReadFull, SendMessage, ManageOrganizers,
}

// eventTypes are the decisions made on an Event or on what is its own.
var eventTypes = []Type{
	TypeEvent, TypeEventDay, TypeSession, TypeTicket, TypeCompetitor, TypeCertificate, TypeCertificateTemplate,
	TypeMedia, TypeFormLink, TypeFormResponse, TypeURL, TypeUser, TypeGroup, TypeTeam, TypeSeason, TypeWorkspace, TypeNews,
}

// A Competition's staff read it, change it, run it, score it and publish its
// results, in every mode, whatever their Team: nothing else of it, no other
// Competition, and nothing of the Event.
func TestAuthorizer_CompetitionStaff(t *testing.T) {
	t.Parallel()
	const staffID = "u1"
	competition := func(team string, staff ...string) Resource {
		return Resource{Type: TypeCompetition, OwnerTeam: team, CompetitionStaffIDs: staff}
	}
	allowed := map[Action]bool{Read: true, Update: true, Publish: true}
	for _, mode := range []RoleMode{RoleModeGroups, RoleModeBoth, RoleModeRoles} {
		auth := NewAuthorizer(policyIn(mode))
		for _, group := range []string{"/UYELER", "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER", "/UYELER/ARGE/ALGOLAB/AGC"} {
			staff := Principal{ID: staffID, Groups: []string{group}}
			for _, team := range []string{"AGC", ""} {
				r := competition(team, "u9", staffID)
				if got := auth.CompetitionBasis(staff, r); got != BasisStaff {
					t.Errorf("%s: %s: basis %q on %q", mode, group, got, team)
				}
				for _, a := range everyAction {
					if got := auth.Allow(staff, r, a); got != allowed[a] {
						t.Errorf("%s: %s: %s on %q = %v", mode, group, a, team, got)
					}
				}
				for _, a := range everyAction {
					// Another Competition of the Event, or the Event's own list.
					if auth.Allow(staff, competition(team, "u9"), a) {
						t.Errorf("%s: %s: %s on a Competition they are not staff of", mode, group, a)
					}
				}
			}
			for _, typ := range eventTypes {
				for _, a := range everyAction {
					with := Resource{Type: typ, OwnerTeam: "AGC", CompetitionStaffIDs: []string{staffID}}
					without := Resource{Type: typ, OwnerTeam: "AGC"}
					if got, plain := auth.Allow(staff, with, a), auth.Allow(staff, without, a); got != plain {
						t.Errorf("%s: %s: being staff changes %s %s to %v", mode, group, a, typ, got)
					}
				}
			}
		}
		for name, p := range map[string]Principal{
			"who left the club":  {ID: staffID},
			"outside /UYELER":    {ID: staffID, Groups: []string{"/MEZUNLAR"}},
			"a service account":  {ID: staffID, ServiceAccount: true, Groups: []string{"/UYELER"}},
			"somebody else":      {ID: "u2", Groups: []string{"/UYELER"}},
			"without an account": {Groups: []string{"/UYELER"}},
		} {
			for _, a := range everyAction {
				if auth.Allow(p, competition("AGC", staffID, ""), a) {
					t.Errorf("%s: %s: %s", mode, name, a)
				}
			}
		}
	}
}

// Being staff takes nothing from an organizer, whose own basis is kept, nor
// from who may assign staff.
func TestAuthorizer_CompetitionStaffWhoOrganize(t *testing.T) {
	t.Parallel()
	policy := DefaultPolicy()
	policy.TeamDelegation = true
	auth := NewAuthorizer(policy, WithTeamTree(realmTree()), WithTeamSettings(membersManage{"WEBLAB": true}))
	weblab := Resource{Type: TypeCompetition, OwnerTeam: "WEBLAB", CoOrganizerIDs: []string{"u4"}}
	for _, tt := range []struct {
		name   string
		p      Principal
		basis  CompetitionBasis
		create bool
		assign bool
	}{
		{"YK", Principal{ID: "u1", Groups: []string{"/UYELER/YK"}}, BasisPrivileged, true, true},
		{"the Leader", Principal{ID: "u2", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}, BasisLeader, true, true},
		{"a member the setting lets manage", Principal{ID: "u3", Groups: []string{"/UYELER/ARGE/WEBLAB"}}, BasisMemberSetting, true, false},
		{"a Co-organizer person", Principal{ID: "u4", Groups: []string{"/UYELER/ARGE/GAMELAB"}}, BasisLeader, true, true},
		{"another Team's Leader", Principal{ID: "u5", Groups: []string{"/UYELER/ARGE/GAMELAB/LIDERLER"}}, "", false, false},
		{"DK", Principal{ID: "u6", Groups: []string{"/DK"}}, "", false, false},
	} {
		staffed := weblab
		staffed.CompetitionStaffIDs = []string{tt.p.ID}
		if got := auth.CompetitionBasis(tt.p, weblab); got != tt.basis {
			t.Errorf("%s: basis %q, want %q", tt.name, got, tt.basis)
		}
		if got := auth.CompetitionBasis(tt.p, staffed); tt.basis != "" && got != tt.basis {
			t.Errorf("%s: basis %q as staff, want %q", tt.name, got, tt.basis)
		}
		for _, r := range []Resource{weblab, staffed} {
			if got := auth.Allow(tt.p, r, Create); got != tt.create {
				t.Errorf("%s: creates %v", tt.name, got)
			}
			if got := auth.Allow(tt.p, r, Assign); got != tt.assign {
				t.Errorf("%s: assigns %v", tt.name, got)
			}
		}
	}
}
