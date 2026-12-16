package render

import (
	"fmt"
	"slices"
	"strings"
)

func example(media, schema object) any {
	for _, m := range []object{media, schema} {
		if v, ok := m["example"]; ok {
			return v
		}
		if a := array(m["examples"]); len(a) > 0 {
			return a[0]
		}
		for _, k := range keys(obj(m["examples"])) {
			if v, ok := obj(obj(m["examples"])[k])["value"]; ok {
				return v
			}
		}
	}
	if v, ok := schema["default"]; ok {
		return v
	}
	if a := array(schema["enum"]); len(a) > 0 {
		return a[0]
	}
	return schema["const"]
}

func (d Document) kind(s object, depth int) string {
	if depth > 64 {
		return "any"
	}
	t := str(s["type"])
	if types := array(s["type"]); len(types) > 0 {
		var names []string
		for _, name := range types {
			names = append(names, str(name))
		}
		return strings.Join(names, " or ")
	}
	if t == "array" {
		return d.kind(obj(s["items"]), depth+1) + "[]"
	}
	if t != "" {
		return t
	}
	if s["properties"] != nil {
		return "object"
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		var variants []string
		for _, v := range array(s[key]) {
			variants = append(variants, d.kind(obj(v), depth+1))
		}
		if len(variants) > 0 {
			return strings.Join(variants, " or ")
		}
	}
	return "any"
}

func (d Document) table(b *output, s object) {
	b.WriteString("| Field | Type | Description |\n|---|---|---|\n")
	if desc := describe("", s); desc != "" && len(obj(s["properties"])) > 0 {
		fmt.Fprintf(b, "| `$` | %s | %s |\n", cell(d.kind(s, 0)), desc)
	}
	if !d.fields(b, s, "", 0) {
		fmt.Fprintf(b, "| `$` | %s | %s |\n", cell(d.kind(s, 0)), describe("", s))
	}
}

func (d Document) fields(b *output, s object, prefix string, depth int) bool {
	if depth > 64 {
		return false
	}
	if depth == 0 && s["items"] != nil {
		s = obj(s["items"])
		prefix = "[]."
	}
	props := obj(s["properties"])
	required, _ := s["required"].(requiredNames)
	for _, key := range keys(props) {
		field := obj(props[key])
		name := prefix + key
		desc := describe("", field)
		if required[key] {
			desc = strings.TrimSpace("Required. " + desc)
		}
		fmt.Fprintf(b, "| `%s` | %s | %s |\n", cell(strings.ReplaceAll(name, "`", "&#96;")), cell(d.kind(field, 0)), desc)
		if field["items"] != nil {
			field = obj(field["items"])
			name += "[]"
		}
		d.fields(b, field, name+".", depth+1)
	}
	return len(props) > 0
}

func (d Document) sample(media, s object, depth int) any {
	if depth > 64 {
		return nil
	}
	if v := example(media, s); v != nil {
		return v
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		for _, v := range array(s[key]) {
			if child := obj(v); child["type"] != "null" {
				return d.sample(nil, child, depth+1)
			}
		}
	}
	if slices.Contains(array(s["type"]), any("null")) {
		return nil
	}
	if s["items"] != nil {
		return []any{d.sample(nil, obj(s["items"]), depth+1)}
	}
	if props := obj(s["properties"]); props != nil || s["type"] == "object" {
		result := object{}
		for _, key := range keys(props) {
			result[key] = d.sample(nil, obj(props[key]), depth+1)
		}
		return result
	}
	t := d.kind(s, 0)
	switch strings.Split(t, " or ")[0] {
	case "integer", "number":
		if min, ok := s["minimum"]; ok {
			return min
		}
		if max, ok := number(s["maximum"]); ok && max < 0 {
			return max
		}
		return 0
	case "boolean":
		return false
	case "null":
		return nil
	default:
		return "string"
	}
}
