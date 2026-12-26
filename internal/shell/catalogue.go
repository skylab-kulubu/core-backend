// Package shell answers the apps launcher and the profile picture every
// product's header shows (GET /v1/users/me/shell, docs/shell.md): the apps of
// the catalogue (config/shell-apps.json) a person may open, read with core's
// own service account from Keycloak. The list is a hint for the header, never
// an authorization: each app decides every request from the person's own
// token.
package shell

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/skylab-kulubu/core-backend/config"
)

// Environment is the deployment whose addresses the launcher names.
type Environment string

const (
	Production Environment = "production"
	Sandbox    Environment = "sandbox"
)

// sandboxRealmSuffix ends the sandbox's realm name (e-skylab-sandbox); the
// production realm is e-skylab.
const sandboxRealmSuffix = "-sandbox"

// EnvironmentOfRealm is the deployment of the realm core verifies tokens
// against (KEYCLOAK_REALM): a realm whose name ends in -sandbox is the
// sandbox, any other production.
func EnvironmentOfRealm(realm string) Environment {
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(realm)), sandboxRealmSuffix) {
		return Sandbox
	}
	return Production
}

// Access is who sees an app, exactly one of: Panel (has a page in the admin
// panel, Panel), Everyone (every signed-in person) or Client (holds, in
// effect, one of Roles of that Keycloak client; no Roles is any role of
// it). With Client only, ClubEmail lets a person with a Club e-mail
// (Keycloak's clubEmail attribute, ADR-0100) in too, and Leaders a person in
// a Team's Leader group (LIDERLER, KOORDINATORLER: Notify's team seat),
// whatever roles they hold.
type Access struct {
	Panel     bool     `json:"panel,omitempty"`
	Everyone  bool     `json:"everyone,omitempty"`
	Client    string   `json:"client,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	ClubEmail bool     `json:"clubEmail,omitempty"`
	Leaders   bool     `json:"leaders,omitempty"`
}

// URLs are an app's address on each deployment; nil is not on it.
type URLs struct {
	Production *string `json:"production"`
	Sandbox    *string `json:"sandbox"`
}

// CatalogueApp is one app of the catalogue.
type CatalogueApp struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	URLs        URLs   `json:"urls"`
	Access      Access `json:"access"`
	// Module is the app's runtime module in the admin panel; nil without
	// one. It is answered only where its version is pinned (ModulePins).
	Module *ModuleSpec `json:"module,omitempty"`
}

// App is one app of an answer: the catalogue's app at its address on the
// deployment.
type App struct {
	// ID is the app's id, the same in every product (admin, forms,
	// notify, mail, account).
	ID string `json:"id" example:"admin"`
	// Name and Description are the launcher's two lines.
	Name        string `json:"name" example:"Yönetim"`
	Description string `json:"description" example:"Kişiler ve etkinlikler"`
	// Icon is a lucide icon name; a product that does not know it shows
	// the app's initial.
	Icon string `json:"icon" example:"shield-check"`
	// URL is where the app opens on this deployment.
	URL string `json:"url" example:"https://admin.yildizskylab.com"`
	// Module is the app's runtime module in the admin panel; left out for
	// an app without one on this deployment.
	Module *Module `json:"module,omitempty"`
} //	@name	ShellApp

// entry is an app on one deployment, with who sees it.
type entry struct {
	app    App
	access Access
	module *ModuleSpec
}

// Catalogue is the checked catalogue, in its order.
type Catalogue struct {
	apps []CatalogueApp
}

// ErrCatalogueInvalid is a catalogue core cannot read.
var ErrCatalogueInvalid = errors.New("shell-apps.json: invalid")

var (
	appIDPattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	iconPattern     = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
)

// maxApps bounds the catalogue: each app may cost a Keycloak read per
// person.
const maxApps = 30

// LoadCatalogue reads the catalogue carried in the binary. Core refuses to
// start when it returns an error.
func LoadCatalogue() (Catalogue, error) { return ParseCatalogue(config.ShellApps) }

// ParseCatalogue reads and checks a catalogue: 1 to maxApps apps with unique
// ids, a name, a description and an icon name each, an absolute http(s)
// address without credentials, query or fragment on at least one
// deployment, exactly one access rule and, with a runtime module, a prefix of
// its own in the admin panel and a contract version.
func ParseCatalogue(data []byte) (Catalogue, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file struct {
		Comment string         `json:"_comment"`
		Apps    []CatalogueApp `json:"apps"`
	}
	if err := decoder.Decode(&file); err != nil {
		return Catalogue{}, fmt.Errorf("%w: %v", ErrCatalogueInvalid, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Catalogue{}, fmt.Errorf("%w: content after the catalogue", ErrCatalogueInvalid)
	}
	if len(file.Apps) == 0 || len(file.Apps) > maxApps {
		return Catalogue{}, fmt.Errorf("%w: 1 to %d apps", ErrCatalogueInvalid, maxApps)
	}
	seen, prefixes := map[string]bool{}, map[string]bool{}
	for i := range file.Apps {
		app := &file.Apps[i]
		if !appIDPattern.MatchString(app.ID) {
			return Catalogue{}, fmt.Errorf("%w: app %d: id %q", ErrCatalogueInvalid, i+1, app.ID)
		}
		if seen[app.ID] {
			return Catalogue{}, fmt.Errorf("%w: %s named twice", ErrCatalogueInvalid, app.ID)
		}
		seen[app.ID] = true
		app.Name, app.Description = strings.TrimSpace(app.Name), strings.TrimSpace(app.Description)
		if app.Name == "" || app.Description == "" {
			return Catalogue{}, fmt.Errorf("%w: %s has no name or description", ErrCatalogueInvalid, app.ID)
		}
		if !iconPattern.MatchString(app.Icon) {
			return Catalogue{}, fmt.Errorf("%w: %s: icon %q is no icon name", ErrCatalogueInvalid, app.ID, app.Icon)
		}
		if app.URLs.Production == nil && app.URLs.Sandbox == nil {
			return Catalogue{}, fmt.Errorf("%w: %s has no address", ErrCatalogueInvalid, app.ID)
		}
		for _, address := range []*string{app.URLs.Production, app.URLs.Sandbox} {
			if address == nil {
				continue
			}
			clean, err := appURL(*address)
			if err != nil {
				return Catalogue{}, fmt.Errorf("%w: %s: %v", ErrCatalogueInvalid, app.ID, err)
			}
			*address = clean
		}
		if err := checkAccess(app.Access); err != nil {
			return Catalogue{}, fmt.Errorf("%w: %s: %v", ErrCatalogueInvalid, app.ID, err)
		}
		if app.Module == nil {
			continue
		}
		if err := checkModule(*app.Module); err != nil {
			return Catalogue{}, fmt.Errorf("%w: %s: %v", ErrCatalogueInvalid, app.ID, err)
		}
		if prefixes[app.Module.Prefix] {
			return Catalogue{}, fmt.Errorf("%w: %s: module prefix %q named twice", ErrCatalogueInvalid, app.ID, app.Module.Prefix)
		}
		prefixes[app.Module.Prefix] = true
	}
	return Catalogue{apps: file.Apps}, nil
}

// checkAccess holds exactly one rule, and ClubEmail only beside a client.
func checkAccess(a Access) error {
	rules := 0
	for _, set := range []bool{a.Panel, a.Everyone, a.Client != ""} {
		if set {
			rules++
		}
	}
	switch {
	case rules != 1:
		return errors.New("access must name exactly one of panel, everyone and client")
	case a.Client == "" && (len(a.Roles) > 0 || a.ClubEmail || a.Leaders):
		return errors.New("roles, clubEmail and leaders go with a client")
	case a.Client != "" && !clientIDPattern.MatchString(a.Client):
		return fmt.Errorf("client %q is not a Keycloak client id", a.Client)
	}
	for _, role := range a.Roles {
		if strings.TrimSpace(role) == "" || role != strings.TrimSpace(role) {
			return fmt.Errorf("role %q", role)
		}
	}
	return nil
}

// appURL is an absolute http(s) address without credentials, query or
// fragment, and without a trailing slash.
func appURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New("an address is not an address")
	}
	if scheme := strings.ToLower(u.Scheme); (scheme != "http" && scheme != "https") || u.Host == "" || u.Opaque != "" {
		return "", errors.New("an address is not an absolute http(s) address")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("an address carries credentials, a query or a fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Apps are the catalogue's apps, in order.
func (c Catalogue) Apps() []CatalogueApp { return slices.Clone(c.apps) }

// on is the catalogue's apps that have an address on env, in order.
func (c Catalogue) on(env Environment) []entry {
	out := []entry{}
	for _, app := range c.apps {
		address := app.URLs.Production
		if env == Sandbox {
			address = app.URLs.Sandbox
		}
		if address == nil {
			continue
		}
		out = append(out, entry{
			app:    App{ID: app.ID, Name: app.Name, Description: app.Description, Icon: app.Icon, URL: *address},
			access: app.Access,
			module: app.Module,
		})
	}
	return out
}
