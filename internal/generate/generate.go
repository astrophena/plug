// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package generate emits Go, TypeScript, and JSON from Plug schemas.
// Inputs must come from [go.astrophena.name/plug/internal/schema.RuntimeSchema].
// Generation is deterministic and does not modify its input.
package generate

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/doc"
	"go.astrophena.name/plug/internal/names"
)

type schemaIndex struct {
	schema            plug.Schema
	types             map[string]plug.Type
	mapKeyParams      map[string]map[string]bool
	groupNames        []string
	constructors      []constructor
	errorConstructors []constructor
	methods           []plug.Method
	newtypes          []plug.Type
	httpMethods       []httpMethod
	hasHTTP           bool
}

type constructor struct {
	plug.Constructor
	result string
}

func newSchemaIndex(s plug.Schema, httpOnly bool) schemaIndex {
	idx := schemaIndex{
		schema: s,
		types:  make(map[string]plug.Type, len(s.Types)),
	}
	for _, typ := range s.Types {
		idx.types[typ.Name] = typ
		if typ.Kind == plug.TypeNewtype {
			idx.newtypes = append(idx.newtypes, typ)
			continue
		}
		idx.groupNames = append(idx.groupNames, typ.Name)
		for _, c := range typ.Constructors {
			idx.constructors = append(idx.constructors, constructor{
				Constructor: c,
				result:      typ.Name,
			})
		}
	}
	slices.SortFunc(idx.constructors, func(a, b constructor) int {
		return strings.Compare(a.Name, b.Name)
	})

	for _, c := range idx.constructors {
		if idx.types[c.result].Error {
			idx.errorConstructors = append(idx.errorConstructors, c)
		}
	}
	for _, method := range s.Methods {
		if len(method.HTTP) > 0 {
			idx.hasHTTP = true
			if httpOnly {
				idx.methods = append(idx.methods, method)
				idx.httpMethods = append(idx.httpMethods, analyzeHTTPMethod(method))
			}
		}
	}
	if !httpOnly {
		idx.methods = s.Methods
	}
	idx.mapKeyParams = computeMapKeyParams(idx.types)
	return idx
}

