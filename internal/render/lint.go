package render

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var placeholder = regexp.MustCompile(`\{([^{}]+)\}`)

var heading = regexp.MustCompile(`(?m)^[ \t]*#{1,6}([ \t]+|$)`)

var camel = regexp.MustCompile(`^([a-z]+)([A-Z][a-zA-Z0-9]*)?$`)

var verbs = strings.Fields(`
accept ack acknowledge activate add analyze append apply archive assign attach
authenticate authorize batch bind broadcast build cancel change chat check clear clone
close complete confirm connect convert copy count create deactivate decode delete deliver
describe detach disable disconnect discover dismiss dispatch download edit embed enable
encode enqueue estimate exchange execute expand export fetch find finish forward generate
get grant handle import inspect invite issue join launch leave link list load lock log
login logout mark merge moderate move notify open parse patch pause ping poll post preview
process provision publish pull purge push query read receive refresh register reject
remove rename render replace replay reply request reroll resend reset resolve restart
restore resume retry return revoke rotate run save scan schedule search select send set
share sign start stop stream submit subscribe summarize sync test toggle track transcribe
transfer translate trigger unbind unlink unlock unregister unsubscribe update upload
validate verify wait watch
`)

func validID(id string) bool {
	match := camel.FindStringSubmatch(id)
	return match != nil && slices.Contains(verbs, match[1])
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http")
}

func (d Document) Lint() []string {
	var issues []string
	issue := func(s string) { issues = append(issues, s) }
	if !d.validVersion() {
		issue("openapi must be 3.1.x")
	}
	info := obj(d["info"])
	for _, name := range []string{"title", "summary", "description"} {
		v := str(info[name])
		if v == "" || heading.MatchString(v) {
			issue("info." + name + " must be nonempty without Markdown headings")
		}
	}
	if info["version"] != "1" {
		issue("info.version must be 1")
	}
	servers := array(d["servers"])
	if len(servers) == 0 {
		issue("servers must be nonempty")
	}
	for _, server := range servers {
		if !validURL(str(obj(server)["url"])) {
			issue("invalid server URL")
		}
	}
	_, joy := d["x-conventions"]
	if joy && d["x-conventions"] != "joy-v1" {
		issue("x-conventions must be joy-v1")
	}
	mcp, hasMCP := d["x-mcp"]
	if hasMCP {
		m := obj(mcp)
		tools, ok := m["tools"].([]any)
		if !validURL(str(m["url"])) || str(m["transport"]) == "" || str(m["auth"]) == "" || !ok {
			issue("x-mcp requires url, transport, auth and tools")
		}
		for i, t := range tools {
			if str(obj(t)["name"]) == "" || str(obj(t)["description"]) == "" {
				issue(fmt.Sprintf("x-mcp.tools[%d] requires name and description", i))
			}
		}
	}
	if obj(d["paths"]) == nil {
		issue("paths must be an object")
	}
	for _, key := range []string{"x-danger", "x-cost", "x-protocol"} {
		if _, ok := d[key]; ok {
			issue(key + " belongs on an operation")
		}
	}
	d.checkRefs(object(d), issue)
	ids := map[string]bool{}
	for op := range d.operations(nil) {
		m := op.data
		report := func(s string) { issue(op.method + " " + op.path + ": " + s) }
		id := str(m["operationId"])
		if !validID(id) || ids[id] {
			report("operationId must be unique, camelCase and start with a verb")
		}
		ids[id] = true
		if str(m["summary"]) == "" {
			report("missing summary")
		}
		if v, ok := m["x-danger"]; ok && v != "high" {
			report("x-danger must be high")
		}
		if v, ok := m["x-cost"]; ok && v != true {
			report("x-cost must be true")
		}
		for _, key := range []string{"x-mcp", "x-conventions"} {
			if _, ok := m[key]; ok {
				report(key + " belongs at the document root")
			}
		}
		pathParams := map[string]bool{}
		for _, p := range op.parameters {
			if p["in"] == "path" {
				pathParams[str(p["name"])] = true
			}
			if !d.hasSchema(p) && !d.schemas(d.content(p), false) {
				report("missing parameter schema for " + str(p["name"]))
			}
		}
		for _, match := range placeholder.FindAllStringSubmatch(op.path, -1) {
			if !pathParams[match[1]] {
				report("missing path parameter for " + match[0])
			}
		}
		if body, ok := m["requestBody"]; ok && !d.schemas(d.content(body), false) {
			report("missing requestBody schema")
		}
		responses := obj(m["responses"])
		success, clientError := false, false
		requireError := joy && str(m["x-protocol"]) == ""
		for _, code := range keys(responses) {
			content := d.content(responses[code])
			if status(code, '2') {
				success = true
				if code != "204" && (op.method != "HEAD" || len(content) > 0) && !d.schemas(content, true) {
					report("missing " + code + " response schema")
				}
			}
			if (status(code, '5') || code == "default") && !d.schemas(content, false) {
				report("missing " + code + " response schema")
			}
			if status(code, '4') {
				clientError = true
				if !d.schemas(content, false) {
					report("missing " + code + " response schema (4xx)")
				}
				media := obj(content["application/json"])
				if requireError && (obj(media["schema"])["$ref"] != "#/components/schemas/Error" || !d.hasSchema(media)) {
					report(code + " (4xx) application/json must reference Error")
				}
			}
		}
		if !success {
			report("missing 2xx response")
		}
		if p, ok := m["x-protocol"]; ok && str(p) == "" {
			report("x-protocol must name the protocol")
		}
		if requireError && !clientError {
			report("missing 4xx response referencing Error")
		}
	}
	if len(ids) == 0 && !hasMCP {
		issue("at least one operation or x-mcp is required")
	}
	return issues
}

func (d Document) hasSchema(media object) bool {
	s := obj(media["schema"])
	return s != nil && (s["$ref"] == nil || d.pointer(str(s["$ref"])) != nil)
}

func (d Document) schemas(content object, allowStream bool) bool {
	for typ, v := range content {
		if allowStream && typ == "text/event-stream" {
			continue
		}
		if !d.hasSchema(obj(v)) {
			return false
		}
	}
	return len(content) > 0
}

// Check the reference itself, independently of descriptive siblings.
func (d Document) checkRefs(v any, issue func(string)) {
	switch m := v.(type) {
	case object:
		for _, k := range keys(m) {
			if k == "$ref" {
				if ref := str(m[k]); strings.HasPrefix(ref, "#/") && d.pointer(ref) == nil {
					issue("unresolved $ref " + ref)
				}
				continue
			}
			if k != "example" && k != "default" && k != "enum" {
				d.checkRefs(m[k], issue)
			}
		}
	case []any:
		for _, item := range m {
			d.checkRefs(item, issue)
		}
	}
}
