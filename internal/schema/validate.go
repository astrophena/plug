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

	"go.astrophena.name/plug/internal/names"
)

// validate checks schema semantics and generated Go-name safety.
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
	if slices.ContainsFunc(s.methods, func(m method) bool { return len(m.http) > 0 }) {
		goNames["HTTPRoutes"] = s.position
	}

	types, newtypes, groups, typeParams, err := validateTypes(s, goNames)
	if err != nil {
		return err
	}
	errorTypes, err := validateMethods(s, permissions, types, newtypes, groups, typeParams, goNames)
	if err != nil {
		return err
	}
	if err := validateCategories(s); err != nil {
		return err
	}
	if err := validateErrors(s, errorTypes); err != nil {
		return err
	}
	if err := rejectRecursiveTypes(groups); err != nil {
		return err
	}
	return validateMapKeyConstraints(s, groups, newtypes, typeParams)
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

func validateTypes(
	s *Schema,
	goNames map[string]Position,
) (map[string]Position, map[string]newtype, map[string][]constructor, map[string][]string, error) {
	var (
		types        = make(map[string]Position)
		newtypes     = make(map[string]newtype, len(s.newtypes))
		constructors = make(map[string]Position, len(s.constructors))
		groups       = make(map[string][]constructor)
		typeParams   = make(map[string][]string)
	)

	for _, value := range s.newtypes {
		if err := checkName(value.name, value.position, "type"); err != nil {
			return nil, nil, nil, nil, err
		}
		if isPrimitive(value.name) {
			return nil, nil, nil, nil, diagnostic(value.position, "newtype name %q is reserved for a primitive", value.name)
		}
		if !isNewtypeBase(value.base) {
			return nil, nil, nil, nil, diagnostic(value.position, "newtype %q must use a scalar primitive, not %q", value.name, value.base)
		}
		if err := addUnique(types, value.name, value.position, "type"); err != nil {
			return nil, nil, nil, nil, err
		}
		if err := addUnique(goNames, names.Go(value.name), value.position, "generated Go declaration"); err != nil {
			return nil, nil, nil, nil, err
		}
		newtypes[value.name] = value
	}

	for _, c := range s.constructors {
		if err := checkName(c.name, c.position, "constructor"); err != nil {
			return nil, nil, nil, nil, err
		}
		if err := checkName(c.result, c.position, "result type"); err != nil {
			return nil, nil, nil, nil, err
		}
		if isPrimitive(c.result) {
			return nil, nil, nil, nil, diagnostic(c.position, "constructor result %q is a primitive", c.result)
		}
		if err := validateTypeParams(c.typeParams, c.position); err != nil {
			return nil, nil, nil, nil, err
		}
		if err := addUnique(constructors, c.name, c.position, "constructor"); err != nil {
			return nil, nil, nil, nil, err
		}
		if err := addUnique(goNames, "constructorID"+names.Go(c.name), c.position, "generated Go declaration"); err != nil {
			return nil, nil, nil, nil, err
		}
		if err := validateFields(c.fields); err != nil {
			return nil, nil, nil, nil, err
		}
		if existing, ok := groups[c.result]; ok {
			if !slices.Equal(existing[0].typeParams, c.typeParams) {
				return nil, nil, nil, nil, diagnostic(
					c.position,
					"constructor %q declares type parameters %s for %s; expected %s",
					c.name,
					formatTypeParams(c.typeParams, ", "),
					c.result,
					formatTypeParams(existing[0].typeParams, ", "),
				)
			}
		} else if len(c.typeParams) > 0 {
			typeParams[c.result] = c.typeParams
		}
		groups[c.result] = append(groups[c.result], c)
	}

	for _, result := range slices.Sorted(maps.Keys(groups)) {
		group := groups[result]
		pos := group[0].position
		if err := addUnique(types, result, pos, "type"); err != nil {
			return nil, nil, nil, nil, err
		}
		if err := addUnique(goNames, names.Go(result), pos, "generated Go declaration"); err != nil {
			return nil, nil, nil, nil, err
		}
		if len(group) > 1 {
			if err := addUnique(goNames, "Unknown"+names.Go(result), pos, "generated Go declaration"); err != nil {
				return nil, nil, nil, nil, err
			}
			for _, c := range group {
				if err := addUnique(goNames, names.Go(c.name), c.position, "generated Go declaration"); err != nil {
					return nil, nil, nil, nil, err
				}
			}
		}
	}

	for _, result := range slices.Sorted(maps.Keys(typeParams)) {
		pos := groups[result][0].position
		for _, param := range typeParams[result] {
			if prev, ok := types[param]; ok {
				return nil, nil, nil, nil, diagnostic(pos, "type parameter %q of %s shadows type declared at %s", param, result, prev)
			}
		}
	}

	declaredTypeNames := make(map[string]Position, len(s.types))
	for _, dt := range s.types {
		if err := checkName(dt.name, dt.position, "type"); err != nil {
			return nil, nil, nil, nil, err
		}
		if isPrimitive(dt.name) {
			return nil, nil, nil, nil, diagnostic(dt.position, "type name %q is reserved for a primitive", dt.name)
		}
		if nt, ok := newtypes[dt.name]; ok {
			return nil, nil, nil, nil, diagnostic(dt.position, "type declaration %q conflicts with scalar newtype declared at %s", dt.name, nt.position)
		}
		if _, ok := groups[dt.name]; !ok {
			return nil, nil, nil, nil, diagnostic(dt.position, "type declaration %q is not constructed by any constructor", dt.name)
		}
		if !slices.Equal(dt.typeParams, typeParams[dt.name]) {
			return nil, nil, nil, nil, diagnostic(
				dt.position,
				"type declaration %q declares type parameters %s; constructors declare %s",
				dt.name,
				formatTypeParams(dt.typeParams, ", "),
				formatTypeParams(typeParams[dt.name], ", "),
			)
		}
		if err := addUnique(declaredTypeNames, dt.name, dt.position, "type declaration"); err != nil {
			return nil, nil, nil, nil, err
		}
	}

	for _, c := range s.constructors {
		inScope := paramSet(c.typeParams)
		for _, f := range c.fields {
			if err := validateTypeRef(f.typ, f.position, false, types, newtypes, typeParams, inScope); err != nil {
				return nil, nil, nil, nil, err
			}
		}
	}

	for _, result := range slices.Sorted(maps.Keys(typeParams)) {
		params := typeParams[result]
		used := make(map[string]bool, len(params))
		for _, c := range groups[result] {
			for _, f := range c.fields {
				walkTypeRefNames(f.typ, func(name string) {
					if slices.Contains(params, name) {
						used[name] = true
					}
				})
			}
		}
		for _, param := range params {
			if !used[param] {
				return nil, nil, nil, nil, diagnostic(groups[result][0].position, "type parameter %q of %s is unused", param, result)
			}
		}
	}

	return types, newtypes, groups, typeParams, nil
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

func paramSet(params []string) map[string]bool {
	if len(params) == 0 {
		return nil
	}
	set := make(map[string]bool, len(params))
	for _, p := range params {
		set[p] = true
	}
	return set
}

func validateMethods(
	s *Schema,
	permissions map[string]Position,
	types map[string]Position,
	newtypes map[string]newtype,
	groups map[string][]constructor,
	typeParams map[string][]string,
	goNames map[string]Position,
) (map[string]Position, error) {
	var (
		methods      = make(map[string]Position, len(s.methods))
		handlers     = make(map[string]Position, len(s.methods))
		httpPatterns = make(map[string]Position)
		errorTypes   = make(map[string]Position)
		mux          http.ServeMux
	)

	for _, m := range s.methods {
		if err := checkQualifiedName(m.name, m.position, "method"); err != nil {
			return nil, err
		}
		goName := names.GoMethod(m.name)
		if goName == "Close" && !isRaw(m.response) {
			return nil, diagnostic(m.position, "method %q conflicts with generated Client.Close", m.name)
		}
		if err := addUnique(methods, m.name, m.position, "method"); err != nil {
			return nil, err
		}
		if err := addUnique(handlers, goName, m.position, "generated Go declaration"); err != nil {
			return nil, err
		}
		if isRaw(m.response) {
			if err := addUnique(goNames, "Open"+goName, m.position, "generated Go declaration"); err != nil {
				return nil, err
			}
		}
		if len(m.fields) > 0 {
			if err := addUnique(goNames, goName+"Request", m.position, "generated Go declaration"); err != nil {
				return nil, err
			}
		}
		if err := addUnique(goNames, "methodID"+goName, m.position, "generated Go declaration"); err != nil {
			return nil, err
		}
		if err := addUnique(goNames, "method"+goName, m.position, "generated Go declaration"); err != nil {
			return nil, err
		}
		if err := validateFields(m.fields); err != nil {
			return nil, err
		}
		for _, f := range m.fields {
			if err := validateTypeRef(f.typ, f.position, false, types, newtypes, typeParams, nil); err != nil {
				return nil, err
			}
		}
		if err := validateTypeRef(m.response, m.position, true, types, newtypes, typeParams, nil); err != nil {
			return nil, err
		}
		if m.permission != "" {
			if _, ok := permissions[m.permission]; !ok {
				return nil, diagnostic(m.position, "method %q requires undeclared permission %q", m.name, m.permission)
			}
		}
		if m.errorType != nil {
			if m.errorType.optional || !m.errorType.isPlainName() || m.errorType.name == "" {
				return nil, diagnostic(m.position, "method error must be a named constructor type")
			}
			if _, ok := groups[m.errorType.name]; !ok {
				return nil, diagnostic(m.position, "method error %q is not a constructor type", m.errorType.name)
			}
			if len(typeParams[m.errorType.name]) > 0 {
				return nil, diagnostic(m.position, "method error %q cannot have type parameters", m.errorType.name)
			}
			errorTypes[m.errorType.name] = m.position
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
				return nil, diagnostic(binding.position, "raw method %q cannot have an HTTP binding", m.name)
			}
			if err := validateHTTPBinding(binding, m.fields, fields, newtypes); err != nil {
				return nil, err
			}
			pattern := binding.verb + " " + binding.path
			if err := addUnique(httpPatterns, pattern, binding.position, "HTTP binding"); err != nil {
				return nil, err
			}
			if err := checkHTTPPattern(&mux, pattern); err != nil {
				return nil, diagnostic(binding.position, "invalid HTTP binding: %v", err)
			}
		}
	}

	return errorTypes, nil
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

func validateErrors(s *Schema, errorTypes map[string]Position) error {
	// Type-only schemas have no methods; treat types with httpStatus
	// constructors as error types.
	if len(s.methods) == 0 {
		for _, c := range s.constructors {
			if c.httpStatus != 0 {
				if _, ok := errorTypes[c.result]; !ok {
					errorTypes[c.result] = c.position
				}
			}
		}
	}
	for _, c := range s.constructors {
		if _, ok := errorTypes[c.result]; ok {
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

func isMapKeyType(ref typeRef, newtypes map[string]newtype) bool {
	if ref.optional || !ref.isPlainName() {
		return false
	}
	if isMapKeyPrimitive(ref.name) {
		return true
	}
	nt, ok := newtypes[ref.name]
	return ok && isMapKeyPrimitive(nt.base)
}

func httpTextType(ref typeRef, newtypes map[string]newtype, allowList bool) bool {
	if ref.element != nil {
		return allowList && httpTextType(*ref.element, newtypes, false)
	}
	if ref.key != nil || len(ref.args) > 0 {
		return false
	}
	if isScalarPrimitive(ref.name) {
		return true
	}
	_, ok := newtypes[ref.name]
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
		if f.typ.optional {
			optional = true
		} else if optional {
			return diagnostic(f.position, "required field %q follows an optional extension field", f.name)
		}
	}
	return nil
}

func validateTypeRef(
	ref typeRef,
	pos Position,
	response bool,
	types map[string]Position,
	newtypes map[string]newtype,
	typeParams map[string][]string,
	inScope map[string]bool,
) error {
	if ref.element != nil {
		if ref.element.optional {
			return diagnostic(pos, "list elements cannot be optional; wrap the list instead")
		}
		return validateTypeRef(*ref.element, pos, false, types, newtypes, typeParams, inScope)
	}
	if ref.key != nil && ref.value != nil {
		if ref.key.optional {
			return diagnostic(pos, "map keys cannot be optional")
		}
		if ref.value.optional {
			return diagnostic(pos, "map values cannot be optional; wrap the map instead")
		}
		keyIsParam := ref.key.isPlainName() && inScope[ref.key.name]
		if !keyIsParam && !isMapKeyType(*ref.key, newtypes) {
			return diagnostic(pos, "map key type %q must be string, i32, i64, u32, u64, or a newtype of one", ref.key.String())
		}
		return validateTypeRef(*ref.value, pos, false, types, newtypes, typeParams, inScope)
	}
	if inScope[ref.name] {
		if len(ref.args) > 0 {
			return diagnostic(pos, "type parameter %q cannot take type arguments", ref.name)
		}
		return nil
	}
	if isPrimitive(ref.name) {
		if len(ref.args) > 0 {
			return diagnostic(pos, "primitive %q cannot take type arguments", ref.name)
		}
		if (ref.name == "void" || ref.name == "raw") && (!response || ref.optional) {
			return diagnostic(pos, "%s is only valid as a non-optional method response", ref.name)
		}
		return nil
	}
	if _, ok := types[ref.name]; !ok {
		return diagnostic(pos, "unknown type %q", ref.name)
	}
	wantParams := len(typeParams[ref.name])
	if len(ref.args) != wantParams {
		if wantParams == 0 {
			return diagnostic(pos, "type %q does not accept type arguments", ref.name)
		}
		return diagnostic(pos, "type %q expects %d type arguments, got %d", ref.name, wantParams, len(ref.args))
	}
	for _, arg := range ref.args {
		if arg.optional {
			return diagnostic(pos, "type arguments cannot be optional")
		}
		if err := validateTypeRef(arg, pos, false, types, newtypes, typeParams, inScope); err != nil {
			return err
		}
	}
	return nil
}

func validateMapKeyConstraints(
	s *Schema,
	groups map[string][]constructor,
	newtypes map[string]newtype,
	typeParams map[string][]string,
) error {
	if len(typeParams) == 0 {
		return nil
	}
	needsKey := make(map[string][]bool, len(typeParams))
	for name, params := range typeParams {
		needsKey[name] = make([]bool, len(params))
	}

	var mark func(owner string, params []string, ref typeRef) bool
	mark = func(owner string, params []string, ref typeRef) bool {
		changed := false
		if ref.element != nil {
			return mark(owner, params, *ref.element)
		}
		if ref.key != nil && ref.value != nil {
			if ref.key.isPlainName() {
				if idx := slices.Index(params, ref.key.name); idx >= 0 && !needsKey[owner][idx] {
					needsKey[owner][idx] = true
					changed = true
				}
			}
			if mark(owner, params, *ref.value) {
				changed = true
			}
			return changed
		}
		targetNeeds := needsKey[ref.name]
		for j, arg := range ref.args {
			if j < len(targetNeeds) && targetNeeds[j] && arg.isPlainName() {
				if idx := slices.Index(params, arg.name); idx >= 0 && !needsKey[owner][idx] {
					needsKey[owner][idx] = true
					changed = true
				}
			}
			if mark(owner, params, arg) {
				changed = true
			}
		}
		return changed
	}

	for {
		changed := false
		for name, params := range typeParams {
			for _, c := range groups[name] {
				for _, f := range c.fields {
					if mark(name, params, f.typ) {
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}

	var check func(ref typeRef, pos Position, inScope map[string]bool) error
	check = func(ref typeRef, pos Position, inScope map[string]bool) error {
		if ref.element != nil {
			return check(*ref.element, pos, inScope)
		}
		if ref.key != nil && ref.value != nil {
			return check(*ref.value, pos, inScope)
		}
		targetNeeds := needsKey[ref.name]
		for j, arg := range ref.args {
			if j < len(targetNeeds) && targetNeeds[j] {
				argIsParam := arg.isPlainName() && inScope[arg.name]
				if !argIsParam && !isMapKeyType(arg, newtypes) {
					return diagnostic(pos, "type argument %q for %s must be a valid map key (string, i32, i64, u32, u64, or a newtype of one)", arg.String(), ref.name)
				}
			}
			if err := check(arg, pos, inScope); err != nil {
				return err
			}
		}
		return nil
	}

	for _, c := range s.constructors {
		inScope := paramSet(c.typeParams)
		for _, f := range c.fields {
			if err := check(f.typ, f.position, inScope); err != nil {
				return err
			}
		}
	}
	for _, m := range s.methods {
		for _, f := range m.fields {
			if err := check(f.typ, f.position, nil); err != nil {
				return err
			}
		}
		if err := check(m.response, m.position, nil); err != nil {
			return err
		}
	}
	return nil
}

func rejectRecursiveTypes(groups map[string][]constructor) error {
	edges := make(map[string][]string, len(groups))
	for result, constructors := range groups {
		for _, c := range constructors {
			for _, f := range c.fields {
				walkTypeRefNames(f.typ, func(name string) {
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

func referencedName(ref typeRef, names map[string]Position) string {
	var found string
	walkTypeRefNames(ref, func(name string) {
		if found == "" {
			if _, ok := names[name]; ok {
				found = name
			}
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

type pathParam struct {
	name     string
	wildcard bool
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
	params, err := pathParameters(binding.path)
	if err != nil {
		return diagnostic(binding.position, "invalid HTTP path %q: %v", binding.path, err)
	}
	for _, param := range params {
		f, ok := fieldByName[param.name]
		if !ok {
			return diagnostic(binding.position, "HTTP path parameter %q is not a request field", param.name)
		}
		if !httpTextType(f.typ, newtypes, false) {
			return diagnostic(binding.position, "HTTP path parameter %q must be a scalar field", param.name)
		}
		if param.wildcard {
			base := f.typ.name
			if nt, ok := newtypes[base]; ok {
				base = nt.base
			}
			if base != "string" {
				return diagnostic(binding.position, "HTTP wildcard parameter %q must be a string field", param.name)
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

func pathParameters(path string) ([]pathParam, error) {
	if !strings.HasPrefix(path, "/") {
		return nil, errors.New("path must start with '/'")
	}
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("query strings and fragments are not allowed")
	}
	var (
		result []pathParam
		seen   = make(map[string]bool)
	)
	for offset := 0; offset < len(path); {
		start := strings.IndexByte(path[offset:], '{')
		if start < 0 {
			if strings.ContainsRune(path[offset:], '}') {
				return nil, errors.New("unmatched '}'")
			}
			break
		}
		start += offset
		if strings.ContainsRune(path[offset:start], '}') {
			return nil, errors.New("unmatched '}'")
		}
		end := strings.IndexByte(path[start+1:], '}')
		if end < 0 {
			return nil, errors.New("unmatched '{'")
		}
		end += start + 1
		name, wildcard := strings.CutSuffix(path[start+1:end], "...")
		if !validIdentifier(name) {
			return nil, fmt.Errorf("invalid parameter %q", name)
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate parameter %q", name)
		}
		seen[name] = true
		result = append(result, pathParam{name: name, wildcard: wildcard})
		offset = end + 1
	}
	return result, nil
}
