package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/config"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
)

// ProblemReportApps resolves the reviewed app-to-Team bindings against the
// current directory. Only top Teams in ARGE own apps.
type ProblemReportApps struct {
	teams map[string]string
	dir   ProblemReportGroups
}

// ProblemReportGroups reads one Group by its path (Directory.GetGroup).
type ProblemReportGroups interface {
	GetGroup(ctx context.Context, idOrPath string) (Group, error)
}

// LoadProblemReportApps validates the embedded register without reading the
// directory. Owner lookups read it when needed.
func LoadProblemReportApps(dir ProblemReportGroups) (*ProblemReportApps, error) {
	teams, err := parseProblemReportApps(config.ProblemReportApps)
	if err != nil {
		return nil, fmt.Errorf("config/problem-report-apps.json: %w", err)
	}
	return &ProblemReportApps{teams: teams, dir: dir}, nil
}

func parseProblemReportApps(raw []byte) (map[string]string, error) {
	// Read each key: unmarshalling straight into a map silently keeps the last
	// of two different owners for the same app.
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("expected an object of app keys and Team codes")
	}
	keys := regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	rules := teamcode.NewRules(authz.DefaultPolicy())
	teams := map[string]string{}
	for dec.More() {
		tok, err := dec.Token()
		app, ok := tok.(string)
		if err != nil || !ok || !keys.MatchString(app) || teams[app] != "" {
			return nil, errors.New("invalid or duplicate app key")
		}
		var code string
		if err := dec.Decode(&code); err != nil || !teamcode.Valid(code) || rules.Structural(code) {
			return nil, fmt.Errorf("invalid owner Team for %s", app)
		}
		teams[app] = code
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || len(teams) == 0 {
		return nil, errors.New("expected a nonempty app register")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return teams, nil
}

// errNoProblemReportOwner: no Group of the configured code at the
// configured path, as when the owner Team was renamed or deleted.
var errNoProblemReportOwner = fmt.Errorf("%w: no owner Team at the app's configured path", ErrIncompleteGroups)

// problemReportOwnerPath is where the register's code must be: a top Team
// in ARGE.
func problemReportOwnerPath(code string) string {
	return "/UYELER/ARGE/" + code
}

// ProblemReportOwner returns no id for an unknown app. A known app's owner
// is read by its configured path alone: one request, never the realm's
// whole Group tree. No Group there, or one with another name or a
// malformed id, is a directory error. Never fall back to a Group with the
// same name in another area.
func (a *ProblemReportApps) ProblemReportOwner(ctx context.Context, app string) (uuid.UUID, error) {
	if a == nil || a.dir == nil {
		return uuid.Nil, ErrIncompleteGroups
	}
	code, ok := a.teams[app]
	if !ok {
		return uuid.Nil, nil
	}
	path := problemReportOwnerPath(code)
	g, err := a.dir.GetGroup(ctx, path)
	if errors.Is(err, ErrNotFound) {
		return uuid.Nil, errNoProblemReportOwner
	}
	if err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(g.ID)
	if g.Name != code || g.Path != path || err != nil || id == uuid.Nil || id.String() != g.ID {
		return uuid.Nil, errNoProblemReportOwner
	}
	return id, nil
}

// ErrProblemReportOwnerUnverified: a Group at an app's configured owner
// path could not be confirmed as that owner by a fresh read (503). A
// directory outage is not a refusal of the setting.
var ErrProblemReportOwnerUnverified = errors.New("identity: the problem report owner Team cannot be verified")

// owns is checked under the Team code lock against the Group being changed.
// A Group outside every configured owner path owns no app. For a Group at
// such a path, a failed read or another Group answering there is
// ErrProblemReportOwnerUnverified.
func (a *ProblemReportApps) owns(ctx context.Context, g Group) (bool, error) {
	if a == nil || g.Path != problemReportOwnerPath(g.Name) {
		return false, nil
	}
	for app, code := range a.teams {
		if code != g.Name {
			continue
		}
		id, err := a.ProblemReportOwner(ctx, app)
		if err != nil || id.String() != g.ID {
			return false, ErrProblemReportOwnerUnverified
		}
		return true, nil
	}
	return false, nil
}
