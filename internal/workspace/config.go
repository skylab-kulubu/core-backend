// Package workspace is the team workspace (docs/team-workspace.md, ADR
// 0096): a Team's meetings, meeting series and their attendance, apart
// from Events. Who reads and who manages a record is decided here, from
// what core reads from Keycloak with its own service account
// (identity.TeamDelegation's workspace reads) and Privileged's answer
// (authz.TypeWorkspace), never from the caller's token paths.
package workspace

import (
	"fmt"
	"slices"
	"strings"
)

// The switches (ADR 0096).
const (
	// ModeEnv is off (the default), pilot or on; anything else stops
	// startup.
	ModeEnv = "TEAM_WORKSPACE"
	// PilotTeamsEnv names the Teams, by code, a pilot opens: a
	// comma-separated list, required with pilot.
	PilotTeamsEnv = "TEAM_WORKSPACE_PILOT_TEAMS"
	// NoticesEnv is off (the default) or on: whether the open workspaces
	// have notices. Anything else stops startup.
	NoticesEnv = "TEAM_NOTICES"
)

// Mode is TEAM_WORKSPACE.
type Mode string

const (
	// ModeOff serves none of the routes: each answers 404 and the
	// capabilities' workspace says off.
	ModeOff Mode = "off"
	// ModePilot opens only the Teams PilotTeamsEnv names; every other
	// Team's workspace is 404.
	ModePilot Mode = "pilot"
	// ModeOn opens every top Team's workspace.
	ModeOn Mode = "on"
)

// Config is the switch and its pilot Teams.
type Config struct {
	Mode       Mode
	PilotTeams []string
	// Notices: the open workspaces have notices.
	Notices bool
}

// ConfigFromEnv reads ModeEnv, PilotTeamsEnv and NoticesEnv. An unknown mode, a pilot
// without Teams, or Teams named outside pilot is an error that names the
// variable, so a typo cannot open every Team.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	var c Config
	switch raw := strings.TrimSpace(getenv(ModeEnv)); raw {
	case "", string(ModeOff):
		c.Mode = ModeOff
	case string(ModePilot), string(ModeOn):
		c.Mode = Mode(raw)
	default:
		return Config{}, fmt.Errorf("%s: %q is not %q, %q or %q", ModeEnv, raw, ModeOff, ModePilot, ModeOn)
	}
	switch raw := strings.TrimSpace(getenv(NoticesEnv)); raw {
	case "", "off":
	case "on":
		c.Notices = true
	default:
		return Config{}, fmt.Errorf("%s: %q is not \"off\" or \"on\"", NoticesEnv, raw)
	}
	for _, code := range strings.Split(getenv(PilotTeamsEnv), ",") {
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		if strings.Contains(code, "/") {
			return Config{}, fmt.Errorf("%s: %q is a path; name a Team by its code", PilotTeamsEnv, code)
		}
		if !slices.ContainsFunc(c.PilotTeams, func(other string) bool { return strings.EqualFold(other, code) }) {
			c.PilotTeams = append(c.PilotTeams, code)
		}
	}
	switch {
	case c.Mode == ModePilot && len(c.PilotTeams) == 0:
		return Config{}, fmt.Errorf("%s=pilot needs %s: the Teams the pilot opens", ModeEnv, PilotTeamsEnv)
	case c.Mode != ModePilot && len(c.PilotTeams) > 0:
		return Config{}, fmt.Errorf("%s is read only with %s=pilot", PilotTeamsEnv, ModeEnv)
	}
	return c, nil
}

// Enabled reports whether any workspace is open.
func (c Config) Enabled() bool { return c.Mode == ModePilot || c.Mode == ModeOn }

// Opens reports whether the Team of code has its workspace open: every
// Team with on, a listed one (case aside) with pilot, none with off.
func (c Config) Opens(code string) bool {
	switch c.Mode {
	case ModeOn:
		return true
	case ModePilot:
		return slices.ContainsFunc(c.PilotTeams, func(team string) bool { return strings.EqualFold(team, strings.TrimSpace(code)) })
	default:
		return false
	}
}

// String is the mode with its pilot Teams, for the startup log.
func (c Config) String() string {
	if c.Mode == ModePilot {
		return string(c.Mode) + " (" + strings.Join(c.PilotTeams, ", ") + ")"
	}
	if c.Mode == "" {
		return string(ModeOff)
	}
	return string(c.Mode)
}
