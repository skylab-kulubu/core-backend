package news

import "context"

// clientSources is the source a change made with a person's token names,
// by the Keycloak client the token was issued to (azp). A client not in
// the table (the panel's, core-frontend's, any other) is panel. Only the
// audit record reads it: no right depends on it.
var clientSources = map[string]string{
	"skyapp": SourceSkyApp,
}

// SourceOfClient is the source of a change made through client (a token's
// azp): the table's, else panel.
func SourceOfClient(client string) string {
	if s, ok := clientSources[client]; ok {
		return s
	}
	return SourcePanel
}

// WithClient makes the News and audit rows written under ctx name the
// source of client (SourceOfClient). An import's source (withSource) set
// after it wins.
func WithClient(ctx context.Context, client string) context.Context {
	return withSource(ctx, SourceOfClient(client))
}
