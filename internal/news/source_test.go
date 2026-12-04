package news

import (
	"context"
	"testing"
)

// A change names its source by the token's client (azp): sky-app's
// skyapp, the panel's and any other client panel; an import keeps its own.
func TestSourceOfClient(t *testing.T) {
	t.Parallel()
	for client, want := range map[string]string{
		"skyapp":        SourceSkyApp,
		"core-frontend": SourcePanel,
		"frontend-main": SourcePanel,
		"unknown":       SourcePanel,
		"":              SourcePanel,
	} {
		if got := SourceOfClient(client); got != want {
			t.Errorf("%q: %q, want %q", client, got, want)
		}
		if got := sourceOf(WithClient(context.Background(), client)); got != want {
			t.Errorf("%q in ctx: %q, want %q", client, got, want)
		}
	}
	if got := sourceOf(context.Background()); got != SourcePanel {
		t.Errorf("no client: %q, want panel", got)
	}
	if got := sourceOf(withSource(WithClient(context.Background(), "skyapp"), SourceImport)); got != SourceImport {
		t.Errorf("import under skyapp: %q, want import", got)
	}
}
