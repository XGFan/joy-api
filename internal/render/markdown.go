package render

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

func (d Document) intro(b *strings.Builder) {
	info := obj(d["info"])
	fmt.Fprintf(b, "# %s\n\n> %s\n\n%s\n", str(info["title"]), str(info["summary"]), str(info["description"]))
	if m := obj(d["x-mcp"]); m != nil {
		fmt.Fprintf(b, "\nMCP: connect to %s via %s. Authentication: %s.\n", str(m["url"]), str(m["transport"]), str(m["auth"]))
		for _, v := range array(m["tools"]) {
			tool := obj(v)
			fmt.Fprintf(b, "\n- `%s`: %s", str(tool["name"]), str(tool["description"]))
		}
		b.WriteString("\n")
	}
	if d["x-conventions"] == "joy-v1" {
		b.WriteString("\nSend `Authorization: Bearer $API_KEY`. Errors use HTTP status codes and `{\"error\":\"code\",\"message\":\"description\"}`. Lists return `items`, `next_cursor` and `has_more`. Pass `next_cursor` as `cursor` with `limit` (default 20, maximum 100). For HTTP 202, wait `Retry-After` seconds and GET `poll_url` until `status` is `succeeded` or `failed`. On supported POSTs, reuse `Idempotency-Key` with the same body for 24 hours (a different body returns 409). On HTTP 429, wait `Retry-After` seconds before retrying.\n")
	}
}

func (d Document) Short(base string) string {
	var b strings.Builder
	d.intro(&b)
	fmt.Fprintf(&b, "\n## Docs\n\n- [Full API reference](%[1]s/llms-full.txt): every endpoint with parameters, schemas and examples\n- [OpenAPI 3.1](%[1]s/openapi.json)\n- [Interactive docs](%[1]s/docs)\n", base)
	return b.String()
}

func (d Document) Full(base string) string {
	var b strings.Builder
	d.intro(&b)
	first := true
	for op := range d.operations() {
		if first {
			fmt.Fprintf(&b, "\nBase URL: %s\nOpenAPI 3.1 spec: %s/openapi.json\n\n## Endpoints\n", base, base)
			first = false
		}
		d.endpoint(&b, base, op)
	}
	return b.String()
}

func cell(s string) string { return strings.NewReplacer("|", "\\|", "\n", " ", "\r", "").Replace(s) }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func raw(v any) string { b, _ := json.Marshal(v); return string(b) }

func describe(desc string, s object) string {
	if desc == "" {
		desc = str(s["description"])
	}
	vals := []string{}
	for _, v := range array(s["enum"]) {
		vals = append(vals, fmt.Sprintf("`%v`", v))
	}
	if len(vals) > 0 {
		desc += " Allowed values: " + strings.Join(vals, ", ") + "."
	}
	for _, key := range []string{"default", "minimum", "maximum"} {
		if v, ok := s[key]; ok {
			desc += fmt.Sprintf(" %s: `%v`.", key, v)
		}
	}
	return cell(strings.TrimSpace(desc))
}

func (d Document) endpoint(b *strings.Builder, base string, op operation) {
	m := op.data
	fmt.Fprintf(b, "\n### %s %s\n\n", op.method, op.path)
	if m["x-danger"] == "high" {
		b.WriteString("> Warning: This operation may spend real money or permanently delete user data. Confirm before proceeding.\n\n")
	}
	if m["x-cost"] == true {
		b.WriteString("> Cost: This operation incurs charges. Avoid repeated calls in loops.\n\n")
	}
	fmt.Fprintln(b, str(m["summary"]))
	if desc := str(m["description"]); desc != "" {
		fmt.Fprintf(b, "\n%s\n", desc)
	}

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
	path := op.path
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
		schema := d.resolve(p["schema"])
		fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", cell(name), cell(in), yes, describe(str(p["description"]), schema))
		ex := example(p, schema)
		if !required && ex == nil {
			continue
		}
		value := "<" + name + ">"
		if ex != nil {
			value = fmt.Sprint(ex)
		}
		switch in {
		case "path":
			path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(value))
		case "query":
			query.Set(name, value)
		case "header":
			if !strings.EqualFold(name, "Authorization") {
				parts = append(parts, "-H "+quote(name+": "+value))
			}
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	if typ, media := d.media(m["requestBody"]); media != nil {
		schema := d.resolve(media["schema"])
		fmt.Fprintf(b, "\nRequest body (%s):\n\n", label(typ))
		d.table(b, schema)
		parts = append(parts, "-H "+quote("Content-Type: "+typ))
		if label(typ) == "JSON" {
			parts = append(parts, "-d "+quote(raw(d.sample(media, schema, 0))))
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
		typ, media := d.media(responses[code])
		if media == nil {
			fmt.Fprintf(b, "\nResponse (HTTP %s): %s\n", code, str(d.resolve(responses[code])["description"]))
			continue
		}
		schema := d.resolve(media["schema"])
		fmt.Fprintf(b, "\nResponse (%s, HTTP %s):\n\n", label(typ), code)
		if schema != nil {
			d.table(b, schema)
		}
		if response == nil && label(typ) == "JSON" {
			response = d.sample(media, schema, 0)
		}
	}
	parts = append(parts, quote(base+path))
	fmt.Fprintf(b, "\nExample:\n\n```sh\n%s\n```\n", strings.Join(parts, " "))
	if response != nil {
		fmt.Fprintf(b, "\n```json\n%s\n```\n", raw(response))
	}
}

func label(media string) string {
	if media == "application/json" || strings.HasSuffix(media, "+json") {
		return "JSON"
	}
	return media
}
