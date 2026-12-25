package identity

import "github.com/skylab-kulubu/core-backend/internal/media"

type LocalizedText struct {
	TR string `json:"tr"`
	EN string `json:"en,omitempty"`
}

type PublicMember struct {
	FirstName         string `json:"firstName"`
	LastName          string `json:"lastName"`
	ProfilePictureURL string `json:"profilePictureUrl,omitempty"`
	Linkedin          string `json:"linkedin,omitempty"`
	University        string `json:"university,omitempty"`
	Faculty           string `json:"faculty,omitempty"`
	Department        string `json:"department,omitempty"`
	Leader            bool   `json:"leader"`
	// ProfilePictureSizes are the picture's card and page addresses, built
	// like the Media JSON's sizes.
	ProfilePictureSizes map[string]media.ImageAddress `json:"profilePictureSizes,omitempty"`
}

// TeamLogo is a Team's logo in an answer: its address and its card and page
// sizes, built like the Media JSON's. Both are left out for a Team without
// one.
type TeamLogo struct {
	LogoURL   string                        `json:"logoUrl,omitempty"`
	LogoSizes map[string]media.ImageAddress `json:"logoSizes,omitempty"`
}

// PublicTeam is one Team of GET /v1/teams. ID is the Team's Keycloak Group
// id: the id a News's ownerTeamId and relatedTeamIds, the workspaces and
// /v1/groups/{id} take. It is no personal data and grants nothing: every
// route that takes it checks the caller (docs/team-page-consent.md).
type PublicTeam struct {
	ID          string        `json:"id"`
	Team        string        `json:"team"`
	Path        string        `json:"path"`
	DisplayName LocalizedText `json:"displayName"`
	TeamLogo
}

type Roster struct {
	Team        string         `json:"team"`
	DisplayName LocalizedText  `json:"displayName"`
	Description *LocalizedText `json:"description,omitempty"`
	TeamLogo
	Count   int            `json:"count"`
	Members []PublicMember `json:"members"`
}
