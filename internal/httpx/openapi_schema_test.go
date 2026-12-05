package httpx_test

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/openapi"
)

// The document's responses are written by hand in swag's annotations, so a
// wrong one passes make docs and the gate. The sample tests of api-belge
// 07–10 call a route for real and check its answer against the document
// with documentedResponse: a field the body carries but the schema does not
// name, a value of another type, a status or content type the operation
// does not document, all fail.

var (
	servedDocumentOnce sync.Once
	servedDocument     map[string]any
	servedDocumentErr  error
)

func openAPIDocument(t *testing.T) map[string]any {
	t.Helper()
	servedDocumentOnce.Do(func() {
		servedDocumentErr = json.Unmarshal(openapi.Document(""), &servedDocument)
	})
	if servedDocumentErr != nil {
		t.Fatal(servedDocumentErr)
	}
	return servedDocument
}

// documentedResponse reads resp's body and checks it against the operation
// method path (the document's path, such as /users/{id}): the operation
// documents resp's status and content type, and a JSON body matches the
// documented schema. It returns the body.
func documentedResponse(t *testing.T, method, path string, resp *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	doc := openAPIDocument(t)
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths[path].(map[string]any)
	op, _ := item[strings.ToLower(method)].(map[string]any)
	if op == nil {
		t.Fatalf("%s %s is not in the document", method, path)
	}
	responses, _ := op["responses"].(map[string]any)
	response, _ := responses[strconv.Itoa(resp.StatusCode)].(map[string]any)
	if response == nil {
		t.Fatalf("%s %s answered %d, which the document does not name; body %s", method, path, resp.StatusCode, body)
	}
	content, _ := response["content"].(map[string]any)
	if len(content) == 0 {
		if len(body) != 0 {
			t.Errorf("%s %s %d: the document names no body, the route sent %q", method, path, resp.StatusCode, body)
		}
		return body
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get(fiber.HeaderContentType))
	if err != nil {
		t.Fatalf("%s %s %d: content type %q: %v", method, path, resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), err)
	}
	media, _ := content[mediaType].(map[string]any)
	if media == nil {
		names := make([]string, 0, len(content))
		for name := range content {
			names = append(names, name)
		}
		sort.Strings(names)
		t.Fatalf("%s %s %d: content type %s, the document names %v", method, path, resp.StatusCode, mediaType, names)
	}
	schema, _ := media["schema"].(map[string]any)
	if schema == nil || !(mediaType == fiber.MIMEApplicationJSON || strings.HasSuffix(mediaType, "+json")) {
		return body
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("%s %s %d: body is not JSON: %v", method, path, resp.StatusCode, err)
	}
	for _, problem := range matchSchema(doc, schema, value, "body") {
		t.Errorf("%s %s %d: %s", method, path, resp.StatusCode, problem)
	}
	return body
}

