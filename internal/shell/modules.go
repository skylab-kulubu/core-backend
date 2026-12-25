package shell

import (
	"bytes"
	"context"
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
	// ModulesDropAfter is how long answers go on with the pins read last
	// while a read hangs; past it they carry no module until the read ends.
	ModulesDropAfter = 5 * time.Minute
	// modulesStartWait and modulesReadWait are how long startup and an
	// answer wait for the file; a read takes microseconds unless the disk
	// hangs.
	modulesStartWait = 5 * time.Second
	modulesReadWait  = 100 * time.Millisecond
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
	// Version is the build of the module this deployment loads.
	Version string `json:"version" validate:"required" example:"sha-1b2c3d4"`
	// Entry is the module's entry file, a path on the panel's own origin.
	Entry string `json:"entry" validate:"required" example:"/_mf/notify/sha-1b2c3d4/remoteEntry.js"`
	// Integrity is the entry file's Subresource Integrity value.
	Integrity string `json:"integrity" validate:"required" example:"sha384-oqVuAfXRKap7fdgcCY5uykM6+R9GqQ8K/uxy9rx7HNQlGYl1kPzQho1wx4JwY8wC"`
} //	@name	ShellAppModule

var (
	modulePrefixPattern = regexp.MustCompile(`^/[a-z][a-z0-9-]{0,39}$`)
	// moduleVersionPattern is the build id of the module's main build, the
	// same as its image tag. A release tag given later changes neither.
	moduleVersionPattern = regexp.MustCompile(`^sha-[0-9a-f]{7}$`)
)

// reservedPrefixes are the first path segments the admin panel serves itself
// (core-frontend src/app, public and next.config.ts): a module there would
// hide a page of the panel, or be hidden by it.
var reservedPrefixes = []string{
	"access-reviews", "admin", "announcements", "api", "apps", "certificates", "competitors", "dashboard", "events", "fonts",
	"groups", "handoff-targets", "login", "logout", "management-memberships", "map", "map-regions", "media",
	"memberships", "my-teams", "my-work", "news", "playground", "playground-assets", "problem-reports", "qr", "sandbox-api",
	"seasons", "series", "sessions", "subject-requests", "teams", "urls", "users",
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
	case !moduleVersionPattern.MatchString(p.Version):
		return errors.New("version is not sha- and 7 lowercase hex digits")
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
//
// The file is read on its own goroutine, one read at a time and outside the
// lock. An answer waits for it at most modulesReadWait; while a read hangs,
// answers go on with the pins read last and do not wait again, and after
// ModulesDropAfter without modules, until it ends.
type ModulePins struct {
	path   string
	specs  map[string]ModuleSpec
	logger *log.Logger
	now    func() time.Time

	// wait bounds an answer's wait; read is readModulesFile.
	wait time.Duration
	read func(path string) (content, problem string)

	mu      sync.Mutex
	loaded  bool
	readAt  time.Time
	content string
	problem string
	modules map[string]Module
	// reading is closed when the read under way ends; nil without one.
	// late says an answer has waited for it in vain, dropped that it has
	// hung for ModulesDropAfter.
	reading chan struct{}
	late    bool
	dropped bool
}

// NewModulePins reads the pins of the catalogue's modules on env from path
// (MODULES_FILE), once now and again as the file changes. An empty path is no
// pins: nil.
func NewModulePins(path string, catalogue Catalogue, env Environment) *ModulePins {
	if path = strings.TrimSpace(path); path == "" {
		return nil
	}
	p := modulePins(path, catalogue, env, log.Default(), time.Now)
	p.within(context.Background(), modulesStartWait)
	return p
}

// modulePins is NewModulePins before the first read.
func modulePins(path string, catalogue Catalogue, env Environment, logger *log.Logger, now func() time.Time) *ModulePins {
	p := &ModulePins{path: path, specs: map[string]ModuleSpec{}, logger: logger, now: now, wait: modulesReadWait, read: readModulesFile}
	for _, e := range catalogue.on(env) {
		if e.module != nil {
			p.specs[e.app.ID] = *e.module
		}
	}
	return p
}

// current is the modules pinned now, by app id. The map is not changed after
// it is returned.
func (p *ModulePins) current(ctx context.Context) map[string]Module {
	if p == nil {
		return nil
	}
	return p.within(ctx, p.wait)
}

// within is current, waiting at most wait for a read that is due.
func (p *ModulePins) within(ctx context.Context, wait time.Duration) map[string]Module {
	p.mu.Lock()
	if now := p.now(); p.reading == nil && (p.readAt.IsZero() || now.Sub(p.readAt) >= ModulesRereadAfter) {
		p.readAt, p.reading = now, make(chan struct{})
		go p.refresh()
	}
	reading, late, modules := p.reading, p.late, p.pinned()
	p.mu.Unlock()
	if reading == nil || late {
		return modules
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-reading:
	case <-ctx.Done():
	case <-timer.C:
		p.overdue(reading)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinned()
}

// pinned is the modules answers carry now: the ones read last, none while a
// read hangs for longer than ModulesDropAfter. p.mu is held.
func (p *ModulePins) pinned() map[string]Module {
	if p.reading == nil || p.now().Sub(p.readAt) < ModulesDropAfter {
		return p.modules
	}
	if !p.dropped {
		p.dropped = true
		p.logger.Printf("WARN: panel modules: the file has not been read for %s, the modules are left out until it is (%s)", ModulesDropAfter, ModulesFileEnv)
	}
	return nil
}

// overdue notes, once per read, that answers no longer wait for it.
func (p *ModulePins) overdue(reading chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reading != reading || p.late {
		return
	}
	p.late = true
	p.logger.Printf("WARN: panel modules: the file is slow to read, the pins read last stay in use (%s)", ModulesFileEnv)
}

// refresh reads the file and takes over what it pins now.
func (p *ModulePins) refresh() {
	content, problem := p.read(p.path)
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.reading)
	p.reading, p.late, p.dropped = nil, false, false
	if p.loaded && content == p.content && problem == p.problem {
		return
	}
	p.loaded, p.content, p.problem = true, content, problem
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
		// Counted before the row is checked: a row that is wrong elsewhere
		// still pins its id a second time.
		var named struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &named) == nil {
			rows[named.ID]++
		}
		var pin modulePin
		if strictJSON(raw, &pin) == nil {
			pins[i] = &pin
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
