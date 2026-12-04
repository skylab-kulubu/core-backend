package openapi

import (
	"encoding/json"
	"strings"
	"testing"
)

const swagFixture = `{
  "openapi": "3.1.0",
  "servers": [{"url": "/"}],
  "paths": {
    "/health": {"get": {"operationId": "getHealth", "security": [{"": []}], "responses": {"204": {"description": "ok"}}}},
    "/members/resolve": {"post": {"operationId": "resolveMembers", "security": [{"keycloakApp": ["members:read"]}],
      "responses": {"200": {"description": "ok"}, "x-badges": [{"name": "Uygulama izni (yalnız servis hesabı)"}],
        "403": {"description": "no", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}}}}
  },
  "components": {
    "schemas": {"Problem": {"type": "object"}},
    "securitySchemes": {
      "keycloak": {"type": "oauth2", "flows": {"authorizationCode": {"authorizationUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/auth", "tokenUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token"}}},
      "keycloakApp": {"type": "oauth2", "flows": {"clientCredentials": {"tokenUrl": "https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token", "scopes": {"members:read": "\t\tÜye çözümü"}}}}
    }
  }
}`

func built(t *testing.T) map[string]any {
	t.Helper()
	out, err := Build([]byte(swagFixture))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func op(doc map[string]any, path, method string) map[string]any {
	return doc["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any)
}

func TestBuildWritesSwagsOutputTheWayTheContractAsks(t *testing.T) {
	doc := built(t)
	if servers, _ := json.Marshal(doc["servers"]); string(servers) != `[{"url":"/v1"}]` {
		t.Errorf("servers = %s", servers)
	}
	if security, _ := json.Marshal(op(doc, "/health", "get")["security"]); string(security) != `[]` {
		t.Errorf("public route security = %s, want []", security)
	}
	if security, _ := json.Marshal(op(doc, "/members/resolve", "post")["security"]); string(security) != `[{"keycloakApp":["members:read"]}]` {
		t.Errorf("service route security = %s", security)
	}
	resolve := op(doc, "/members/resolve", "post")
	if resolve["x-badges"] == nil || resolve["responses"].(map[string]any)["x-badges"] != nil {
		t.Errorf("x-badges not on the operation: %v", resolve)
	}
	forbidden, _ := json.Marshal(resolve["responses"].(map[string]any)["403"])
	if !strings.Contains(string(forbidden), `"application/problem+json"`) || strings.Contains(string(forbidden), `"application/json"`) {
		t.Errorf("problem response = %s", forbidden)
	}
	schemes := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)
	code := schemes["keycloak"].(map[string]any)["flows"].(map[string]any)["authorizationCode"].(map[string]any)
	if _, ok := code["scopes"].(map[string]any); !ok {
		t.Errorf("authorizationCode without scopes: %v", code)
	}
	app := schemes["keycloakApp"].(map[string]any)["flows"].(map[string]any)["clientCredentials"].(map[string]any)
	if app["scopes"].(map[string]any)["members:read"] != "Üye çözümü" {
		t.Errorf("scope description %q", app["scopes"].(map[string]any)["members:read"])
	}
}

func TestDocumentNamesTheDeploymentsRealm(t *testing.T) {
	sandbox := "https://e.yildizskylab.com/realms/e-skylab-sandbox"
	doc := string(Document(sandbox + "/"))
	if strings.Contains(doc, `"`+AnnotatedRealm+`/`) || !strings.Contains(doc, `"`+sandbox+`/protocol/openid-connect/token"`) {
		t.Error("the deployment's realm is not in the OAuth addresses")
	}
	if string(Document("")) != string(document) {
		t.Error("an empty issuer changed the document")
	}
}
