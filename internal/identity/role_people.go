package identity

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Nerzal/gocloak/v13"
)

// ErrIncompleteRoles is a role's people Keycloak did not answer for although
// the client has the role: a 404 that may be a proxy's (Keycloak
// restarting) rather than nobody holding it.
var ErrIncompleteRoles = errors.New("identity: a client role's people could not be read")

// ClientRolePeople are the people each of clientID's roles is mapped to
// directly, by role, for a caller that acts on who is not there: where
// ClientRoleMappings answers a role that reads 404 empty, this one is
// ErrIncompleteRoles. A client the realm does not have, or a role the client
// does not have, holds nobody.
func (k *Keycloak) ClientRolePeople(ctx context.Context, clientID string, roles []string) (map[string][]Person, error) {
	token, err := k.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]Person{}
	clientUUID, err := k.clientUUID(ctx, token, clientID)
	if errors.Is(err, ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	has, err := k.gc.GetClientRoles(ctx, token, k.realm, clientUUID, gocloak.GetRoleParams{Max: gocloak.IntP(500)})
	if err != nil {
		return nil, incompleteRoles(mapKCErr(err))
	}
	for _, role := range has {
		if role == nil || role.Name == nil || !slices.Contains(roles, *role.Name) {
			continue
		}
		people, err := k.rolePeople(ctx, token, clientUUID, *role.Name)
		if err != nil {
			return nil, err
		}
		out[*role.Name] = people
	}
	return out, nil
}

// IsServiceAccount reports whether p is a client's service account and not a
// person. The lists of a Group's or a role's people do not carry the client,
// only the username Keycloak gives such an account.
func (p Person) IsServiceAccount() bool {
	return p.ServiceAccount || strings.HasPrefix(strings.ToLower(p.Username), serviceAccountPrefix)
}

func incompleteRoles(err error) error {
	if errors.Is(err, ErrNotFound) {
		return ErrIncompleteRoles
	}
	return err
}

func (k *Keycloak) rolePeople(ctx context.Context, token, clientUUID, role string) ([]Person, error) {
	address := k.adminBase + "/admin/realms/" + k.realm + "/clients/" + clientUUID + "/roles/" + url.PathEscape(role) + "/users"
	const pageSize = 100
	out := []Person{}
	for first := 0; ; first += pageSize {
		var page []*gocloak.User
		resp, err := k.gc.GetRequestWithBearerAuth(ctx, token).SetResult(&page).
			SetQueryParams(map[string]string{"first": strconv.Itoa(first), "max": strconv.Itoa(pageSize), "briefRepresentation": "true"}).Get(address)
		switch {
		case err != nil:
			return nil, err
		case resp.StatusCode() == http.StatusNotFound:
			return nil, ErrIncompleteRoles
		case resp.IsError():
			return nil, errors.New("identity: keycloak role users failed")
		}
		for _, u := range page {
			if person, err := personFrom(u); err == nil {
				out = append(out, person)
			}
		}
		if len(page) < pageSize {
			return out, nil
		}
	}
}
