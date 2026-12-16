package render

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func fixture(t *testing.T, name string) Document {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var d Document
	if err = json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := "testdata/" + name + ".golden"
	if *update {
		if err := os.WriteFile(path, []byte(got), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s changed:\n%s", path, got)
	}
}

func TestGolden(t *testing.T) {
	var entries []Service
	for _, name := range []string{"standard", "compatible", "mcp", "jobs"} {
		doc := fixture(t, name)
		if !doc.Usable() {
			t.Error(name, "not cacheable")
		}
		if issues := doc.Lint(); len(issues) > 0 {
			t.Error(name, issues)
		}
		host := name + ".example.com"
		entries = append(entries, doc.Service(host))
		golden(t, name+".llms.txt", doc.Short("https://"+host))
		golden(t, name+".llms-full.txt", doc.Full("https://"+host))
	}
	golden(t, "index.llms.txt", Index(entries))
	var b bytes.Buffer
	if err := IndexHTML.Execute(&b, entries); err != nil {
		t.Fatal(err)
	}
	golden(t, "index.html", b.String())
}

func TestLint(t *testing.T) {
	ref := object{"$ref": "#/components/schemas/Error", "description": "Rejected"}
	content := func(schema object) object {
		return object{"content": object{"application/json": object{"schema": schema}}}
	}
	head := func(body object) object {
		return object{"operationId": "getHeaders", "summary": "Read headers", "responses": object{"200": body, "404": content(ref)}}
	}

	t.Run("protocol still requires schemas", func(t *testing.T) {
		d := fixture(t, "jobs")
		op := obj(obj(obj(d["paths"])["/v1/jobs"])["post"])
		op["x-protocol"] = "bark"
		responses := obj(op["responses"])
		responses["403"] = content(object{"type": "string"})
		if issues := d.Lint(); len(issues) > 0 {
			t.Fatal(issues)
		}
		responses["403"] = object{}
		if !strings.Contains(strings.Join(d.Lint(), " "), "403 response schema") {
			t.Fatal("missing protocol error schema")
		}
	})
	for _, tc := range []struct {
		path  string
		value any
		issue string
	}{
		{"x-protocol", "bark", "belongs"},
		{"op.x-protocol", "bark", ""},
		{"paths./v1/jobs/{id}.get.parameters", []any{object{"name": "id", "in": "query", "schema": object{}}}, "path parameter"},
		{"paths./v1/jobs/{id}.get.parameters", []any{object{"name": "id", "in": "path", "schema": object{}}}, ""},
		{"op.responses.202", content(object{"$ref": "#/components/schemas/Missing", "description": "Accepted"}), "unresolved $ref"},
		{"op.responses.202", content(ref), ""},
		{"op.responses.403", object{}, "403 response schema"},
		{"op.responses.403", content(object{"type": "object"}), "403 (4xx)"},
		{"op.responses.403", content(ref), ""},
		{"op.responses.403", object{"content": object{"text/plain": object{"schema": ref}}}, "application/json"},
		{"paths./v1/jobs.head", head(object{}), ""},
		{"paths./v1/jobs.head", head(object{"content": object{"application/json": object{}}}), "200 response schema"},
		{"openapi", "3.0.0", "3.1"},
		{"openapi", "3.1.bad", "3.1"}, {"openapi", "3.1.12", ""},
		{"op.responses.500", object{}, "500 response schema"},
		{"op.responses.5XX", content(ref), ""},
		{"op.responses.default", object{}, "default response schema"},
		{"op.responses.default", content(object{"type": "object"}), ""},
		{"info.title", " ", "info.title"}, {"info.summary", "", "info.summary"}, {"info.description", nil, "info.description"},
		{"info.title", "# Title", "info.title"}, {"info.summary", "Text\n## H2", "info.summary"}, {"info.description", "### Heading", "info.description"},
		{"info.version", "2", "info.version"}, {"servers", []any{}, "servers"}, {"servers", []any{object{"url": "relative"}}, "server URL"},
		{"paths", object{}, "operation or x-mcp"}, {"paths", nil, "paths must"},
		{"x-conventions", "v2", "joy-v1"}, {"x-cost", true, "belongs"}, {"x-danger", "high", "belongs"},
		{"op.operationId", nil, "operationId"}, {"op.operationId", "List_Jobs", "operationId"}, {"op.operationId", "jobsList", "operationId"}, {"op.operationId", "getJob", "unique"},
		{"op.x-protocol", "", "x-protocol"},
		{"op.summary", " ", "summary"}, {"op.x-cost", false, "x-cost"}, {"op.x-danger", "low", "x-danger"}, {"op.x-mcp", object{}, "belongs"}, {"op.x-conventions", "joy-v1", "belongs"},
		{"op.parameters", []any{object{"name": "a"}}, "parameter schema"},
		{"op.requestBody", object{}, "requestBody schema"},
		{"op.responses", object{}, "2xx"}, {"op.responses.202", object{}, "202 response schema"},
		{"op.responses.202.content.application/json.schema", nil, "202 response schema"},
		{"op.responses.401", nil, "4xx"}, {"op.responses.401.content.application/json.schema", object{"type": "object"}, "4xx"},
		{"op.responses.401.content.application/json.schema.$ref", "#/components/schemas/Job", "4xx"},
		{"components.schemas.Error", nil, "4xx"},
		{"op.responses.202", object{"content": object{"text/event-stream": object{}}}, ""},
		{"op.responses", object{"204": object{}, "400": object{"content": object{"application/json": object{"schema": object{"$ref": "#/components/schemas/Error"}}}}}, ""},
		{"x-mcp", false, "x-mcp"}, {"x-mcp.url", "ftp://example.com", "x-mcp"}, {"x-mcp.transport", "", "x-mcp"}, {"x-mcp.auth", nil, "x-mcp"}, {"x-mcp.tools", nil, "x-mcp"}, {"x-mcp.tools", []any{object{"name": "a"}}, "description"}, {"x-mcp.tools", []any{object{"description": "a"}}, "name"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			name := "jobs"
			if strings.HasPrefix(tc.path, "x-mcp") {
				name = "mcp"
			}
			d := fixture(t, name)
			m := object(d)
			path := strings.Split(tc.path, ".")
			if path[0] == "op" {
				m = obj(obj(obj(d["paths"])["/v1/jobs"])["post"])
				path = path[1:]
			}
			for _, key := range path[:len(path)-1] {
				m = obj(m[key])
			}
			m[path[len(path)-1]] = tc.value
			issues := strings.Join(d.Lint(), "\n")
			if tc.issue == "" && issues != "" || !strings.Contains(issues, tc.issue) {
				t.Errorf("want %q, got %q", tc.issue, issues)
			}
		})
	}
}

