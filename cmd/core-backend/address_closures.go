package main

import (
	"errors"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// newAddressClosures is SkyNotify as the communication preferences screen asks
// it when a person's address was closed (docs/communication-preferences.md
// "A closed address"). Unlike the senders' its token is kept until shortly
// before it expires: somebody waits for the screen. Nil while SkyNotify is not
// configured: the screen then shows the person's choices alone.
func newAddressClosures(getenv func(string) string, base, realm string) commpref.AddressClosures {
	clientID, secret := getenv("KEYCLOAK_CLIENT_ID"), strings.TrimSpace(getenv("KEYCLOAK_CLIENT_SECRET"))
	if base == "" || realm == "" || clientID == "" || secret == "" {
		return nil
	}
	sky := newSkyNotify(base, realm, clientID, secret, getenv("SKYNOTIFY_URL"), commpref.AddressClosureTimeout)
	if !sky.NewsSendConfigured() {
		return nil
	}
	sky.Tokens = &erasure.ClientCredentials{
		TokenURL: base + "/realms/" + realm + "/protocol/openid-connect/token",
		ClientID: clientID,
		HTTP:     sky.HTTP,
		// Read for every token request, never kept.
		Secret: func() (string, error) {
			if secret := strings.TrimSpace(getenv("KEYCLOAK_CLIENT_SECRET")); secret != "" {
				return secret, nil
			}
			return "", errors.New("KEYCLOAK_CLIENT_SECRET is not set")
		},
	}
	return sky
}

var _ commpref.AddressClosures = (*mail.SkyNotify)(nil)