// matchSchema lists where value departs from schema. A null passes any
// schema: Go writes a nil slice, map or pointer as null whatever the type.
// An object with properties takes no other field unless additionalProperties
// says so.
func matchSchema(doc, schema map[string]any, value any, at string) []string {
	schema = resolveSchema(doc, schema)
	if value == nil {
		return nil
	}
	if subs, ok := schema["oneOf"].([]any); ok {
		return matchAny(doc, subs, value, at)
	}
	if subs, ok := schema["anyOf"].([]any); ok {
		return matchAny(doc, subs, value, at)
	}
	if _, ok := schema["allOf"]; ok {
		schema = mergeAllOf(doc, schema)
	}
	var problems []string
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if fmt.Sprint(e) == fmt.Sprint(value) {
				found = true
				break
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("%s: %v is not one of %v", at, value, enum))
		}
	}
	kind := jsonKind(value)
	if types := schemaTypes(schema); len(types) > 0 && !typeAllows(types, kind) {
		return append(problems, fmt.Sprintf("%s: a %s, the document says %v", at, kind, types))
	}
	switch v := value.(type) {
	case map[string]any:
		properties, _ := schema["properties"].(map[string]any)
		additional := schema["additionalProperties"]
		for name, field := range v {
			if p, ok := properties[name].(map[string]any); ok {
				problems = append(problems, matchSchema(doc, p, field, at+"."+name)...)
				continue
			}
			switch a := additional.(type) {
			case map[string]any:
				problems = append(problems, matchSchema(doc, a, field, at+"."+name)...)
			case bool:
				if !a {
					problems = append(problems, fmt.Sprintf("%s.%s is not in the document", at, name))
				}
			default:
				if len(properties) > 0 {
					problems = append(problems, fmt.Sprintf("%s.%s is not in the document", at, name))
				}
			}
		}
		required, _ := schema["required"].([]any)
		for _, r := range required {
			if _, ok := v[fmt.Sprint(r)]; !ok {
				problems = append(problems, fmt.Sprintf("%s.%v is required but missing", at, r))
			}
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, e := range v {
				problems = append(problems, matchSchema(doc, items, e, fmt.Sprintf("%s[%d]", at, i))...)
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func matchAny(doc map[string]any, subs []any, value any, at string) []string {
	var first []string
	for i, s := range subs {
		sub, _ := s.(map[string]any)
		problems := matchSchema(doc, sub, value, at)
		if len(problems) == 0 {
			return nil
		}
		if i == 0 {
			first = problems
		}
	}
	return append([]string{at + ": matches none of the alternatives; the first says:"}, first...)
}

// resolveSchema follows $ref to components.schemas.
func resolveSchema(doc, schema map[string]any) map[string]any {
	for i := 0; i < 32; i++ {
		ref, ok := schema["$ref"].(string)
		if !ok {
			return schema
		}
		name, found := strings.CutPrefix(ref, "#/components/schemas/")
		if !found {
			panic("unsupported $ref " + ref)
		}
		components, _ := doc["components"].(map[string]any)
		schemas, _ := components["schemas"].(map[string]any)
		next, _ := schemas[name].(map[string]any)
		if next == nil {
			panic("no schema " + name)
		}
		schema = next
	}
	panic("$ref loop")
}

// mergeAllOf is an allOf schema as one object: the properties and required
// fields of every part (swag writes {object} T{field=U} this way).
func mergeAllOf(doc, schema map[string]any) map[string]any {
	merged := map[string]any{}
	properties := map[string]any{}
	var required []any
	parts := []map[string]any{schema}
	for _, s := range schema["allOf"].([]any) {
		sub, _ := s.(map[string]any)
		sub = resolveSchema(doc, sub)
		if _, ok := sub["allOf"]; ok {
			sub = mergeAllOf(doc, sub)
		}
		parts = append(parts, sub)
	}
	for _, part := range parts {
		for k, v := range part {
			switch k {
			case "allOf":
			case "properties":
				for name, p := range v.(map[string]any) {
					properties[name] = p
				}
			case "required":
				required = append(required, v.([]any)...)
			default:
				merged[k] = v
			}
		}
	}
	merged["properties"] = properties
	if len(required) > 0 {
		merged["required"] = required
	}
	return merged
}

func schemaTypes(schema map[string]any) []string {
	switch t := schema["type"].(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			out = append(out, fmt.Sprint(e))
		}
		return out
	}
	return nil
}

func jsonKind(value any) string {
	switch v := value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		if v == math.Trunc(v) {
			return "integer"
		}
		return "number"
	}
	return fmt.Sprintf("%T", value)
}

func typeAllows(types []string, kind string) bool {
	for _, t := range types {
		if t == kind || t == "number" && kind == "integer" {
			return true
		}
	}
	return false
}

// The status routes answer as the document says (the helper's own check:
// a body-less 204 and a JSON 200).
func TestStatusRoutesAnswerAsDocumented(t *testing.T) {
	app := httpx.New(memoryDeps())
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/health", nil))
	if err != nil {
		t.Fatal(err)
	}
	documentedResponse(t, fiber.MethodGet, "/health", resp)
	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	documentedResponse(t, fiber.MethodGet, "/openapi.json", resp)
}

// matchSchema catches a field the document does not name and a value of
// another type, and lets null through.
func TestMatchSchemaRefusesUndocumentedFields(t *testing.T) {
	doc := map[string]any{"components": map[string]any{"schemas": map[string]any{
		"T": map[string]any{"type": "object", "properties": map[string]any{
			"a": map[string]any{"type": "string"},
			"n": map[string]any{"type": "integer"},
			"l": map[string]any{"type": "array", "items": map[string]any{"type": "boolean"}},
		}, "required": []any{"a"}},
	}}}
	ref := map[string]any{"$ref": "#/components/schemas/T"}
	cases := []struct {
		body string
		bad  bool
	}{
		{`{"a":"x","n":1,"l":[true]}`, false},
		{`{"a":"x","n":null,"l":null}`, false},
		{`{"a":"x","extra":1}`, true},
		{`{"a":"x","n":1.5}`, true},
		{`{"a":"x","l":["no"]}`, true},
		{`{"n":1}`, true},
		{`[]`, true},
	}
	for _, c := range cases {
		var v any
		if err := json.Unmarshal([]byte(c.body), &v); err != nil {
			t.Fatal(err)
		}
		if got := matchSchema(doc, ref, v, "body"); (len(got) > 0) != c.bad {
			t.Errorf("%s: problems %v, want bad=%t", c.body, got, c.bad)
		}
	}
}
