// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/names"
)

// validate checks declarations and assigns wire IDs after resolving imports.
func validate(s *Schema) error {
	if !validIdentifier(s.packageName) {
		return diagnostic(s.position, "invalid package name %q", s.packageName)
	}

	permissions, err := validatePermissions(s)
	if err != nil {
		return err
	}

	goNames := make(map[string]Position)
	for _, name := range []string{"Schema", "Client", "Handlers", "NewClient", "RegisterHandlers"} {
		goNames[name] = s.position
	}
	hasHTTP := slices.ContainsFunc(s.methods, func(m method) bool { return len(m.http) > 0 })
	if hasHTTP {
		goNames["HTTPRoutes"] = s.position
	}

	var types typeTable
	if err := types.validateTypes(s, goNames, hasHTTP); err != nil {
		return err
	}
	if err := types.validateMethods(s, permissions, goNames); err != nil {
		return err
	}
	if err := validateCategories(s); err != nil {
		return err
	}
	if err := validateErrors(s); err != nil {
		return err
	}
	if err := rejectRecursiveTypes(types.groups); err != nil {
		return err
	}
	if err := types.validateMapKeyConstraints(s); err != nil {
		return err
	}
	return assignIDs(s)
}

func validatePermissions(s *Schema) (map[string]Position, error) {
	permissions := make(map[string]Position, len(s.permissions))
	for _, p := range s.permissions {
		if err := checkQualifiedName(p.name, p.position, "permission"); err != nil {
			return nil, err
		}
		if err := addUnique(permissions, p.name, p.position, "permission"); err != nil {
			return nil, err
		}
	}
	return permissions, nil
}

type typeTable struct {
	names    map[string]Position
	newtypes map[string]newtype
	groups   map[string][]constructor
	params   map[string][]string
}

