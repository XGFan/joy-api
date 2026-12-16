// Package render formats and checks OpenAPI 3.1 documents.
package render

import (
	"iter"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type object = map[string]any

type Document map[string]any

func obj(v any) object { m, _ := v.(object); return m }

func str(v any) string { s, _ := v.(string); return strings.TrimSpace(s) }

func array(v any) []any { a, _ := v.([]any); return a }

func keys(m object) []string { return slices.Sorted(maps.Keys(m)) }

var version31 = regexp.MustCompile(`^3\.1\.[0-9]+$`)
var methods = []string{"get", "post", "put", "patch", "delete", "head", "options", "trace"}

func (d Document) validVersion() bool {
	version, _ := d["openapi"].(string)
	return version31.MatchString(version)
}

// Usable checks the minimum needed to replace a cached document. Lint
// reports more detailed quality issues independently.
func (d Document) Usable() bool {
	paths := obj(d["paths"])
	if !d.validVersion() || str(obj(d["info"])["title"]) == "" || paths == nil {
		return false
	}
	if obj(d["x-mcp"]) != nil {
		return true
	}
	for path, v := range paths {
		if !strings.HasPrefix(path, "/") {
			continue
		}
		item := d.resolve(v)
		for _, method := range methods {
			if obj(item[method]) != nil {
				return true
			}
		}
	}
	return false
}

func (d Document) resolve(v any) object { return d.resolveFor(v, nil) }

// Resolve local JSON pointers only. Preserve siblings and stop on cycles.
func (d Document) resolveFor(v any, b *output) object {
	b.visit()
	m := obj(v)
	if m["$ref"] == nil {
		return m
	}
	merged := object{}
	seen := map[string]bool{}
	for m != nil {
		for k, value := range m {
			if _, ok := merged[k]; !ok && k != "$ref" {
				b.visit()
				merged[k] = value
			}
		}
		ref := str(m["$ref"])
		if !strings.HasPrefix(ref, "#/") || seen[ref] {
			break
		}
		seen[ref] = true
		b.visit()
		m = d.pointer(ref)
	}
	return merged
}

func (d Document) pointer(ref string) object {
	if !strings.HasPrefix(ref, "#/") {
		return nil
	}
	var cur any = object(d)
	for part := range strings.SplitSeq(ref[2:], "/") {
		key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		if list, ok := cur.([]any); ok {
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(list) {
				return nil
			}
			cur = list[i]
		} else {
			cur = obj(cur)[key]
		}
	}
	return obj(cur)
}

type operation struct {
	method, path string
	data         object
	parameters   []object
}

func (d Document) operations(b *output) iter.Seq[operation] {
	return func(yield func(operation) bool) {
		paths := obj(d["paths"])
		for _, path := range keys(paths) {
			item := d.resolveFor(paths[path], b)
			for _, method := range methods {
				if _, ok := item[method]; !ok {
					continue
				}
				b.visit()
				op := operation{method: strings.ToUpper(method), path: path, data: obj(item[method])}
				positions := map[[2]string]int{}
				for _, source := range []object{item, op.data} {
					for _, param := range array(source["parameters"]) {
						p := d.resolveFor(param, b)
						id := [2]string{str(p["name"]), str(p["in"])}
						if i, ok := positions[id]; ok {
							op.parameters[i] = p
							continue
						}
						positions[id] = len(op.parameters)
						op.parameters = append(op.parameters, p)
					}
				}
				if !yield(op) {
					return
				}
			}
		}
	}
}

func (d Document) content(v any) object { return obj(d.resolve(v)["content"]) }

func selectMedia(v object) (string, object) {
	content := obj(v["content"])
	if json := obj(content["application/json"]); json != nil {
		return "application/json", json
	}
	for _, name := range keys(content) {
		return name, obj(content[name])
	}
	return "", nil
}

func status(code string, group byte) bool {
	if len(code) != 3 || code[0] != group {
		return false
	}
	if code[1:] == "XX" {
		return true
	}
	_, err := strconv.Atoi(code)
	return err == nil
}
