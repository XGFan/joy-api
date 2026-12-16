package render

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

var escapeLine = strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]", "#", "\\#", "<", "&lt;", ">", "&gt;", "`", "&#96;")

func singleLine(v any) string { return strings.Join(strings.Fields(str(v)), " ") }

func line(v any) string { return escapeLine.Replace(singleLine(v)) }

func (d Document) intro(b *output) {
	info := obj(d["info"])
	fmt.Fprintf(b, "# %s\n\n> %s\n\n%s\n", line(info["title"]), line(info["summary"]), str(info["description"]))
	if m := obj(d["x-mcp"]); m != nil {
		fmt.Fprintf(b, "\nMCP: connect to %s via %s. Authentication: %s.\n", line(m["url"]), line(m["transport"]), line(m["auth"]))
		for _, v := range array(m["tools"]) {
			tool := obj(v)
			fmt.Fprintf(b, "\n- `%s`: %s", line(tool["name"]), line(tool["description"]))
		}
		b.WriteString("\n")
	}
	if d["x-conventions"] == "joy-v1" {
		b.WriteString("\nSend `Authorization: Bearer $API_KEY`. Errors use HTTP status codes and `{\"error\":\"code\",\"message\":\"description\"}`. Lists return `items`, `next_cursor` and `has_more`. Pass `next_cursor` as `cursor` with `limit` (default 20, maximum 100). For HTTP 202, wait `Retry-After` seconds and GET `poll_url` until `status` is `succeeded` or `failed`. On supported POSTs, reuse `Idempotency-Key` with the same body for 24 hours (a different body returns 409). On HTTP 429, wait `Retry-After` seconds before retrying.\n")
	}
}

func (d Document) Short(base string) string {
	return bounded(func(b *output) {
		d.intro(b)
		fmt.Fprintf(b, "\n## Docs\n\n- [Full API reference](%[1]s/llms-full.txt): every endpoint with parameters, schemas and examples\n- [OpenAPI 3.1](%[1]s/openapi.json)\n- [Interactive docs](%[1]s/docs)\n", base)
	})
}

func (d Document) Full(base string) string {
	return bounded(func(b *output) {
		d.intro(b)
		first := true
		for op := range d.operations(b) {
			if first {
				fmt.Fprintf(b, "\nBase URL: %s\nOpenAPI 3.1 spec: %s/openapi.json\n\n## Endpoints\n", base, base)
				first = false
			}
			d.endpoint(b, base, op)
		}
	})
}

func cell(s string) string { return strings.NewReplacer("|", "\\|", "\n", " ", "\r", "").Replace(s) }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func raw(v any) string { b, _ := json.Marshal(v); return string(b) }

func describe(desc string, s object) string {
	if desc == "" {
		desc = line(schemaDescription(s["description"]))
	}
	vals := []string{}
	for _, v := range array(s["enum"]) {
		vals = append(vals, fmt.Sprintf("`%v`", v))
	}
	if len(vals) > 0 {
		desc += " Allowed values: " + strings.Join(vals, ", ") + "."
	}
	for _, key := range []string{"default", "const", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "minLength", "maxLength", "pattern", "minItems", "maxItems", "multipleOf", "format"} {
		if v, ok := s[key]; ok {
			desc += fmt.Sprintf(" %s: `%v`.", key, v)
		}
	}
	return cell(strings.TrimSpace(desc))
}

const maxExample = 128 << 10

// Reject oversized examples before encoding. Check the exact encoded
// length again before writing, since escaping can expand the result.
func fitsExample(v any) bool {
	remaining := maxExample
	var visit func(any, int) bool
	visit = func(v any, depth int) bool {
		if depth > 64 || remaining <= 0 {
			return false
		}
		remaining--
		switch x := v.(type) {
		case string:
			remaining -= len(x)
		case object:
			for k, item := range x {
				remaining -= len(k)
				if !visit(item, depth+1) {
					return false
				}
			}
		case []any:
			for _, item := range x {
				if !visit(item, depth+1) {
					return false
				}
			}
		}
		return remaining >= 0
	}
	return visit(v, 0)
}

// Measure substitutions before allocating. Repeated placeholders can make
// a small path and a single example expand to gigabytes.
func examplePath(path string, values map[string]string) (string, bool) {
	var b strings.Builder
	size := 0
	for pass := range 2 {
		rest := path
		for rest != "" {
			literal, tail, found := strings.Cut(rest, "{")
			var value string
			if found {
				var name string
				name, rest, found = strings.Cut(tail, "}")
				if !found {
					return "", false
				}
				var ok bool
				value, ok = values[name]
				if !ok {
					return "", false
				}
			} else {
				rest = ""
			}
			if pass == 0 {
				if len(literal) > maxExample-size || len(value) > maxExample-size-len(literal) {
					return "", false
				}
				size += len(literal) + len(value)
			} else {
				b.WriteString(literal)
				b.WriteString(value)
			}
		}
		if pass == 0 {
			b.Grow(size)
		}
	}
	return b.String(), true
}