func computeMapKeyParams(types map[string]plug.Type) map[string]map[string]bool {
	needs := make(map[string]map[string]bool)
	for name, typ := range types {
		if len(typ.TypeParams) > 0 {
			needs[name] = make(map[string]bool)
		}
	}
	if len(needs) == 0 {
		return nil
	}

	var mark func(owner string, expr plug.TypeExpr) bool
	mark = func(owner string, expr plug.TypeExpr) bool {
		changed := false
		switch expr.Kind {
		case plug.TypeExprList:
			if expr.Element != nil {
				return mark(owner, *expr.Element)
			}
		case plug.TypeExprMap:
			if expr.Key != nil && expr.Key.Kind == plug.TypeExprTypeParam {
				if !needs[owner][expr.Key.Name] {
					needs[owner][expr.Key.Name] = true
					changed = true
				}
			}
			if expr.Value != nil && mark(owner, *expr.Value) {
				changed = true
			}
		case plug.TypeExprNamed:
			target := types[expr.Name]
			for i, arg := range expr.TypeArgs {
				if i < len(target.TypeParams) && needs[expr.Name][target.TypeParams[i]] && arg.Kind == plug.TypeExprTypeParam {
					if !needs[owner][arg.Name] {
						needs[owner][arg.Name] = true
						changed = true
					}
				}
				if mark(owner, arg) {
					changed = true
				}
			}
		}
		return changed
	}

	for {
		changed := false
		for name := range needs {
			for _, c := range types[name].Constructors {
				for _, f := range c.Fields {
					if mark(name, f.Type) {
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	return needs
}

func (idx *schemaIndex) isGeneric(name string) bool {
	return len(idx.types[name].TypeParams) > 0
}

func (idx *schemaIndex) hasGenericTypes() bool {
	return slices.ContainsFunc(idx.groupNames, idx.isGeneric)
}

func (idx *schemaIndex) hasNonGenericSums() bool {
	return slices.ContainsFunc(idx.groupNames, func(name string) bool {
		return idx.isSum(name) && !idx.isGeneric(name)
	})
}

func (idx *schemaIndex) usesTime() bool {
	var check func(plug.TypeExpr) bool
	check = func(expr plug.TypeExpr) bool {
		switch expr.Kind {
		case plug.TypeExprPrimitive:
			return expr.Name == "time"
		case plug.TypeExprList:
			return expr.Element != nil && check(*expr.Element)
		case plug.TypeExprMap:
			return (expr.Key != nil && check(*expr.Key)) || (expr.Value != nil && check(*expr.Value))
		case plug.TypeExprNamed:
			return slices.ContainsFunc(expr.TypeArgs, check)
		}
		return false
	}
	for _, c := range idx.constructors {
		for _, f := range c.Fields {
			if check(f.Type) {
				return true
			}
		}
	}
	for _, m := range idx.methods {
		for _, f := range m.Fields {
			if check(f.Type) {
				return true
			}
		}
		if check(m.Response) {
			return true
		}
	}
	return false
}

func (idx *schemaIndex) isSum(name string) bool {
	return idx.types[name].Kind == plug.TypeSum
}

func (idx *schemaIndex) underlyingPrimitive(typeName string) string {
	if typ := idx.types[typeName]; typ.Kind == plug.TypeNewtype {
		return typ.Underlying
	}
	return typeName
}

func (idx *schemaIndex) constructorGoName(c constructor) string {
	if idx.isSum(c.result) {
		return names.Go(c.Name)
	}
	return names.Go(c.result)
}

type pathField struct {
	field    plug.Field
	wildcard bool
}

type httpMethod struct {
	method      plug.Method
	binding     plug.HTTPBinding
	pathFields  []pathField
	queryFields []plug.Field
	bodyFields  []plug.Field
}

func analyzeHTTPMethod(m plug.Method) httpMethod {
	var (
		binding   = m.HTTP[0]
		params    = extractPathParams(binding.Path)
		pathNames = make(map[string]bool, len(params))
		fields    = make(map[string]plug.Field, len(m.Fields))
		result    = httpMethod{
			method:  m,
			binding: binding,
		}
	)
	for _, field := range m.Fields {
		fields[field.Name] = field
	}

	for _, param := range params {
		pathNames[param.name] = true
		result.pathFields = append(result.pathFields, pathField{
			field:    fields[param.name],
			wildcard: param.wildcard,
		})
	}

	for _, field := range m.Fields {
		if pathNames[field.Name] {
			continue
		}
		if binding.Verb == "GET" || binding.Verb == "DELETE" {
			result.queryFields = append(result.queryFields, field)
		} else {
			result.bodyFields = append(result.bodyFields, field)
		}
	}
	return result
}

type pathParam struct {
	name     string
	wildcard bool
}

func extractPathParams(path string) []pathParam {
	var params []pathParam
	for {
		_, rest, found := strings.Cut(path, "{")
		if !found {
			return params
		}
		raw, rest, _ := strings.Cut(rest, "}")
		name, wildcard := strings.CutSuffix(raw, "...")
		params = append(params, pathParam{name: name, wildcard: wildcard})
		path = rest
	}
}

func isRaw(ref plug.TypeExpr) bool {
	return ref.Kind == plug.TypeExprPrimitive && ref.Name == "raw" && !ref.Optional && ref.Element == nil
}

func isVoid(ref plug.TypeExpr) bool {
	return ref.Kind == plug.TypeExprPrimitive && ref.Name == "void" && !ref.Optional && ref.Element == nil
}

type codeWriter struct {
	buf    bytes.Buffer
	indent string
	docs   *doc.Parser
}

func (w *codeWriter) line(format string, values ...any) {
	fmt.Fprintf(&w.buf, format+"\n", values...)
}

func (w *codeWriter) doc(name, sourceName, fallback, documentation string) {
	w.comments("", formatDocLines(name, sourceName, fallback, w.docs.Comment(documentation)))
}

func (w *codeWriter) docIndented(name, sourceName, fallback, documentation string) {
	w.comments(w.indent, formatDocLines(name, sourceName, fallback, w.docs.Comment(documentation)))
}

func (w *codeWriter) comments(indent string, lines []string) {
	// JavaScript also treats Unicode line separators as comment terminators.
	split := strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n")
	for _, line := range lines {
		for line := range strings.SplitSeq(split.Replace(line), "\n") {
			if line == "" {
				w.line("%s//", indent)
			} else if strings.HasPrefix(line, "\t") {
				w.line("%s//%s", indent, line)
			} else {
				w.line("%s// %s", indent, line)
			}
		}
	}
}

func formatDocLines(name, sourceName, fallback, doc string) []string {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return []string{name + " " + fallback}
	}

	lines := strings.Split(doc, "\n")
	if strings.HasPrefix(lines[0], sourceName+" ") {
		lines[0] = name + lines[0][len(sourceName):]
		return lines
	}
	if strings.HasPrefix(lines[0], name+" ") {
		return lines
	}
	return append([]string{name + " " + fallback, ""}, lines...)
}
