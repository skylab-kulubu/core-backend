package shell

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// ModulesFileEnv names the file that pins, per deployment, the version of
// each runtime module the admin panel loads (docs/shell.md "Runtime
// modules"). Unset: no app has a module.
const ModulesFileEnv = "MODULES_FILE"

const (
	// ModulesRereadAfter is how long the pins are kept before the file is
	// opened again.
	ModulesRereadAfter = 10 * time.Second
	// maxModulesFile bounds the file.
	maxModulesFile = 64 << 10
	// maxContract bounds the contract's major version.
	maxContract = 999
)

// ModuleSpec is the reviewed half of a runtime module, in the catalogue: the
// panel's path the module's pages live under and the major version of the
// contract it is written for.
type ModuleSpec struct {
	Prefix   string `json:"prefix"`
	Contract int    `json:"contract"`
}

// Module is the runtime module of an app: what the admin panel needs to load
// the app's admin pages.
type Module struct {
	// Prefix is the panel's path the module's pages live under.
	Prefix string `json:"prefix" validate:"required" example:"/notify"`
	// Contract is the major version of the panel's module contract the
	// module is written for.
	Contract int `json:"contract" validate:"required" example:"1"`
	// Version is the module's version on this deployment.
	Version string `json:"version" validate:"required" example:"1.4.0"`
	// Entry is the module's entry file, a path on the panel's own origin.
	Entry string `json:"entry" validate:"required" example:"/_mf/notify/1.4.0/remoteEntry.js"`
	// Integrity is the entry file's Subresource Integrity value.
	Integrity string `json:"integrity" validate:"required" example:"sha384-oqVuAfXRKap7fdgcCY5uykM6+R9GqQ8K/uxy9rx7HNQlGYl1kPzQho1wx4JwY8wC"`
} //	@name	ShellAppModule

var (
	modulePrefixPattern = regexp.MustCompile(`^/[a-z][a-z0-9-]{0,39}$`)
	// moduleVersionPattern is SemVer without a leading v and without build
	// metadata: nothing in it needs escaping in a path, and no part of it
	// can be "..".
	moduleVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
)

// maxModuleVersion bounds a version's length.
const maxModuleVersion = 64

// reservedPrefixes are the first path segments the admin panel serves itself
// (core-frontend src/app, public and next.config.ts): a module there would
// hide a page of the panel, or be hidden by it.
var reservedPrefixes = []string{
	"admin", "announcements", "api", "apps", "certificates", "competitors", "dashboard", "events", "fonts",
	"groups", "handoff-targets", "login", "logout", "management-memberships", "map", "map-regions", "media",
	"my-teams", "my-work", "news", "playground", "playground-assets", "qr", "sandbox-api", "seasons",
	"sessions", "subject-requests", "teams", "urls", "users",
}

// checkModule holds the catalogue's half of a module.
func checkModule(m ModuleSpec) error {
	switch {
	case !modulePrefixPattern.MatchString(m.Prefix):
		return fmt.Errorf("module prefix %q is not one path segment", m.Prefix)
	case slices.Contains(reservedPrefixes, m.Prefix[1:]):
		return fmt.Errorf("module prefix %q is the panel's own", m.Prefix)
	case m.Contract < 1 || m.Contract > maxContract:
		return fmt.Errorf("module contract %d is not 1 to %d", m.Contract, maxContract)
	}
	return nil
}

// modulePin is one row of the file: the module's version on this deployment.
type modulePin struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	Entry     string `json:"entry"`
	Integrity string `json:"integrity"`
}

// check names the field that is wrong, never its value. The entry is
// compared with the one path the id and the version allow, so an address of
// another origin, "..", an escape, a query or another file never passes.
func (p modulePin) check() error {
	switch {
	case len(p.Version) > maxModuleVersion || !moduleVersionPattern.MatchString(p.Version):
		return errors.New("version is not a SemVer version")
	case p.Entry != "/_mf/"+p.ID+"/"+p.Version+"/remoteEntry.js":
		return errors.New("entry is not /_mf/<id>/<version>/remoteEntry.js")
	case !isSHA384(p.Integrity):
		return errors.New("integrity is not one sha384 value")
	}
	return nil
}

// isSHA384 says whether value is "sha384-" and the base64 of 48 bytes.
func isSHA384(value string) bool {
	encoded, ok := strings.CutPrefix(value, "sha384-")
	// 64 characters that decode to 48 bytes: the decoder skips line breaks,
	// and one would leave fewer bytes.
	if !ok || len(encoded) != 64 {
		return false
	}
	sum, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return err == nil && len(sum) == 48
}

