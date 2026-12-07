// Package openapi builds the OpenAPI 3.1 document from the routes the server actually registers, so
// the document cannot describe a route that is not served or omit one that is. Response and request
// bodies are described by reflection over the Go types the handlers really use.
package openapi

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Field is one multipart form field.
type Field struct {
	Name     string
	Kind     string // string | number | integer | boolean | file | files
	Required bool
	Nullable bool
	Min, Max *float64
	Enum     []string
	Default  any
	Doc      string
}

// Resp is one documented response. Type nil means the error envelope (or the validation error for 422).
type Resp struct {
	Status      int
	Doc         string
	Type        reflect.Type
	ContentType string // non-empty for binary responses such as audio/mpeg
}

// Op is one operation.
type Op struct {
	// Name is the handler's name (the baseline's function name); with the path and method it forms operationId.
	Name         string
	Method, Path string
	Summary      string
	Description  string
	Tags         []string
	Guarded      bool // takes X-API-Key / X-Tenant
	Form         []Field
	FormEncoding string       // defaults to multipart/form-data
	FormName     string       // optional baseline schema component name
	FormClosed   bool         // emit additionalProperties=false
	JSONBody     reflect.Type // optional JSON request body
	BodyOptional bool
	Responses    []Resp
	// Pending marks a route that is registered but whose behaviour is not implemented yet (it answers 503).
	Pending bool
}

type Doc struct {
	Title, Version, Description string
	Ops                         []Op
}

type builder struct {
	schemas map[string]any
	seen    map[reflect.Type]string
}

// EnumValuer lets a named string type publish its allowed values.
type EnumValuer interface{ OpenAPIEnum() []string }

// Namer lets a type choose its component name (the baseline's class name).
type Namer interface{ OpenAPIName() string }

// Raw lets a type publish an exact schema (FastAPI's own validation-error shapes).
type Raw interface{ OpenAPISchema() map[string]any }

// Inline lets a type publish its schema in place, without a component of its own.
type Inline interface{ OpenAPIInline() map[string]any }

// Like lets a type with its own serialiser be described as the plain value it writes.
type Like interface{ OpenAPILike() any }

func typeName(t reflect.Type) string {
	if n, ok := reflect.Zero(t).Interface().(Namer); ok {
		return n.OpenAPIName()
	}
	return t.Name()
}

// T is a shorthand to name a type for Resp/JSONBody.
func T[V any]() reflect.Type { return reflect.TypeOf((*V)(nil)).Elem() }

// ErrorResponse is the error envelope every failure uses.
type ErrorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details" oa:"optional"`
}
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// HTTPValidationError / ValidationError are FastAPI's own 422 body.
type HTTPValidationError struct {
	Detail []ValidationError `json:"detail,omitempty"`
}
type ValidationError struct {
	Loc   []any          `json:"loc"`
	Msg   string         `json:"msg"`
	Type  string         `json:"type"`
	Input any            `json:"input,omitempty"`
	Ctx   map[string]any `json:"ctx,omitempty"`
}

func (ValidationError) OpenAPISchema() map[string]any {
	return map[string]any{"type": "object", "title": "ValidationError", "required": []string{"loc", "msg", "type"}, "properties": map[string]any{
		"loc":   map[string]any{"type": "array", "title": "Location", "items": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "integer"}}}},
		"msg":   map[string]any{"type": "string", "title": "Message"},
		"type":  map[string]any{"type": "string", "title": "Error Type"},
		"input": map[string]any{"title": "Input"},
		"ctx":   map[string]any{"type": "object", "title": "Context"},
	}}
}