func TestLintProtocol(t *testing.T) {
	d := fixture(t, "jobs")
	op := obj(obj(obj(d["paths"])["/v1/jobs"])["post"])
	op["x-protocol"] = "bark"
	delete(obj(op["responses"]), "401")
	delete(obj(op["responses"]), "404")
	if issues := d.Lint(); len(issues) != 0 {
		t.Error(issues)
	}
}

func TestPointers(t *testing.T) {
	d := Document{"a/b": object{"~name": object{"type": "string"}}, "self": object{"$ref": "#/self"}}
	if d.resolve(object{"$ref": "#/a~1b/~0name"})["type"] != "string" || len(d.resolve(d["self"])) != 0 {
		t.Fatal("unexpected reference resolution")
	}
}

func responseDoc(schema object) Document {
	return Document{"paths": object{"/test": object{"get": object{"responses": object{"200": object{"content": object{"application/json": object{"schema": schema}}}}}}}}
}

func TestAllOf(t *testing.T) {
	first := object{"type": "object", "required": []any{"a"}, "properties": object{"a": object{"type": "integer", "minimum": 1}}}
	second := object{"required": []any{"b"}, "properties": object{"a": object{"minimum": 3, "maximum": 5}, "b": object{"type": "boolean"}}}
	d := responseDoc(object{"allOf": []any{object{"$ref": "#/first"}, second}})
	d["first"] = first
	out := d.Full("")
	for _, want := range []string{"`a` | integer | Required. minimum: `3`. maximum: `5`.", "`b` | boolean | Required.", `{"a":3,"b":false}`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	for _, bad := range []object{{"type": "string"}, {"maximum": 0}, {"pattern": "x"}} {
		obj(second["properties"])["a"] = bad
		if out = d.Full(""); strings.Contains(out, "```json") || strings.Contains(out, "integer or string") {
			t.Fatal(out)
		}
	}
}

func TestExpansionLimits(t *testing.T) {
	ref := object{"$ref": "#/Node"}
	d := responseDoc(ref)
	d["Node"] = object{"properties": object{"child": ref, "other": ref}}
	if out := d.Full(""); !strings.Contains(out, "truncated") || strings.Count(out, "Recursive reference") != 2 {
		t.Fatal(out)
	}
	for i := range 20 {
		next := object{"$ref": fmt.Sprintf("#/level%d", i)}
		d[fmt.Sprintf("level%d", i)] = d["Node"]
		d["Node"] = object{"properties": object{"left": next, "right": next}}
	}
	if out := d.Full(""); len(out) > maxOutput || !strings.HasSuffix(out, truncated) {
		t.Fatal(len(out))
	}
	d["info"] = object{"description": strings.Repeat("a", maxOutput)}
	for _, out := range []string{d.Full(""), d.Short("")} {
		if len(out) > maxOutput || !strings.HasSuffix(out, truncated) {
			t.Fatal(len(out))
		}
	}
}

func TestSingleLineFields(t *testing.T) {
	attack := "Link](https://example.org)\r\n## Forged\n[more](https://example.org)"
	d := fixture(t, "jobs")
	info := obj(d["info"])
	info["summary"] = attack
	info["title"] = attack
	obj(obj(obj(d["paths"])["/v1/jobs"])["get"])["summary"] = attack
	for _, out := range []string{d.Short(""), d.Full(""), Index([]Service{d.Service("example.com")})} {
		if strings.Contains(out, "\n## Forged") || strings.Contains(out, "[more](") || !strings.Contains(out, `\#\# Forged`) {
			t.Fatal(out)
		}
	}
}

func TestRepeatedPathExampleLimit(t *testing.T) {
	path := strings.Repeat("/{id}", 16384)
	value := strings.Repeat("a", 64<<10)
	values := map[string]string{"id": value}
	// A naive replacement would allocate over 1 GiB. The length check
	// rejects the expansion before allocating any storage for the result.
	if allocations := testing.AllocsPerRun(10, func() {
		if s, ok := examplePath(path, values); ok || s != "" {
			t.Fatal("oversized example built")
		}
	}); allocations != 0 {
		t.Fatalf("oversized path allocated %.0f times", allocations)
	}
	param := object{"in": "path", "name": "id", "example": value, "schema": object{"type": "string"}}
	op := object{"parameters": []any{param}, "responses": object{"204": object{"description": "Done"}}}
	d := Document{"paths": object{path: object{"get": op}}}
	out := d.Full("")
	if len(out) > maxOutput || strings.Contains(out, "curl -s") || !strings.Contains(out, "Done") || strings.Contains(out, "truncated") {
		t.Fatal("expected a complete reference without the oversized curl example")
	}
}

func TestOversizedSchemaExample(t *testing.T) {
	d := responseDoc(object{"type": "string", "example": strings.Repeat("x", maxOutput+1)})
	if got := d.Full(""); strings.Contains(got, "truncated") || strings.Contains(got, "```json") || !strings.Contains(got, "string") {
		t.Fatal("only the oversized example should be omitted")
	}
}

func TestPathAllOfCandidate(t *testing.T) {
	param := object{"in": "path", "name": "id", "schema": object{"allOf": []any{
		object{"type": "integer"}, object{"minimum": 42, "maximum": 50},
	}}}
	op := object{"parameters": []any{param}}
	d := Document{"paths": object{"/items/{id}/{id}": object{"get": op}}}
	if got := d.Full(""); !strings.Contains(got, "'/items/42/42'") {
		t.Fatal(got)
	}
	param["example"] = 51
	if got := d.Full(""); strings.Contains(got, "curl -s") {
		t.Fatal(got)
	}
}

func TestNonSchemaReferenceBudget(t *testing.T) {
	d := Document{"paths": object{"/test": object{"get": object{"responses": object{"200": object{"$ref": "#/r0"}}}}}}
	for i := range maxNodes + 1 {
		d[fmt.Sprintf("r%d", i)] = object{"$ref": fmt.Sprintf("#/r%d", i+1)}
	}
	if got := d.Full(""); !strings.HasSuffix(got, truncated) {
		t.Fatal("response chain not counted")
	}
}

func TestAllOfManyBranches(t *testing.T) {
	branches := make([]any, 2000)
	for i := range branches {
		branches[i] = object{"required": []any{"id"}, "description": fmt.Sprintf("Rule %d.", i)}
	}
	s := object{"properties": object{"id": object{"type": "integer"}}, "allOf": branches}
	d := responseDoc(s)
	got := d.Full("")
	if !strings.Contains(got, "Rule 0. Rule 1.") || !strings.Contains(got, "Rule 1999.") || !strings.Contains(got, "`id` | integer | Required.") {
		t.Fatal("missing merged constraints")
	}
}