func (t *typeTable) validateTypes(s *Schema, goNames map[string]Position, hasHTTP bool) error {
	t.names = make(map[string]Position)
	t.newtypes = make(map[string]newtype, len(s.newtypes))
	t.groups = make(map[string][]constructor)
	t.params = make(map[string][]string)
	constructors := make(map[string]Position, len(s.constructors))

	for _, value := range s.newtypes {
		if err := checkName(value.name, value.position, "type"); err != nil {
			return err
		}
		if isPrimitive(value.name) {
			return diagnostic(value.position, "newtype name %q is reserved for a primitive", value.name)
		}
		if !isNewtypeBase(value.base) {
			return diagnostic(value.position, "newtype %q must use a scalar primitive, not %q", value.name, value.base)
		}
		if err := addUnique(t.names, value.name, value.position, "type"); err != nil {
			return err
		}
		if err := addUnique(goNames, names.Go(value.name), value.position, "generated Go declaration"); err != nil {
			return err
		}
		t.newtypes[value.name] = value
	}

	for _, c := range s.constructors {
		if err := checkName(c.name, c.position, "constructor"); err != nil {
			return err
		}
		if err := checkName(c.result, c.position, "result type"); err != nil {
			return err
		}
		if isPrimitive(c.result) {
			return diagnostic(c.position, "constructor result %q is a primitive", c.result)
		}
		if err := validateTypeParams(c.typeParams, c.position); err != nil {
			return err
		}
		if err := addUnique(constructors, c.name, c.position, "constructor"); err != nil {
			return err
		}
		if err := addUnique(goNames, "constructorID"+names.Go(c.name), c.position, "generated Go declaration"); err != nil {
			return err
		}
		if err := validateFields(c.fields); err != nil {
			return err
		}
		if existing, ok := t.groups[c.result]; ok {
			if !slices.Equal(existing[0].typeParams, c.typeParams) {
				return diagnostic(
					c.position,
					"constructor %q declares type parameters %s for %s; expected %s",
					c.name,
					formatTypeParams(c.typeParams, ", "),
					c.result,
					formatTypeParams(existing[0].typeParams, ", "),
				)
			}
		} else if len(c.typeParams) > 0 {
			t.params[c.result] = c.typeParams
		}
		t.groups[c.result] = append(t.groups[c.result], c)
	}

	for _, result := range slices.Sorted(maps.Keys(t.groups)) {
		group := t.groups[result]
		pos := group[0].position
		if err := addUnique(t.names, result, pos, "type"); err != nil {
			return err
		}
		if err := addUnique(goNames, names.Go(result), pos, "generated Go declaration"); err != nil {
			return err
		}
		if len(group) > 1 {
			if err := addUnique(goNames, "Unknown"+names.Go(result), pos, "generated Go declaration"); err != nil {
				return err
			}
			for _, c := range group {
				if err := addUnique(goNames, names.Go(c.name), c.position, "generated Go declaration"); err != nil {
					return err
				}
				for _, f := range c.fields {
					if hasHTTP && names.Go(f.name) == "MarshalJSON" {
						return diagnostic(f.position, "sum constructor field %q conflicts with the generated MarshalJSON method", f.name)
					}
				}
			}
		}
	}

	genericNames := slices.Sorted(maps.Keys(t.params))
	used := make(map[string]map[string]bool, len(genericNames))
	for _, result := range genericNames {
		pos := t.groups[result][0].position
		used[result] = make(map[string]bool, len(t.params[result]))
		for _, param := range t.params[result] {
			if prev, ok := t.names[param]; ok {
				return diagnostic(pos, "type parameter %q of %s shadows type declared at %s", param, result, prev)
			}
			used[result][param] = false
		}
	}

	declaredTypeNames := make(map[string]Position, len(s.types))
	for _, dt := range s.types {
		if err := checkName(dt.name, dt.position, "type"); err != nil {
			return err
		}
		if isPrimitive(dt.name) {
			return diagnostic(dt.position, "type name %q is reserved for a primitive", dt.name)
		}
		if nt, ok := t.newtypes[dt.name]; ok {
			return diagnostic(dt.position, "type declaration %q conflicts with scalar newtype declared at %s", dt.name, nt.position)
		}
		if _, ok := t.groups[dt.name]; !ok {
			return diagnostic(dt.position, "type declaration %q is not constructed by any constructor", dt.name)
		}
		if !slices.Equal(dt.typeParams, t.params[dt.name]) {
			return diagnostic(
				dt.position,
				"type declaration %q declares type parameters %s; constructors declare %s",
				dt.name,
				formatTypeParams(dt.typeParams, ", "),
				formatTypeParams(t.params[dt.name], ", "),
			)
		}
		if err := addUnique(declaredTypeNames, dt.name, dt.position, "type declaration"); err != nil {
			return err
		}
	}

	for _, c := range s.constructors {
		for i := range c.fields {
			f := &c.fields[i]
			if err := t.validateTypeRef(&f.typ, f.position, used[c.result], false); err != nil {
				return err
			}
		}
	}

	for _, result := range genericNames {
		for _, param := range t.params[result] {
			if !used[result][param] {
				return diagnostic(t.groups[result][0].position, "type parameter %q of %s is unused", param, result)
			}
		}
	}

	return nil
}

func validateTypeParams(params []string, pos Position) error {
	if len(params) == 0 {
		return nil
	}
	var (
		seen   = make(map[string]Position, len(params))
		goSeen = make(map[string]Position, len(params))
	)
	for _, p := range params {
		if err := checkName(p, pos, "type parameter"); err != nil {
			return err
		}
		if isPrimitive(p) {
			return diagnostic(pos, "type parameter %q is reserved for a primitive", p)
		}
		if err := addUnique(seen, p, pos, "type parameter"); err != nil {
			return err
		}
		if err := addUnique(goSeen, names.Go(p), pos, "generated Go type parameter"); err != nil {
			return err
		}
	}
	return nil
}

