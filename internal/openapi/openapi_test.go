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
    "/users/me": {"put": {"operationId": "replaceMe", "security": [{"keycloak": []}],
      "requestBody": {"required": true, "content": {"application/json": {"schema": {"oneOf": [{"type": "object"}, {"$ref": "#/components/schemas/Body", "description": "d", "summary": "body"}]}}}},
      "responses": {"200": {"description": "pdf", "content": {"application/pdf": {"schema": {"type": "file"}}}},
        "404": {"description": "no", "content": {"application/pdf": {"schema": {"$ref": "#/components/schemas/Problem"}}, "image/png": {"schema": {"$ref": "#/components/schemas/Problem"}}}}}}},
    "/uploads": {"post": {"operationId": "upload", "security": [{"keycloak": []}],
      "requestBody": {"content": {"application/json": {"schema": {"oneOf": [{"type": "object"}, {"$ref": "#/components/schemas/Form", "summary": "body"}]}}, "multipart/form-data": {"schema": {"type": "object"}}}},
      "responses": {"204": {"description": "ok"}}}},
    "/sessions/{id}": {"get": {"operationId": "getSession", "security": [{"keycloak": []}, {"": []}], "responses": {"200": {"description": "ok"}}}},
    "/c/{serial}": {"get": {"operationId": "openShortCertificatePage", "security": [{"": []}], "responses": {"302": {"description": "ok"}, "x-servers": [{"url": "/"}]}}},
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

func TestBuildWritesBodiesTheWayOpenAPI31Does(t *testing.T) {
	doc := built(t)
	put := op(doc, "/users/me", "put")
	if body, _ := json.Marshal(put["requestBody"].(map[string]any)["content"]); string(body) != `{"application/json":{"schema":{"$ref":"#/components/schemas/Body","description":"d"}}}` {
		t.Errorf("JSON body = %s", body)
	}
	if file, _ := json.Marshal(put["responses"].(map[string]any)["200"].(map[string]any)["content"]); string(file) != `{"application/pdf":{"schema":{"format":"binary","type":"string"}}}` {
		t.Errorf("file body = %s", file)
	}
	if problem, _ := json.Marshal(put["responses"].(map[string]any)["404"].(map[string]any)["content"]); string(problem) != `{"application/problem+json":{"schema":{"$ref":"#/components/schemas/Problem"}}}` {
		t.Errorf("problem body of a file route = %s", problem)
	}
	if form, _ := json.Marshal(op(doc, "/uploads", "post")["requestBody"].(map[string]any)["content"]); string(form) != `{"multipart/form-data":{"schema":{"$ref":"#/components/schemas/Form"}}}` {
		t.Errorf("form body = %s", form)
	}
}

func TestBuildRefusesAFormParameter(t *testing.T) {
	fixture := strings.Replace(swagFixture, `"multipart/form-data": {"schema": {"type": "object"}}`,
		`"application/x-www-form-urlencoded": {"schema": {"oneOf": [{"title": "image", "type": "file"}]}}`, 1)
	if _, err := Build([]byte(fixture)); err == nil || !strings.Contains(err.Error(), "POST /uploads") {
		t.Errorf("err = %v", err)
	}
}

func TestBuildWritesAnOptionalSignInAndProblemExtensions(t *testing.T) {
	doc := built(t)
	if security, _ := json.Marshal(op(doc, "/sessions/{id}", "get")["security"]); string(security) != `[{"keycloak":[]},{}]` {
		t.Errorf("optional sign-in security = %s", security)
	}
	problem := doc["components"].(map[string]any)["schemas"].(map[string]any)["Problem"].(map[string]any)
	if problem["additionalProperties"] != true {
		t.Errorf("Problem takes no extension member: %v", problem)
	}
}

func TestBuildWritesARouteOutsideV1WithItsPathsServers(t *testing.T) {
	doc := built(t)
	item := doc["paths"].(map[string]any)["/c/{serial}"].(map[string]any)
	if servers, _ := json.Marshal(item["servers"]); string(servers) != `[{"url":"/"}]` {
		t.Errorf("path servers = %s", servers)
	}
	if _, ok := item["get"].(map[string]any)["x-servers"]; ok {
		t.Error("x-servers left on the operation")
	}
}

// A property an answer carries as null is anyOf its schema and null.
func TestBuildWritesNullableProperties(t *testing.T) {
	swag := `{"openapi":"3.1.0","paths":{},"components":{"schemas":{"MyShell":{"type":"object","required":["profilePicture"],"properties":{"profilePicture":{"$ref":"#/components/schemas/ShellProfilePicture","description":"d"}}}}}}`
	out, err := Build([]byte(swag))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	p := doc["components"].(map[string]any)["schemas"].(map[string]any)["MyShell"].(map[string]any)["properties"].(map[string]any)["profilePicture"]
	got, _ := json.Marshal(p)
	if string(got) != `{"anyOf":[{"$ref":"#/components/schemas/ShellProfilePicture"},{"type":"null"}],"description":"d"}` {
		t.Errorf("profilePicture = %s", got)
	}
}

// A list of points is a list of numbers, though points are integers in Go.
func TestBuildWritesPointsAsNumbers(t *testing.T) {
	out, err := Build([]byte(`{"openapi":"3.1.0","paths":{},"components":{"schemas":{"scoring.Points":{"type":"integer","enum":[1000000000000]}}}}`))
	if err != nil || !strings.Contains(string(out), `"type": "number"`) || strings.Contains(string(out), "enum") {
		t.Errorf("%s %v", out, err)
	}
}
