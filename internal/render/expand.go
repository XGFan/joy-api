package render

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxOutput = 2 << 20
	maxNodes  = 10000
	truncated = "\n\n[truncated]\n"
)

// Stop every traversal as soon as the document exhausts either budget.
type limitReached struct{}
type output struct {
	b                    strings.Builder
	nodes, expandedBytes int
}

// Lint and lookup share the resolver without a Markdown output.
func (o *output) visit() {
	if o == nil {
		return
	}
	o.nodes++
	if o.nodes > maxNodes {
		panic(limitReached{})
	}
}

func (o *output) Write(p []byte) (int, error) {
	if len(p) > maxOutput-len(truncated)-o.b.Len() {
		panic(limitReached{})
	}
	return o.b.Write(p)
}
func (o *output) WriteString(s string) (int, error) {
	if len(s) > maxOutput-len(truncated)-o.b.Len() {
		panic(limitReached{})
	}
	return o.b.WriteString(s)
}

func bounded(render func(*output)) (result string) {
	o := new(output)
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(limitReached); !ok {
				panic(p)
			}
			o.b.WriteString(truncated)
		}
		result = o.b.String()
	}()
	render(o)
	return
}

type expansion struct {
	doc              Document
	out              *output
	stack            map[string]bool
	unsafe, combined bool
}

func (d Document) schema(o *output, media object) (object, any, bool) {
	e := expansion{doc: d, out: o, stack: map[string]bool{}}
	s := e.expand(obj(media["schema"]), 0)
	if e.unsafe {
		return s, nil, false
	}
	// Validate the exact candidate used by the Markdown renderer, including
	// synthesized values for path parameters with no explicit example.
	var candidate any
	if media["in"] == nil || media["in"] == "path" || e.combined && media["required"] == true {
		candidate = d.sample(media, s, 0)
	} else {
		candidate = example(media, s)
	}
	safe := fitsExample(candidate) && (!e.combined || reliable(s, candidate))
	if media["in"] == "path" && candidate == nil {
		safe = false
	}
	return s, candidate, safe
}

// Build a finite tree once for the field table, types and example generator.
// Charge repeated metadata too, before examples can duplicate large values.
func (e *expansion) expand(s object, depth int) object {
	e.out.visit()
	if depth > 64 {
		panic(limitReached{})
	}
	if s == nil {
		e.unsafe = true
		return object{}
	}
	result := object{}
	if ref := str(s["$ref"]); ref != "" {
		if e.stack[ref] {
			e.unsafe = true
			return object{"description": "Recursive reference (truncated)."}
		}
		e.stack[ref] = true
		defer delete(e.stack, ref)
		target := e.doc.pointer(ref)
		if target == nil {
			e.unsafe = true
		} else {
			result = e.expand(target, depth+1)
		}
	}
	local := object{}
	for _, k := range keys(s) {
		v := s[k]
		switch k {
		case "$ref", "allOf":
			continue
		case "properties":
			props := object{}
			for _, name := range keys(obj(v)) {
				e.charge(len(name))
				props[name] = e.expand(obj(obj(v)[name]), depth+1)
			}
			local[k] = props
		case "required":
			names := requiredNames{}
			for _, name := range array(v) {
				key := str(name)
				e.charge(len(key) + 1)
				names[key] = true
			}
			local[k] = names
		case "items":
			local[k] = e.expand(obj(v), depth+1)
		case "oneOf", "anyOf":
			var a []any
			for _, item := range array(v) {
				a = append(a, e.expand(obj(item), depth+1))
			}
			local[k] = a
		default:
			if (k == "example" || k == "examples") && !fitsExample(v) {
				e.unsafe = true
				continue
			}
			data, _ := json.Marshal(v)
			e.charge(len(k) + len(data))
			local[k] = v
		}
	}
	e.merge(result, local)
	for _, branch := range array(s["allOf"]) {
		e.combined = true
		if obj(branch) == nil {
			e.unsafe = true
			continue
		}
		e.merge(result, e.expand(obj(branch), depth+1))
	}
	return result
}