func (t *typeTable) validateMethods(s *Schema, permissions, goNames map[string]Position) error {
	var (
		methods      = make(map[string]Position, len(s.methods))
		handlers     = make(map[string]Position, len(s.methods))
		httpPatterns = make(map[string]Position)
		mux          http.ServeMux
	)

	for _, m := range s.methods {
		if err := checkQualifiedName(m.name, m.position, "method"); err != nil {
			return err
		}
		goName := names.GoMethod(m.name)
		if goName == "Close" && !isRaw(m.response) {
			return diagnostic(m.position, "method %q conflicts with generated Client.Close", m.name)
		}
		if err := addUnique(methods, m.name, m.position, "method"); err != nil {
			return err
		}
		if err := addUnique(handlers, goName, m.position, "generated Go declaration"); err != nil {
			return err
		}
		if isRaw(m.response) {
			if err := addUnique(goNames, "Open"+goName, m.position, "generated Go declaration"); err != nil {
				return err
			}
		}
		if len(m.fields) > 0 {
			if err := addUnique(goNames, goName+"Request", m.position, "generated Go declaration"); err != nil {
				return err
			}
		}
		if err := addUnique(goNames, "methodID"+goName, m.position, "generated Go declaration"); err != nil {
			return err
		}
		if err := addUnique(goNames, "method"+goName, m.position, "generated Go declaration"); err != nil {
			return err
		}
		if err := validateFields(m.fields); err != nil {
			return err
		}
		for _, f := range m.fields {
			if err := t.validateTypeRef(&f.typ, f.position, nil, false); err != nil {
				return err
			}
		}
		if err := t.validateTypeRef(&m.response, m.position, nil, true); err != nil {
			return err
		}
		if m.permission != "" {
			if _, ok := permissions[m.permission]; !ok {
				return diagnostic(m.position, "method %q requires undeclared permission %q", m.name, m.permission)
			}
		}
		if m.errorType != nil {
			if m.errorType.Optional || len(m.errorType.TypeArgs) != 0 || m.errorType.Name == "" {
				return diagnostic(m.position, "method error must be a named constructor type")
			}
			if _, ok := t.groups[m.errorType.Name]; !ok {
				return diagnostic(m.position, "method error %q is not a constructor type", m.errorType.Name)
			}
			if len(t.params[m.errorType.Name]) > 0 {
				return diagnostic(m.position, "method error %q cannot have type parameters", m.errorType.Name)
			}
		}
		if len(m.http) == 0 {
			continue
		}

		fields := make(map[string]field, len(m.fields))
		for _, f := range m.fields {
			fields[f.name] = f
		}
		for _, binding := range m.http {
			if isRaw(m.response) {
				return diagnostic(binding.position, "raw method %q cannot have an HTTP binding", m.name)
			}
			if err := validateHTTPBinding(binding, m.fields, fields, t.newtypes); err != nil {
				return err
			}
			pattern := binding.verb + " " + binding.path
			if err := addUnique(httpPatterns, pattern, binding.position, "HTTP binding"); err != nil {
				return err
			}
			if err := checkHTTPPattern(&mux, pattern); err != nil {
				return diagnostic(binding.position, "invalid HTTP binding: %v", err)
			}
		}
	}

	return nil
}

func validateCategories(s *Schema) error {
	typeCategories := make(map[string]string)
	for _, c := range s.categories {
		if c.name == "" {
			return diagnostic(c.position, "category name is empty")
		}
		if c.name != strings.TrimSpace(c.name) {
			return diagnostic(c.position, "category name %q has leading or trailing whitespace", c.name)
		}
		if len(c.types) == 0 && len(c.methods) == 0 {
			return diagnostic(c.position, "category %q contains no types or methods", c.name)
		}
		for _, typ := range c.types {
			if previous, ok := typeCategories[typ]; ok {
				return diagnostic(c.position, "type %q appears in categories %q and %q", typ, previous, c.name)
			}
			typeCategories[typ] = c.name
		}
	}
	return nil
}

func validateErrors(s *Schema) error {
	errorTypes := errorTypeNames(s)
	for _, c := range s.constructors {
		if errorTypes[c.result] {
			if len(c.typeParams) > 0 {
				return diagnostic(c.position, "error type %q cannot have type parameters", c.result)
			}
			for _, f := range c.fields {
				if names.Go(f.name) == "Error" {
					return diagnostic(f.position, "error constructor field %q conflicts with the generated Error method", f.name)
				}
			}
		} else if c.httpStatus != 0 {
			return diagnostic(c.position, "HTTP status is only valid on declared error constructors")
		}
		if c.httpStatus != 0 && (c.httpStatus < 400 || c.httpStatus > 599) {
			return diagnostic(c.position, "invalid error HTTP status %d", c.httpStatus)
		}
		for _, f := range c.fields {
			if name := referencedName(f.typ, errorTypes); name != "" {
				return diagnostic(f.position, "error type %q cannot be used as a field type", name)
			}
		}
	}
	for _, m := range s.methods {
		for _, f := range m.fields {
			if name := referencedName(f.typ, errorTypes); name != "" {
				return diagnostic(f.position, "error type %q cannot be used as a request field", name)
			}
		}
		if name := referencedName(m.response, errorTypes); name != "" {
			return diagnostic(m.position, "error type %q cannot be used as a response", name)
		}
	}
	return nil
}

