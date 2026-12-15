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
	if depth > 4 {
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
		return d.kind(d.resolve(s["items"]), depth+1) + "[]"
	}
	if t != "" {
		return t
	}
	if s["properties"] != nil {
		return "object"
	}
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		var variants []string
		for _, v := range array(s[key]) {
			variants = append(variants, d.kind(d.resolve(v), depth+1))
		}
		if len(variants) > 0 {
			return strings.Join(variants, " or ")
		}
	}
	return "any"
}

func (d Document) table(b *strings.Builder, s object) {
	b.WriteString("| Field | Type | Description |\n|---|---|---|\n")
	if !d.fields(b, s, "", 0) {
		fmt.Fprintf(b, "| `$` | %s | %s |\n", cell(d.kind(s, 0)), describe("", s))
	}
}

func (d Document) fields(b *strings.Builder, s object, prefix string, depth int) bool {
	if depth > 2 {
		return false
	}
	if depth == 0 && s["items"] != nil {
		s = d.resolve(s["items"])
		prefix = "[]."
	}
	props := obj(s["properties"])
	for _, key := range keys(props) {
		field := d.resolve(props[key])
		name := prefix + key
		desc := describe("", field)
		if slices.Contains(array(s["required"]), any(key)) {
			desc = strings.TrimSpace("Required. " + desc)
		}
		fmt.Fprintf(b, "| `%s` | %s | %s |\n", cell(name), cell(d.kind(field, 0)), desc)
		if field["items"] != nil {
			field = d.resolve(field["items"])
			name += "[]"
		}
		d.fields(b, field, name+".", depth+1)
	}
	return len(props) > 0
}

func (d Document) sample(media, s object, depth int) any {
	if depth > 3 {
		return nil
	}
	if v := example(media, s); v != nil {
		return v
	}
	for _, key := range []string{"oneOf", "anyOf", "allOf"} {
		for _, v := range array(s[key]) {
			if child := d.resolve(v); child["type"] != "null" {
				return d.sample(nil, child, depth+1)
			}
		}
	}
	if slices.Contains(array(s["type"]), any("null")) {
		return nil
	}
	if s["items"] != nil {
		return []any{d.sample(nil, d.resolve(s["items"]), depth+1)}
	}
	if props := obj(s["properties"]); props != nil || s["type"] == "object" {
		result := object{}
		for _, key := range keys(props) {
			result[key] = d.sample(nil, d.resolve(props[key]), depth+1)
		}
		return result
	}
	t := d.kind(s, 0)
	switch strings.Split(t, " or ")[0] {
	case "integer", "number":
		if min, ok := s["minimum"]; ok {
			return min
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
