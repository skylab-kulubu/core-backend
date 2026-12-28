package identity

// InvalidError is an ErrInvalid that says why, as the problem code the API
// answers (docs/problem-codes.md, "Accounts, Groups and assignments").
// Fields are the problem's extension members: a field's name or a limit,
// never the value sent.
type InvalidError struct {
	Code   string
	Fields map[string]any
}

func (e *InvalidError) Error() string { return "identity: invalid: " + e.Code }
func (e *InvalidError) Unwrap() error { return ErrInvalid }

func invalid(code string) error { return &InvalidError{Code: code} }

// fieldRequired names the body's field that was left empty.
func fieldRequired(field string) error {
	return &InvalidError{Code: "field_required", Fields: map[string]any{"field": field}}
}

// displayNameTooLong names the display name over the limit.
func displayNameTooLong(field string) error {
	return &InvalidError{Code: "display_name_too_long", Fields: map[string]any{"field": field, "max": maxDisplayName}}
}

// namedRole refuses a client role without its client or its name.
func namedRole(role ClientRole) error {
	if role.ClientID == "" {
		return fieldRequired("clientId")
	}
	if role.Role == "" {
		return fieldRequired("role")
	}
	return nil
}

// queryInvalid names the query parameter with a value the route does not
// take.
func queryInvalid(param string) error {
	return &InvalidError{Code: "invalid_query", Fields: map[string]any{"param": param}}
}

// queryTooShort is a people search without enough characters.
func queryTooShort() error {
	return &InvalidError{Code: "query_too_short", Fields: map[string]any{"min": candidateQueryMin}}
}

// notATeam is a request on a Group that is not a Team (an area, a root, a
// Leader group), which only a Team takes.
func notATeam() error { return invalid("not_a_team") }

// conflictInKeycloak is Keycloak's 409: a value that must be unique (an
// e-mail, a username, a Group name) is already in use there.
func conflictInKeycloak() error { return invalid("identity_conflict") }