func isScalarPrimitive(name string) bool {
	return isPrimitive(name) && name != "raw" && name != "void"
}

func isNewtypeBase(name string) bool {
	return isScalarPrimitive(name) && name != "time"
}

func isMapKeyPrimitive(name string) bool {
	switch name {
	case "string", "i32", "i64", "u32", "u64":
		return true
	}
	return false
}

func isMapKeyType(ref plug.TypeExpr, newtypes map[string]newtype) bool {
	if ref.Optional || ref.Name == "" || len(ref.TypeArgs) != 0 {
		return false
	}
	if isMapKeyPrimitive(ref.Name) {
		return true
	}
	nt, ok := newtypes[ref.Name]
	return ok && isMapKeyPrimitive(nt.base)
}

func httpTextType(ref plug.TypeExpr, newtypes map[string]newtype, allowList bool) bool {
	if ref.Element != nil {
		return allowList && httpTextType(*ref.Element, newtypes, false)
	}
	if ref.Key != nil || len(ref.TypeArgs) > 0 {
		return false
	}
	if isScalarPrimitive(ref.Name) {
		return true
	}
	_, ok := newtypes[ref.Name]
	return ok
}

func validateFields(fields []field) error {
	var (
		fieldNames = make(map[string]Position, len(fields))
		goNames    = make(map[string]Position, len(fields))
		optional   bool
	)
	for _, f := range fields {
		if err := checkName(f.name, f.position, "field"); err != nil {
			return err
		}
		if err := addUnique(fieldNames, f.name, f.position, "field"); err != nil {
			return err
		}
		if err := addUnique(goNames, names.Go(f.name), f.position, "generated Go field"); err != nil {
			return err
		}
		if f.typ.Optional {
			optional = true
		} else if optional {
			return diagnostic(f.position, "required field %q follows an optional extension field", f.name)
		}
	}
	return nil
}

// validateTypeRef resolves type parameters and marks each one used in this scope.
func (t *typeTable) validateTypeRef(ref *plug.TypeExpr, pos Position, params map[string]bool, response bool) error {
	switch ref.Kind {
	case plug.TypeExprList:
		if ref.Element.Optional {
			return diagnostic(pos, "list elements cannot be optional; wrap the list instead")
		}
		return t.validateTypeRef(ref.Element, pos, params, false)
	case plug.TypeExprMap:
		if ref.Key.Optional {
			return diagnostic(pos, "map keys cannot be optional")
		}
		if ref.Value.Optional {
			return diagnostic(pos, "map values cannot be optional; wrap the map instead")
		}
		if _, ok := params[ref.Key.Name]; ok && len(ref.Key.TypeArgs) == 0 {
			ref.Key.Kind = plug.TypeExprTypeParam
			params[ref.Key.Name] = true
		} else if !isMapKeyType(*ref.Key, t.newtypes) {
			return diagnostic(pos, "map key type %q must be string, i32, i64, u32, u64, or a newtype of one", ref.Key.String())
		}
		return t.validateTypeRef(ref.Value, pos, params, false)
	}
	if _, ok := params[ref.Name]; ok {
		if len(ref.TypeArgs) > 0 {
			return diagnostic(pos, "type parameter %q cannot take type arguments", ref.Name)
		}
		ref.Kind = plug.TypeExprTypeParam
		params[ref.Name] = true
		return nil
	}
	if isPrimitive(ref.Name) {
		if len(ref.TypeArgs) > 0 {
			return diagnostic(pos, "primitive %q cannot take type arguments", ref.Name)
		}
		if (ref.Name == "void" || ref.Name == "raw") && (!response || ref.Optional) {
			return diagnostic(pos, "%s is only valid as a non-optional method response", ref.Name)
		}
		return nil
	}
	if _, ok := t.names[ref.Name]; !ok {
		return diagnostic(pos, "unknown type %q", ref.Name)
	}
	wantParams := len(t.params[ref.Name])
	if len(ref.TypeArgs) != wantParams {
		if wantParams == 0 {
			return diagnostic(pos, "type %q does not accept type arguments", ref.Name)
		}
		return diagnostic(pos, "type %q expects %d type arguments, got %d", ref.Name, wantParams, len(ref.TypeArgs))
	}
	for i := range ref.TypeArgs {
		arg := &ref.TypeArgs[i]
		if arg.Optional {
			return diagnostic(pos, "type arguments cannot be optional")
		}
		if err := t.validateTypeRef(arg, pos, params, false); err != nil {
			return err
		}
	}
	return nil
}

