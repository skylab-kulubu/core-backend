package authz

import (
	"encoding/json"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxClientLabels bounds the client label of the role mode's counters. The
// value is a token's azp, so only the realm's clients can appear; past this
// many the rest count as "other".
const maxClientLabels = 32

// maxRouteLabels bounds the route label of the disagreement counter. The
// value is a route's pattern, never the path a request asked for, so only
// core's own routes can appear; past this many the rest count as "other".
const maxRouteLabels = 128

// disagreementLogEvery is how often one permission, side, Privileged Group,
// client and route may log a line. The counter counts every check.
const disagreementLogEvery = time.Minute

// The outcomes of a Privileged check in the both mode, as
// skylab_authz_role_checks_total counts them.
const (
	// outcomeBoth: the Privileged Group and the role allow.
	outcomeBoth = "both"
	// outcomeGroupOnly: the Privileged Group allows, the role does not (a
	// disagreement: lost in the roles mode).
	outcomeGroupOnly = "group_only"
	// outcomeRoleOnly: the role allows, no Privileged Group does (a
	// disagreement: kept in the roles mode, not given by a Group today).
	outcomeRoleOnly = "role_only"
	// outcomeRolePreexisting: a role that existed before the contract
	// (url:moderator, url:access) allows outside the Privileged Groups, as
	// it always has: no disagreement.
	outcomeRolePreexisting = "role_preexisting"
	// outcomeNeither: neither allows.
	outcomeNeither = "neither"
)

// noLabel stands for an absent client, Group or route in a label.
const noLabel = "none"

// RoleMetrics counts, in the both mode, every Privileged check by outcome
// and the checks where the Privileged Group and the role disagree, and
// serves them on /v1/metrics. Every label value is a role name, a side, a
// Privileged root's last segment, a Keycloak client or a route pattern:
// nobody is named. Nil counts into nothing.
type RoleMetrics struct {
	logger *log.Logger
	now    func() time.Time

	mu      sync.Mutex
	mode    RoleMode
	counts  map[disagreement]uint64
	checks  map[checkOutcome]uint64
	clients map[string]bool
	routes  map[string]bool
	logged  map[disagreement]time.Time
}

type disagreement struct {
	permission string
	// grantedBy is "group" (the Privileged Group allows, the role does not:
	// the person loses this in the roles mode) or "role" (the role allows,
	// no Privileged Group does: the person gains it in the roles mode).
	grantedBy string
	client    string
	// group is the Privileged root that allowed, by its last segment (ADMIN,
	// YK or DK): the class of person who disagrees. noLabel when the role
	// allowed: the person is in no Privileged Group.
	group string
	// route is the method and pattern of the route that checked
	// (Principal.Route), noLabel for a check outside a request.
	route string
}

type checkOutcome struct {
	outcome string
	client  string
}

// NewRoleMetrics logs one line per permission, side, Privileged Group,
// client and route a minute to logger.
func NewRoleMetrics(logger *log.Logger, now func() time.Time) *RoleMetrics {
	if logger == nil {
		logger = log.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &RoleMetrics{
		logger: logger, now: now, mode: RoleModeGroups,
		counts: map[disagreement]uint64{}, checks: map[checkOutcome]uint64{},
		clients: map[string]bool{}, routes: map[string]bool{}, logged: map[disagreement]time.Time{},
	}
}

func (m *RoleMetrics) setMode(mode RoleMode) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.mode = mode
	m.mu.Unlock()
}

// observe counts one Privileged check of the both mode and, when the two
// sides disagree, the disagreement. group is the Privileged Group that
// allowed (ADMIN, YK or DK), empty when none did; byRole says the role
// allowed; preexisting says permission is a role that existed before the
// contract, whose holders outside the Groups are no disagreement.
func (m *RoleMetrics) observe(permission, group string, byRole, preexisting bool, p Principal) {
	if m == nil {
		return
	}
	outcome := outcomeNeither
	switch {
	case group != "" && byRole:
		outcome = outcomeBoth
	case group != "":
		outcome = outcomeGroupOnly
	case byRole && preexisting:
		outcome = outcomeRolePreexisting
	case byRole:
		outcome = outcomeRoleOnly
	}
	now := m.now()
	m.mu.Lock()
	client := m.clientLabel(p.Client)
	m.checks[checkOutcome{outcome: outcome, client: client}]++
	if outcome != outcomeGroupOnly && outcome != outcomeRoleOnly {
		m.mu.Unlock()
		return
	}
	d := disagreement{permission: permission, grantedBy: "role", client: client, group: noLabel, route: m.routeLabel(p.Route)}
	if outcome == outcomeGroupOnly {
		d.grantedBy, d.group = "group", group
	}
	m.counts[d]++
	last, seen := m.logged[d]
	logLine := !seen || now.Sub(last) >= disagreementLogEvery
	if logLine {
		m.logged[d] = now
	}
	mode := m.mode
	m.mu.Unlock()
	if !logLine {
		return
	}
	line, _ := json.Marshal(struct {
		Event      string `json:"event"`
		Mode       string `json:"mode"`
		Permission string `json:"permission"`
		GrantedBy  string `json:"granted_by"`
		Group      string `json:"group"`
		Client     string `json:"client"`
		Route      string `json:"route"`
	}{"authz_role_disagreement", string(mode), d.permission, d.grantedBy, d.group, d.client, d.route})
	m.logger.Print(string(line))
}

// clientLabel is client as a label value; m.mu is held.
func (m *RoleMetrics) clientLabel(client string) string {
	return boundedLabel(m.clients, client, maxClientLabels)
}

// routeLabel is route as a label value; m.mu is held.
func (m *RoleMetrics) routeLabel(route string) string {
	return boundedLabel(m.routes, route, maxRouteLabels)
}

// boundedLabel is value as a label value: noLabel when empty, itself while
// seen holds fewer than limit values, "other" after.
func boundedLabel(seen map[string]bool, value string, limit int) string {
	if value == "" {
		return noLabel
	}
	if seen[value] {
		return value
	}
	if len(seen) >= limit {
		return "other"
	}
	seen[value] = true
	return value
}

// Prometheus renders the role mode as a gauge per mode, the both mode's
// Privileged checks per outcome and client, and its disagreements per
// permission, side, client, Privileged Group and route, in the text
// exposition format.
func (m *RoleMetrics) Prometheus() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	mode := m.mode
	keys := make([]disagreement, 0, len(m.counts))
	for d := range m.counts {
		keys = append(keys, d)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.permission != b.permission {
			return a.permission < b.permission
		}
		if a.grantedBy != b.grantedBy {
			return a.grantedBy < b.grantedBy
		}
		if a.client != b.client {
			return a.client < b.client
		}
		if a.group != b.group {
			return a.group < b.group
		}
		return a.route < b.route
	})
	counts := make([]uint64, len(keys))
	for i, d := range keys {
		counts[i] = m.counts[d]
	}
	checkKeys := make([]checkOutcome, 0, len(m.checks))
	for c := range m.checks {
		checkKeys = append(checkKeys, c)
	}
	sort.Slice(checkKeys, func(i, j int) bool {
		a, b := checkKeys[i], checkKeys[j]
		if a.outcome != b.outcome {
			return a.outcome < b.outcome
		}
		return a.client < b.client
	})
	checks := make([]uint64, len(checkKeys))
	for i, c := range checkKeys {
		checks[i] = m.checks[c]
	}
	m.mu.Unlock()

	var out strings.Builder
	out.WriteString("# TYPE skylab_authz_role_mode gauge\n")
	for _, each := range []RoleMode{RoleModeGroups, RoleModeBoth, RoleModeRoles} {
		value := "0"
		if each == mode {
			value = "1"
		}
		out.WriteString(`skylab_authz_role_mode{mode="` + string(each) + `"} ` + value + "\n")
	}
	out.WriteString("# TYPE skylab_authz_role_checks_total counter\n")
	for i, c := range checkKeys {
		out.WriteString(`skylab_authz_role_checks_total{outcome="` + c.outcome + `",client="` + labelValue(c.client) + `"} ` +
			strconv.FormatUint(checks[i], 10) + "\n")
	}
	out.WriteString("# TYPE skylab_authz_role_disagreements_total counter\n")
	for i, d := range keys {
		out.WriteString(`skylab_authz_role_disagreements_total{permission="` + d.permission + `",granted_by="` + d.grantedBy +
			`",client="` + labelValue(d.client) + `",group="` + labelValue(d.group) + `",route="` + labelValue(d.route) + `"} ` +
			strconv.FormatUint(counts[i], 10) + "\n")
	}
	return out.String()
}

// labelValue escapes a label value of the text exposition format.
func labelValue(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}