// Build renders the document.
func (d Doc) Build() ([]byte, error) {
	b := &builder{schemas: map[string]any{}, seen: map[reflect.Type]string{}}
	paths := map[string]any{}
	ops := append([]Op(nil), d.Ops...)
	sort.SliceStable(ops, func(i, j int) bool {
		if ops[i].Path != ops[j].Path {
			return ops[i].Path < ops[j].Path
		}
		return ops[i].Method < ops[j].Method
	})
	for _, op := range ops {
		item, _ := paths[op.Path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[op.Path] = item
		}
		item[strings.ToLower(op.Method)] = b.operation(op)
	}
	doc := map[string]any{
		"openapi":    "3.1.0",
		"info":       map[string]any{"title": d.Title, "version": d.Version, "description": d.Description},
		"paths":      paths,
		"components": map[string]any{"schemas": b.schemas},
	}
	return json.MarshalIndent(doc, "", "  ")
}

func (b *builder) operation(op Op) map[string]any {
	o := map[string]any{"summary": op.Summary, "operationId": operationID(op)}
	if op.Description != "" {
		o["description"] = op.Description
	}
	if len(op.Tags) > 0 {
		o["tags"] = op.Tags
	}
	if op.Pending {
		o["x-fsa-implementation"] = "pending"
	}
	if op.Guarded {
		o["parameters"] = []any{headerParam("X-Tenant"), headerParam("X-API-Key")}
	}
	switch {
	case len(op.Form) > 0:
		name := op.FormName
		if name == "" {
			name = "Body_" + operationID(op)
		}
		props, req := map[string]any{}, []string{}
		for _, f := range op.Form {
			props[f.Name] = b.formSchema(f)
			if f.Required {
				req = append(req, f.Name)
			}
		}
		sort.Strings(req)
		sch := map[string]any{"type": "object", "properties": props, "title": name}
		if len(req) > 0 {
			sch["required"] = req
		}
		if op.FormClosed {
			sch["additionalProperties"] = false
		}
		b.schemas[name] = sch
		encoding := op.FormEncoding
		if encoding == "" {
			encoding = "multipart/form-data"
		}
		o["requestBody"] = map[string]any{"required": true, "content": map[string]any{encoding: map[string]any{"schema": ref(name)}}}
	case op.JSONBody != nil:
		s := b.schema(op.JSONBody)
		if op.BodyOptional {
			s = map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
		}
		o["requestBody"] = map[string]any{"required": !op.BodyOptional, "content": map[string]any{"application/json": map[string]any{"schema": s}}}
	}
	resp := map[string]any{}
	for _, r := range op.Responses {
		t := r.Type
		if r.ContentType != "" {
			resp[fmt.Sprint(r.Status)] = map[string]any{"description": r.Doc, "content": map[string]any{r.ContentType: map[string]any{}}}
			continue
		}
		if t == nil {
			t = T[ErrorResponse]()
			if r.Status == 422 {
				t = T[HTTPValidationError]()
			}
		}
		resp[fmt.Sprint(r.Status)] = map[string]any{"description": r.Doc, "content": map[string]any{"application/json": map[string]any{"schema": b.schema(t)}}}
	}
	o["responses"] = resp
	return o
}

func operationID(op Op) string {
	seg := strings.NewReplacer("/", "_", "-", "_", "{", "", "}", "").Replace(strings.Trim(op.Path, "/"))
	if op.Name != "" {
		return op.Name + "_" + seg + "_" + strings.ToLower(op.Method)
	}
	return strings.ToLower(op.Method) + "_" + seg
}

func headerParam(name string) map[string]any {
	return map[string]any{"in": "header", "name": name, "required": false,
		"schema": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}, "title": name}}
}

func ref(name string) map[string]any { return map[string]any{"$ref": "#/components/schemas/" + name} }

func (b *builder) formSchema(f Field) map[string]any {
	var s map[string]any
	switch f.Kind {
	case "file":
		s = map[string]any{"type": "string", "contentMediaType": "application/octet-stream"}
	case "files":
		s = map[string]any{"type": "array", "items": map[string]any{"type": "string", "contentMediaType": "application/octet-stream"}}
	default:
		s = map[string]any{"type": f.Kind}
	}
	if f.Min != nil {
		s["minimum"] = *f.Min
	}
	if f.Max != nil {
		s["maximum"] = *f.Max
	}
	if len(f.Enum) > 0 {
		s["enum"] = append([]string(nil), f.Enum...)
	}
	if f.Doc != "" {
		s["description"] = f.Doc
	}
	if f.Default != nil {
		s["default"] = f.Default
	}
	if f.Nullable {
		return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
	}
	return s
}

