package authz

import (
	"log"
	"strings"
	"testing"
	"time"
)

func membershipPolicy(mode RoleMode) Policy {
	policy := policyIn(mode)
	policy.ClubMembership = true
	return policy
}

// Who reads, records and manages the club memberships, in every role mode:
// ADMIN and YK everything, DK reads, a holder of membership:record reads and
// records, nobody else anything. Who has not paid is marked on any roster
// (List) for ADMIN, YK and DK, not for who holds the record role.
func TestAllowMembership(t *testing.T) {
	t.Parallel()
	r := Resource{Type: TypeMembership}
	for _, mode := range []RoleMode{RoleModeGroups, RoleModeBoth, RoleModeRoles} {
		az := NewAuthorizer(membershipPolicy(mode))
		admin := ykMember(mode)
		if mode != RoleModeRoles {
			admin.Groups = []string{"/ADMIN"}
		}
		weblab := []string{"/UYELER/ARGE/WEBLAB"}
		leader := []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}
		record := []string{RoleMembershipRecord}
		everything := PermissionRoles()
		for _, tc := range []struct {
			name                 string
			p                    Principal
			read, record, manage bool
		}{
			{"ADMIN", admin, true, true, true},
			{"YK", ykMember(mode), true, true, true},
			{"DK", dkMember(mode), true, false, false},
			{"DK given the record role", Principal{ID: "u", Groups: []string{"/UYELER/DK"}, Roles: []string{RoleGlobalRead, RoleMembershipRecord}}, true, false, false},
			{"DK with every role", Principal{ID: "u", Groups: []string{"/DK"}, Roles: everything}, true, false, false},
			{"granted, a member", Principal{ID: "u", Groups: weblab, Roles: record}, true, true, false},
			{"granted, in no Group", Principal{ID: "u", Roles: record}, true, true, false},
			{"Leader", Principal{ID: "u", Groups: leader}, false, false, false},
			{"member", Principal{ID: "u", Groups: weblab}, false, false, false},
			{"person with an account", Principal{ID: "u", Groups: []string{"/UYELER"}, Roles: []string{RoleURLAccess}}, false, false, false},
			{"service account", Principal{ID: "u", Roles: everything, ServiceAccount: true}, false, false, false},
			{"product", Principal{ID: "u", Roles: everything, ServiceAccount: true, Product: ProductForms}, false, false, false},
			{"no subject", Principal{Groups: []string{"/ADMIN"}, Roles: everything}, false, false, false},
		} {
			for action, want := range map[Action]bool{Read: tc.read, Create: tc.record, Update: tc.manage, Delete: tc.manage,
				List: tc.read && !strings.HasPrefix(tc.name, "granted"), Assign: false} {
				if got := az.Allow(tc.p, r, action); got != want {
					t.Errorf("%s: %s: %s = %v", mode, tc.name, action, got)
				}
			}
			can := az.Capabilities(tc.p).Can
			if can["membership.read"] != tc.read || can["membership.record"] != tc.record || can["membership.manage"] != tc.manage {
				t.Errorf("%s: %s: capabilities %v %v %v", mode, tc.name, can["membership.read"], can["membership.record"], can["membership.manage"])
			}
		}
		// The role alone manages where roles decide, and only there.
		manager := Principal{ID: "u", Roles: []string{RoleMembershipManage}}
		for _, action := range []Action{Read, List, Create, Update, Delete} {
			if got := az.Allow(manager, r, action); got != (mode != RoleModeGroups) {
				t.Errorf("%s: membership:manage alone: %s = %v", mode, action, got)
			}
		}

		off := NewAuthorizer(policyIn(mode))
		for _, p := range []Principal{admin, {ID: "u", Roles: everything}} {
			for _, action := range []Action{Read, List, Create, Update, Delete} {
				if off.Allow(p, r, action) {
					t.Errorf("%s: off: %s allowed", mode, action)
				}
			}
			can := off.Capabilities(p).Can
			for _, key := range []string{"membership.read", "membership.record", "membership.manage"} {
				if v, ok := can[key]; v || !ok {
					t.Errorf("%s: off: can[%s] = %v, %v", mode, key, v, ok)
				}
			}
		}
	}
}

// In the both mode a person given membership:record is no disagreement, and
// ADMIN and YK do not need it: only a missing membership:manage counts.
func TestMembershipRecordIsNoDisagreement(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	metrics := NewRoleMetrics(log.New(&logs, "", 0), time.Now)
	az := NewAuthorizer(membershipPolicy(RoleModeBoth), WithRoleMetrics(metrics))
	r := Resource{Type: TypeMembership}
	granted := Principal{ID: "u", Client: "admin", Groups: []string{"/UYELER/ARGE/WEBLAB"}, Roles: []string{RoleMembershipRecord}}
	yk := Principal{ID: "u", Client: "admin", Groups: []string{"/UYELER/YK"}, Roles: []string{RoleMembershipManage}}
	for _, action := range []Action{Read, Create, Update} {
		az.Allow(granted, r, action)
		az.Allow(yk, r, action)
	}
	if text := metrics.Prometheus(); strings.Contains(text, "skylab_authz_role_disagreements_total{") || logs.Len() != 0 {
		t.Fatalf("counted:\n%s%s", text, logs.String())
	}
	az.Allow(Principal{ID: "u", Client: "admin", Groups: []string{"/UYELER/YK"}}, r, Create)
	if text := metrics.Prometheus(); !strings.Contains(text, `permission="membership:manage",granted_by="group"`) || strings.Contains(text, "membership:record") {
		t.Fatalf("a YK member without membership:manage:\n%s", text)
	}
}

// Both roles are admin roles: a Leader hands out neither.
func TestMembershipRolesAreAdminRoles(t *testing.T) {
	t.Parallel()
	for _, role := range []string{RoleMembershipRecord, RoleMembershipManage} {
		if got := ClassifyRole("core", role); got != RoleClassAdmin {
			t.Errorf("%s is %s", role, got)
		}
	}
}