// ModulePins reads the pins from a file a deploy step replaces while core
// runs. The file is opened again by its path when an answer needs it and the
// last read is older than ModulesRereadAfter; there is no watcher and no
// signal to miss (docs/shell.md says why).
//
// The answer follows what the file says now: a file that is missing or
// cannot be read pins nothing, and a row that is wrong pins nothing for its
// module. Each such content is logged once, without what the file holds.
type ModulePins struct {
	path   string
	specs  map[string]ModuleSpec
	logger *log.Logger
	now    func() time.Time

	mu      sync.Mutex
	loaded  bool
	readAt  time.Time
	content string
	problem string
	modules map[string]Module
}

// NewModulePins reads the pins of the catalogue's modules on env from path
// (MODULES_FILE), once now and again as the file changes. An empty path is no
// pins: nil.
func NewModulePins(path string, catalogue Catalogue, env Environment) *ModulePins {
	if path = strings.TrimSpace(path); path == "" {
		return nil
	}
	return newModulePins(path, catalogue, env, log.Default(), time.Now)
}

func newModulePins(path string, catalogue Catalogue, env Environment, logger *log.Logger, now func() time.Time) *ModulePins {
	p := &ModulePins{path: path, specs: map[string]ModuleSpec{}, logger: logger, now: now}
	for _, e := range catalogue.on(env) {
		if e.module != nil {
			p.specs[e.app.ID] = *e.module
		}
	}
	p.current()
	return p
}

// current is the modules pinned now, by app id. The map is not changed after
// it is returned.
func (p *ModulePins) current() map[string]Module {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if p.loaded && now.Sub(p.readAt) < ModulesRereadAfter {
		return p.modules
	}
	content, problem := readModulesFile(p.path)
	same := p.loaded && content == p.content && problem == p.problem
	p.loaded, p.readAt, p.content, p.problem = true, now, content, problem
	if same {
		return p.modules
	}
	var problems []string
	if problem != "" {
		p.modules, problems = nil, []string{problem}
	} else {
		p.modules, problems = parseModulePins([]byte(content), p.specs)
	}
	if len(problems) > 0 {
		p.logger.Printf("WARN: panel modules: %d pinned, the rest left out (%s): %s", len(p.modules), ModulesFileEnv, strings.Join(problems, "; "))
	} else {
		p.logger.Printf("panel modules: %d pinned (%s)", len(p.modules), ModulesFileEnv)
	}
	return p.modules
}

// readModulesFile is the file's content, or what keeps it from being read.
func readModulesFile(path string) (content, problem string) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", "the file does not exist"
	case err != nil:
		return "", "the file cannot be read"
	case !info.Mode().IsRegular():
		return "", "it is not a file"
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "the file cannot be read"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxModulesFile+1))
	switch {
	case err != nil:
		return "", "the file cannot be read"
	case len(data) > maxModulesFile:
		return "", fmt.Sprintf("the file is over %d KiB", maxModulesFile>>10)
	}
	return string(data), ""
}

// parseModulePins reads {"modules": [{id, version, entry, integrity}]} for
// the catalogue's modules (specs, by app id). A file that is not that pins
// nothing; a row that is wrong is left out alone, and an id pinned twice is
// left out altogether, as neither row can be told to be the meant one. The
// problems name rows by number and never quote the file (json's errors do,
// so they are not repeated).
func parseModulePins(data []byte, specs map[string]ModuleSpec) (map[string]Module, []string) {
	var file struct {
		Comment string            `json:"_comment"`
		Modules []json.RawMessage `json:"modules"`
	}
	if strictJSON(data, &file) != nil || file.Modules == nil {
		return nil, []string{"the file is not a list of modules"}
	}
	if len(file.Modules) > maxApps {
		return nil, []string{fmt.Sprintf("the file has more than %d modules", maxApps)}
	}
	pins := make([]*modulePin, len(file.Modules))
	rows := map[string]int{}
	for i, raw := range file.Modules {
		var pin modulePin
		if strictJSON(raw, &pin) == nil {
			pins[i] = &pin
			rows[pin.ID]++
		}
	}
	modules := map[string]Module{}
	var problems []string
	for i, pin := range pins {
		spec, known := ModuleSpec{}, false
		if pin != nil {
			spec, known = specs[pin.ID]
		}
		var problem error
		switch {
		case pin == nil:
			problem = errors.New("not an id, version, entry and integrity")
		case !known:
			problem = errors.New("id is no app with a module on this deployment")
		case rows[pin.ID] > 1:
			problem = errors.New("id is pinned more than once")
		default:
			problem = pin.check()
		}
		if problem != nil {
			problems = append(problems, fmt.Sprintf("module %d: %v", i+1, problem))
			continue
		}
		modules[pin.ID] = Module{Prefix: spec.Prefix, Contract: spec.Contract, Version: pin.Version, Entry: pin.Entry, Integrity: pin.Integrity}
	}
	return modules, problems
}

// strictJSON decodes one JSON value into out: no unknown member, nothing
// after it.
func strictJSON(data []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("content after the value")
	}
	return nil
}