var errorLike = map[reflect.Type]bool{}

// schema returns the schema (or a $ref to a component) for t.
func (b *builder) schema(t reflect.Type) any {
	if t.Kind() == reflect.Ptr {
		return map[string]any{"anyOf": []any{b.schema(t.Elem()), map[string]any{"type": "null"}}}
	}
	if v, ok := reflect.Zero(t).Interface().(Like); ok {
		return b.schema(reflect.TypeOf(v.OpenAPILike()))
	}
	if v, ok := reflect.Zero(t).Interface().(Inline); ok {
		return v.OpenAPIInline()
	}
	if v, ok := reflect.Zero(t).Interface().(Raw); ok {
		name := typeName(t)
		b.schemas[name] = v.OpenAPISchema()
		return ref(name)
	}
	if v, ok := reflect.Zero(t).Interface().(EnumValuer); ok {
		name := typeName(t)
		b.schemas[name] = map[string]any{"type": "string", "enum": v.OpenAPIEnum(), "title": name}
		return ref(name)
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": b.schema(t.Elem())}
	case reflect.Map:
		if t.Elem().Kind() == reflect.Interface {
			return map[string]any{"type": "object", "additionalProperties": true}
		}
		return map[string]any{"type": "object", "additionalProperties": b.schema(t.Elem())}
	case reflect.Interface:
		return map[string]any{}
	case reflect.Struct:
		name := typeName(t)
		if prev, ok := b.seen[t]; ok {
			return ref(prev)
		}
		b.seen[t] = name
		b.schemas[name] = map[string]any{} // placeholder for recursion
		props, required := map[string]any{}, []string{}
		b.fields(t, props, &required)
		sort.Strings(required)
		sch := map[string]any{"type": "object", "properties": props, "title": name}
		if len(required) > 0 {
			sch["required"] = required
		}
		b.schemas[name] = sch
		return ref(name)
	}
	return map[string]any{}
}

func (b *builder) fields(t reflect.Type, props map[string]any, required *[]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" || !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct { // embedded: fields are promoted, as encoding/json does
			b.fields(f.Type, props, required)
			continue
		}
		if name == "" {
			name = f.Name
		}
		sch := b.schema(f.Type)
		optional := strings.Contains(opts, "omitempty") || f.Type.Kind() == reflect.Ptr
		if oa := f.Tag.Get("oa"); oa != "" {
			sch, optional = applyTag(sch, oa, optional)
		}
		props[name] = sch
		if !optional {
			*required = append(*required, name)
		}
	}
}

// applyTag reads `oa:"optional,default=false,min=1,max=6,enum=a|b"`.
func applyTag(sch any, tag string, optional bool) (any, bool) {
	for _, part := range strings.Split(tag, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		target := sch
		if m, ok := sch.(map[string]any); ok {
			if any0, ok := m["anyOf"].([]any); ok && len(any0) > 0 { // nullable: constrain the non-null branch
				if first, ok := any0[0].(map[string]any); ok {
					target = first
				}
			}
		}
		tm, _ := target.(map[string]any)
		switch k {
		case "optional":
			optional = true
		case "required":
			optional = false
		case "default":
			var dv any
			if json.Unmarshal([]byte(v), &dv) == nil && tm != nil {
				tm["default"] = dv
			}
			optional = true
		case "min", "max":
			var n float64
			fmt.Sscan(v, &n)
			if tm != nil {
				tm[map[string]string{"min": "minimum", "max": "maximum"}[k]] = n
			}
		case "enum":
			if tm != nil {
				var vals []any
				for _, e := range strings.Split(v, "|") {
					vals = append(vals, e)
				}
				tm["enum"] = vals
			}
		case "nullable":
			sch = map[string]any{"anyOf": []any{sch, map[string]any{"type": "null"}}}
		}
	}
	return sch, optional
}
