// Package config carries reviewed configuration files inside the binary, so a
// running core always uses the version that passed review with its code.
package config

import _ "embed"

// MediaPurposes is the Media purpose catalogue (media-purposes.json). Core
// validates it against the hard ceilings in internal/media at startup.
//
//go:embed media-purposes.json
var MediaPurposes []byte

// AppAssignments is the app catalogue of the admin panel's app assignments
// (app-assignments.json, docs/app-assignments.md). Core checks it against
// its app roles at startup (authz.LoadApps).
//
//go:embed app-assignments.json
var AppAssignments []byte

// NewsSurfaces is the publishing surfaces' register (news-surfaces.json,
// docs/news-workflow.md "Surfaces"): where a News may appear and which
// Teams target each. Core checks it at startup (news.LoadSurfaces).
//
//go:embed news-surfaces.json
var NewsSurfaces []byte

// ShellApps is the apps launcher's catalogue (shell-apps.json,
// docs/shell.md): the apps GET /v1/users/me/shell may name, in order, with
// their addresses on production and the sandbox and who sees each. Core
// checks it at startup (shell.LoadCatalogue).
//
//go:embed shell-apps.json
var ShellApps []byte

// ClientConfig is the mobile app's configuration (client-config.json,
// docs/client-config.md): the oldest build that may go on and the newest
// in the stores, per platform, the store addresses and the app's flags.
// Core checks it at startup (clientconfig.Load).
//
//go:embed client-config.json
var ClientConfig []byte

// ProblemReportApps maps application keys to their owner Team codes.
// Core validates the file on startup, even with PROBLEM_REPORTS off.
//
//go:embed problem-report-apps.json
var ProblemReportApps []byte