func (t *typeTable) validateMapKeyConstraints(s *Schema) error {
	if len(t.params) == 0 {
		return nil
	}
	needs := inferMapKeyParams(t.params, func(name string, visit func(*plug.TypeExpr)) {
		for _, c := range t.groups[name] {
			for i := range c.fields {
				walkType(&c.fields[i].typ, visit)
			}
		}
	})
	var check func(plug.TypeExpr, Position) error
	check = func(ref plug.TypeExpr, pos Position) error {
		switch ref.Kind {
		case plug.TypeExprList:
			return check(*ref.Element, pos)
		case plug.TypeExprMap:
			return check(*ref.Value, pos)
		}
		for i, arg := range ref.TypeArgs {
			param := t.params[ref.Name][i]
			if needs[ref.Name][param] && arg.Kind != plug.TypeExprTypeParam && !isMapKeyType(arg, t.newtypes) {
				return diagnostic(pos, "type argument %q for %s must be a valid map key (string, i32, i64, u32, u64, or a newtype of one)", arg.String(), ref.Name)
			}
			if err := check(arg, pos); err != nil {
				return err
			}
		}
		return nil
	}
	for _, c := range s.constructors {
		for _, f := range c.fields {
			if err := check(f.typ, f.position); err != nil {
				return err
			}
		}
	}
	for _, m := range s.methods {
		for _, f := range m.fields {
			if err := check(f.typ, f.position); err != nil {
				return err
			}
		}
		if err := check(m.response, m.position); err != nil {
			return err
		}
	}
	return nil
}

// MapKeyParams reports which parameters of each validated type must be valid map keys.
func MapKeyParams(types map[string]plug.Type) map[string]map[string]bool {
	params := make(map[string][]string)
	for name, typ := range types {
		if len(typ.TypeParams) > 0 {
			params[name] = typ.TypeParams
		}
	}
	return inferMapKeyParams(params, func(name string, visit func(*plug.TypeExpr)) {
		for _, c := range types[name].Constructors {
			for i := range c.Fields {
				walkType(&c.Fields[i].Type, visit)
			}
		}
	})
}

func inferMapKeyParams(params map[string][]string, walkFields func(string, func(*plug.TypeExpr))) map[string]map[string]bool {
	needs := make(map[string]map[string]bool, len(params))
	// Types cannot be recursive, so we can follow uses like
	// Wrapper<T> containing Dict<T, string> in a single pass.
	var visit func(string) map[string]bool
	visit = func(name string) map[string]bool {
		if keys, ok := needs[name]; ok {
			return keys
		}
		keys := make(map[string]bool)
		walkFields(name, func(ref *plug.TypeExpr) {
			if ref.Kind == plug.TypeExprMap && ref.Key.Kind == plug.TypeExprTypeParam {
				keys[ref.Key.Name] = true
			}
			for i, arg := range ref.TypeArgs {
				if arg.Kind == plug.TypeExprTypeParam && visit(ref.Name)[params[ref.Name][i]] {
					keys[arg.Name] = true
				}
			}
		})
		needs[name] = keys
		return keys
	}
	for name := range params {
		visit(name)
	}
	return needs
}