func (d Document) endpoint(b *output, base string, op operation) {
	m := op.data
	fmt.Fprintf(b, "\n### %s %s\n\n", op.method, line(op.path))
	if m["x-danger"] == "high" {
		b.WriteString("> Warning: This operation may spend real money or permanently delete user data. Confirm before proceeding.\n\n")
	}
	if m["x-cost"] == true {
		b.WriteString("> Cost: This operation incurs charges. Avoid repeated calls in loops.\n\n")
	}
	fmt.Fprintln(b, line(m["summary"]))
	if desc := str(m["description"]); desc != "" {
		fmt.Fprintf(b, "\n%s\n", desc)
	}

	showCurl := true
	parts := []string{"curl -s"}
	if op.method != "GET" {
		parts = append(parts, "-X "+op.method)
	}
	security, ok := m["security"]
	if !ok {
		security = d["security"]
	}
	for _, requirement := range array(security) {
		if len(obj(requirement)) == 0 {
			continue
		}
		parts = append(parts, `-H "Authorization: Bearer $API_KEY"`)
		break
	}
	pathValues := map[string]string{}
	paramBytes := 0
	query := url.Values{}
	if len(op.parameters) > 0 {
		b.WriteString("\n| Parameter | In | Required | Description |\n|---|---|---|---|\n")
	}
	for _, p := range op.parameters {
		name, in := str(p["name"]), str(p["in"])
		required := p["required"] == true || in == "path"
		yes := "no"
		if required {
			yes = "yes"
		}
		schema, ex, safe := d.schema(b, p)
		showCurl = showCurl && safe
		fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", cell(line(name)), cell(line(in)), yes, describe(line(p["description"]), schema))
		if !showCurl || (!required && ex == nil) {
			continue
		}
		value := "<" + name + ">"
		switch x := ex.(type) {
		case string:
			value = x
		case nil:
		case int, float64, bool:
			value = fmt.Sprint(x)
		default:
			showCurl = false
			continue
		}
		paramBytes += len(value) + len(name)
		if paramBytes > maxExample {
			showCurl = false
			continue
		}
		switch in {
		case "path":
			pathValues[name] = url.PathEscape(value)
		case "query":
			query.Set(name, value)
		case "header":
			if !strings.EqualFold(name, "Authorization") {
				parts = append(parts, "-H "+quote(name+": "+value))
			}
		}
	}
	path, ok := examplePath(op.path, pathValues)
	showCurl = showCurl && ok
	if showCurl && len(query) > 0 {
		path += "?" + query.Encode()
	}
	if typ, media := selectMedia(d.resolveFor(m["requestBody"], b)); media != nil {
		schema, candidate, safe := d.schema(b, media)
		fmt.Fprintf(b, "\nRequest body (%s):\n\n", label(typ))
		d.table(b, schema)
		parts = append(parts, "-H "+quote("Content-Type: "+typ))
		if label(typ) == "JSON" {
			showCurl = showCurl && safe
			if showCurl {
				body := raw(candidate)
				if len(body) > maxExample {
					showCurl = false
				} else {
					parts = append(parts, "-d "+quote(body))
				}
			}
		} else {
			parts = append(parts, "--data-binary @file")
		}
	}
	responses := obj(m["responses"])
	var response any
	for _, code := range keys(responses) {
		if !status(code, '2') {
			continue
		}
		responseSpec := d.resolveFor(responses[code], b)
		typ, media := selectMedia(responseSpec)
		if media == nil {
			fmt.Fprintf(b, "\nResponse (HTTP %s): %s\n", code, line(responseSpec["description"]))
			continue
		}
		schema, candidate, safe := d.schema(b, media)
		fmt.Fprintf(b, "\nResponse (%s, HTTP %s):\n\n", label(typ), code)
		if schema != nil && media["schema"] != nil {
			d.table(b, schema)
		}
		if safe && response == nil && label(typ) == "JSON" {
			response = candidate
		}
	}
	if showCurl {
		parts = append(parts, quote(base+path))
		if curl := strings.Join(parts, " "); len(curl) <= maxExample {
			fmt.Fprintf(b, "\nExample:\n\n```sh\n%s\n```\n", curl)
		}
	}
	if response != nil {
		if sample := raw(response); len(sample) <= maxExample {
			fmt.Fprintf(b, "\n```json\n%s\n```\n", sample)
		}
	}
}

func label(media string) string {
	if media == "application/json" || strings.HasSuffix(media, "+json") {
		return "JSON"
	}
	return media
}
