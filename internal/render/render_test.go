package render

import (
	"bytes"
	"encoding/json"
	"flag"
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
	for _, tc := range []struct {
		path  string
		value any
		issue string
	}{
		{"openapi", "3.0.0", "3.1"},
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
