// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"slices"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugimpl"
)

// RuntimeSchema returns an independent metadata snapshot of s.
// Types list newtypes first, then records and sums, sorted by name within each group.
// Methods and constructors are sorted by name; HTTP bindings by verb and path.
func RuntimeSchema(s *Schema) plug.Schema {
	var (
		v   = newView(s)
		out = plug.Schema{
			Package:       s.packageName,
			Major:         s.major,
			Family:        plugimpl.FamilyFingerprint(s.packageName, s.major),
			Documentation: s.documentation,
			Fingerprint:   fingerprint(s),
			Source:        v.format(),
		}
	)

	for _, p := range v.permissions {
		out.Permissions = append(out.Permissions, plug.Permission{
			Name:          p.name,
			Documentation: p.documentation,
		})
	}

	for _, c := range v.categories {
		out.Categories = append(out.Categories, plug.Category{
			Name:          c.name,
			Documentation: c.documentation,
			Types:         c.types,
			Methods:       c.methods,
		})
	}

	for _, value := range v.newtypes {
		out.Types = append(out.Types, plug.Type{
			Name:          value.name,
			Documentation: value.documentation,
			Kind:          plug.TypeNewtype,
			Underlying:    value.base,
		})
	}

	errorTypes := errorTypeNames(s)
	for _, name := range v.groupNames {
		var (
			constructors = v.groups[name]
			kind         = plug.TypeRecord
		)
		if len(constructors) > 1 {
			kind = plug.TypeSum
		}
		typ := plug.Type{
			Name:       name,
			TypeParams: slices.Clone(constructors[0].typeParams),
			Kind:       kind,
			Error:      errorTypes[name],
		}
		if len(constructors) == 1 {
			typ.Documentation = constructors[0].documentation
		}
		if dt := v.declaredTypes[name]; dt.documentation != "" {
			typ.Documentation = dt.documentation
		}
		params := paramSet(constructors[0].typeParams)
		for _, c := range constructors {
			typ.Constructors = append(typ.Constructors, plug.Constructor{
				Name:          c.name,
				Documentation: c.documentation,
				ID:            c.id,
				Fields:        runtimeFields(c.fields, params),
				HTTPStatus:    c.httpStatus,
			})
		}
		out.Types = append(out.Types, typ)
	}

	for _, m := range v.methods {
		info := plug.Method{
			Name:          m.name,
			Documentation: m.documentation,
			ID:            m.id,
			Fields:        runtimeFields(m.fields, nil),
			Response:      runtimeTypeExpr(m.response, nil),
			Public:        m.public,
			Permission:    m.permission,
		}
		if m.errorType != nil {
			info.Error = m.errorType.name
		}
		for _, binding := range m.http {
			info.HTTP = append(info.HTTP, plug.HTTPBinding{
				Verb: binding.verb,
				Path: binding.path,
			})
		}
		out.Methods = append(out.Methods, info)
	}
	return out
}

func runtimeFields(fields []field, params map[string]bool) []plug.Field {
	if len(fields) == 0 {
		return nil
	}
	out := make([]plug.Field, 0, len(fields))
	for _, f := range fields {
		out = append(out, plug.Field{
			Name:          f.name,
			Documentation: f.documentation,
			Type:          runtimeTypeExpr(f.typ, params),
		})
	}
	return out
}

func runtimeTypeExpr(ref typeRef, params map[string]bool) plug.TypeExpr {
	if ref.element != nil {
		elem := runtimeTypeExpr(*ref.element, params)
		return plug.TypeExpr{
			Kind:     plug.TypeExprList,
			Element:  &elem,
			Optional: ref.optional,
		}
	}
	if ref.key != nil && ref.value != nil {
		key := runtimeTypeExpr(*ref.key, params)
		val := runtimeTypeExpr(*ref.value, params)
		return plug.TypeExpr{
			Kind:     plug.TypeExprMap,
			Key:      &key,
			Value:    &val,
			Optional: ref.optional,
		}
	}
	if params[ref.name] {
		return plug.TypeExpr{
			Kind:     plug.TypeExprTypeParam,
			Name:     ref.name,
			Optional: ref.optional,
		}
	}
	kind := plug.TypeExprNamed
	if isPrimitive(ref.name) {
		kind = plug.TypeExprPrimitive
	}
	var args []plug.TypeExpr
	if len(ref.args) > 0 {
		args = make([]plug.TypeExpr, len(ref.args))
		for i, arg := range ref.args {
			args[i] = runtimeTypeExpr(arg, params)
		}
	}
	return plug.TypeExpr{
		Kind:     kind,
		Name:     ref.name,
		TypeArgs: args,
		Optional: ref.optional,
	}
}

func errorTypeNames(s *Schema) map[string]bool {
	names := make(map[string]bool)
	if len(s.methods) == 0 {
		for _, c := range s.constructors {
			if c.httpStatus != 0 {
				names[c.result] = true
			}
		}
		return names
	}
	for _, m := range s.methods {
		if m.errorType != nil {
			names[m.errorType.name] = true
		}
	}
	return names
}