func (e *expansion) charge(n int) {
	e.out.expandedBytes += n
	if e.out.expandedBytes > maxOutput {
		panic(limitReached{})
	}
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

type requiredNames map[string]bool

func schemaDescription(v any) string {
	if b, ok := v.(*strings.Builder); ok {
		return b.String()
	}
	return str(v)
}

func appendDescription(dst object, text string) {
	if text == "" {
		return
	}
	b, ok := dst["description"].(*strings.Builder)
	if !ok {
		b = new(strings.Builder)
		b.WriteString(str(dst["description"]))
		dst["description"] = b
	}
	if b.Len() != 0 {
		b.WriteByte(' ')
	}
	b.WriteString(text)
}

// Intersect object fields and scalar constraints. Keep incompatible
// constraints visible but do not synthesize a value for that schema.
func (e *expansion) merge(dst, src object) {
	for _, k := range keys(src) {
		v := src[k]
		old, exists := dst[k]
		if !exists {
			dst[k] = v
			continue
		}
		switch k {
		case "properties":
			for name, child := range obj(v) {
				if prior := obj(obj(old)[name]); prior != nil {
					e.merge(prior, obj(child))
				} else {
					obj(old)[name] = child
				}
			}
		case "items":
			e.merge(obj(old), obj(v))
		case "required":
			maps.Copy(old.(requiredNames), v.(requiredNames))
		case "description":
			if text := schemaDescription(v); text != schemaDescription(old) {
				appendDescription(dst, text)
			}
		case "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "exclusiveMinimum", "exclusiveMaximum":
			a, ok := number(old)
			b, valid := number(v)
			if !ok || !valid {
				e.unsafe = true
				continue
			}
			lower := strings.HasPrefix(k, "min") || k == "exclusiveMinimum"
			if (lower && b > a) || (!lower && b < a) {
				dst[k] = v
			}
		case "enum":
			allowed := map[string]bool{}
			for _, x := range array(v) {
				allowed[raw(x)] = true
			}
			var both []any
			for _, x := range array(old) {
				if allowed[raw(x)] {
					both = append(both, x)
				}
			}
			if len(both) == 0 {
				e.unsafe = true
				appendDescription(dst, "No common allowed value.")
			}
			dst[k] = both
		default:
			if !reflect.DeepEqual(old, v) {
				e.unsafe = true
				switch v.(type) {
				case string, bool, float64, int, int64:
					appendDescription(dst, fmt.Sprintf("Also requires %s: %v.", k, v))
				default:
					appendDescription(dst, fmt.Sprintf("Also requires another %s; see the OpenAPI document.", k))
				}
			}
		}
	}
	for _, pair := range [][2]string{{"minimum", "maximum"}, {"minLength", "maxLength"}, {"minItems", "maxItems"}} {
		a, ok := number(dst[pair[0]])
		b, valid := number(dst[pair[1]])
		if ok && valid && a > b {
			e.unsafe = true
		}
	}
}

// Only show a synthesized allOf example if its constraints can be checked.
func reliable(s object, v any) bool {
	for k := range s {
		switch k {
		case "title", "description", "type", "required", "properties", "items", "enum", "const", "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "example", "examples", "default", "readOnly", "writeOnly", "deprecated":
		default:
			return false
		}
	}
	if c, ok := s["const"]; ok && !reflect.DeepEqual(c, v) {
		return false
	}
	if vals := array(s["enum"]); vals != nil && !slices.ContainsFunc(vals, func(x any) bool { return reflect.DeepEqual(x, v) }) {
		return false
	}
	within := func(n float64, lo, hi string) bool {
		a, lower := number(s[lo])
		b, upper := number(s[hi])
		return (!lower || n >= a) && (!upper || n <= b)
	}
	typ := str(s["type"])
	if array(s["type"]) != nil {
		return false
	}
	switch x := v.(type) {
	case object:
		if typ != "" && typ != "object" {
			return false
		}
		required, _ := s["required"].(requiredNames)
		for name := range required {
			if _, ok := x[name]; !ok {
				return false
			}
		}
		for name, val := range x {
			if !reliable(obj(obj(s["properties"])[name]), val) {
				return false
			}
		}
		return true
	case []any:
		if typ != "" && typ != "array" || !within(float64(len(x)), "minItems", "maxItems") {
			return false
		}
		for _, item := range x {
			if !reliable(obj(s["items"]), item) {
				return false
			}
		}
		return true
	case string:
		return (typ == "" || typ == "string") && within(float64(utf8.RuneCountInString(x)), "minLength", "maxLength")
	case bool:
		return typ == "" || typ == "boolean"
	case nil:
		return typ == "null"
	default:
		n, ok := number(v)
		return ok && (typ == "" || typ == "number" || typ == "integer" && math.Trunc(n) == n) && within(n, "minimum", "maximum")
	}
}