func rejectRecursiveTypes(groups map[string][]constructor) error {
	edges := make(map[string][]string, len(groups))
	for result, constructors := range groups {
		for _, c := range constructors {
			for _, f := range c.fields {
				walkType(&f.typ, func(ref *plug.TypeExpr) {
					name := ref.Name
					if _, ok := groups[name]; ok {
						edges[result] = append(edges[result], name)
					}
				})
			}
		}
	}

	const (
		unseen uint8 = iota
		visiting
		done
	)
	var (
		state = make(map[string]uint8, len(groups))
		stack []string
		visit func(string) error
	)
	visit = func(name string) error {
		state[name] = visiting
		stack = append(stack, name)
		for _, dependency := range edges[name] {
			switch state[dependency] {
			case unseen:
				if err := visit(dependency); err != nil {
					return err
				}
			case visiting:
				start := slices.Index(stack, dependency)
				cycle := append(slices.Clone(stack[start:]), dependency)
				return diagnostic(groups[name][0].position, "recursive type cycle is not supported: %v", cycle)
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = done
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		if state[name] == unseen {
			if err := visit(name); err != nil {
				return err
			}
		}
	}
	return nil
}

func referencedName(ref plug.TypeExpr, names map[string]bool) string {
	var found string
	walkType(&ref, func(t *plug.TypeExpr) {
		name := t.Name
		if found == "" && names[name] {
			found = name
		}
	})
	return found
}

func addUnique(values map[string]Position, name string, pos Position, kind string) error {
	if previous, ok := values[name]; ok {
		return diagnostic(pos, "duplicate %s %q; first declared at %s", kind, name, previous)
	}
	values[name] = pos
	return nil
}

func checkName(name string, pos Position, kind string) error {
	if !validIdentifier(name) {
		return diagnostic(pos, "invalid %s name %q", kind, name)
	}
	if slices.Contains([]string{
		"http",
		"httpStatus",
		"list",
		"map",
		"permission",
		"public",
		"requires",
		"throws",
		"use",
		"version",
	}, name) {
		return diagnostic(pos, "%s name %q is reserved", kind, name)
	}
	return nil
}

func checkQualifiedName(name string, pos Position, kind string) error {
	group, m, ok := strings.Cut(name, ".")
	if !ok || group == "" || m == "" || strings.Contains(m, ".") {
		return diagnostic(pos, "%s name %q must have the form group.name", kind, name)
	}
	if err := checkName(group, pos, kind+" group"); err != nil {
		return err
	}
	return checkName(m, pos, kind)
}

// PathParam names a field in an HTTP path pattern.
type PathParam struct {
	Name     string
	Wildcard bool
}

func validateHTTPBinding(
	binding httpBinding,
	fields []field,
	fieldByName map[string]field,
	newtypes map[string]newtype,
) error {
	if !slices.Contains([]string{"DELETE", "GET", "PATCH", "POST", "PUT"}, binding.verb) {
		return diagnostic(binding.position, "unsupported HTTP verb %q", binding.verb)
	}
	params, err := PathParameters(binding.path)
	if err != nil {
		return diagnostic(binding.position, "invalid HTTP path %q: %v", binding.path, err)
	}
	for _, param := range params {
		f, ok := fieldByName[param.Name]
		if !ok {
			return diagnostic(binding.position, "HTTP path parameter %q is not a request field", param.Name)
		}
		if !httpTextType(f.typ, newtypes, false) {
			return diagnostic(binding.position, "HTTP path parameter %q must be a scalar field", param.Name)
		}
		if param.Wildcard {
			base := f.typ.Name
			if nt, ok := newtypes[base]; ok {
				base = nt.base
			}
			if base != "string" {
				return diagnostic(binding.position, "HTTP wildcard parameter %q must be a string field", param.Name)
			}
		}
	}
	if binding.verb == "GET" || binding.verb == "DELETE" {
		for _, f := range fields {
			if !httpTextType(f.typ, newtypes, true) {
				return diagnostic(binding.position, "%s binding field %q must be a scalar or list of scalars", binding.verb, f.name)
			}
		}
	}
	return nil
}

func checkHTTPPattern(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%v", v)
		}
	}()
	mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	return nil
}

// PathParameters returns the parameters in path order.
func PathParameters(path string) ([]PathParam, error) {
	if !strings.HasPrefix(path, "/") {
		return nil, errors.New("path must start with '/'")
	}
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("query strings and fragments are not allowed")
	}
	var (
		result []PathParam
		seen   = make(map[string]bool)
	)
	for {
		prefix, rest, found := strings.Cut(path, "{")
		if strings.ContainsRune(prefix, '}') {
			return nil, errors.New("unmatched '}'")
		}
		if !found {
			return result, nil
		}
		raw, suffix, found := strings.Cut(rest, "}")
		if !found {
			return nil, errors.New("unmatched '{'")
		}
		path = suffix
		name, wildcard := strings.CutSuffix(raw, "...")
		if !validIdentifier(name) {
			return nil, fmt.Errorf("invalid parameter %q", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate parameter %q", name)
		}
		seen[name] = true
		result = append(result, PathParam{Name: name, Wildcard: wildcard})
	}
}
