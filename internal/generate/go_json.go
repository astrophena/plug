// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package generate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/names"
)

func (g *goGenerator) writeJSON() {
	if !g.hasHTTP {
		return
	}

	if g.hasGenericTypes() {
		g.writeGenericJSONHelpers()
	}

	for _, name := range g.groupNames {
		if !g.isSum(name) {
			continue
		}
		var (
			typ       = g.types[name]
			ctors     = typ.Constructors
			goName    = names.Go(name)
			paramArgs = g.goTypeParamArgs(typ)
		)
		for _, c := range ctors {
			variant := names.Go(c.Name)
			g.line("// MarshalJSON includes the Plug constructor name in the type field.")
			if len(c.Fields) == 0 {
				encoded := fmt.Sprintf(`{"type":%s}`, strconv.Quote(c.Name))
				g.line("func (v %s%s) MarshalJSON() ([]byte, error) { return []byte(%q), nil }", variant, paramArgs, encoded)
				g.line("")
				continue
			}
			if len(typ.TypeParams) == 0 {
				g.line("func (v %s) MarshalJSON() ([]byte, error) {", variant)
				g.line("\ttype fields %s", variant)
				g.line("\treturn json.Marshal(struct {")
				g.line("\t\tConstructor string `json:\"type\"`")
				g.line("\t\tfields")
				g.line("\t}{")
				g.line("\t\tConstructor: %s,", strconv.Quote(c.Name))
				g.line("\t\tfields: fields(v),")
				g.line("\t})")
				g.line("}")
				g.line("")
				continue
			}
			g.line("func (v %s%s) MarshalJSON() ([]byte, error) {", variant, paramArgs)
			g.line("\treturn json.Marshal(struct {")
			g.line("\t\tConstructor string `json:\"type\"`")
			for _, f := range c.Fields {
				tag := "`json:\"" + f.Name
				if f.Type.Optional {
					tag += ",omitzero"
				}
				tag += "\"`"
				g.line("\t\t%s %s %s", names.Go(f.Name), g.goType(f.Type), tag)
			}
			g.line("\t}{")
			g.line("\t\tConstructor: %s,", strconv.Quote(c.Name))
			for _, f := range c.Fields {
				fn := names.Go(f.Name)
				g.line("\t\t%s: v.%s,", fn, fn)
			}
			g.line("\t})")
			g.line("}")
			g.line("")
		}

		unknown := "Unknown" + goName
		if g.native {
			g.line("// MarshalJSON encodes an unknown constructor as JSON.")
			g.line("func (v %s%s) MarshalJSON() ([]byte, error) {", unknown, paramArgs)
			g.line("\treturn json.Marshal(struct {")
			g.line("\t\tConstructor string `json:\"type\"`")
			g.line("\t\tConstructorID uint32 `json:\"constructorID\"`")
			g.line("\t\tPayload []byte `json:\"payload\"`")
			g.line("\t}{")
			g.line("\t\tConstructor: \"unknown\",")
			g.line("\t\tConstructorID: v.ConstructorID,")
			g.line("\t\tPayload: v.Payload,")
			g.line("\t})")
			g.line("}")
			g.line("")
		} else {
			g.line("// MarshalJSON returns the unknown constructor's raw JSON object.")
			g.line("func (v %s%s) MarshalJSON() ([]byte, error) { return v.Payload, nil }", unknown, paramArgs)
			g.line("")
		}

		if len(typ.TypeParams) == 0 {
			g.writeSumJSONDecode(name, goName, ctors)
		} else {
			g.writeGenericSumJSONDecode(typ, goName, ctors)
		}
	}

	for _, name := range g.groupNames {
		typ := g.types[name]
		if len(typ.TypeParams) > 0 {
			if !g.isSum(name) {
				g.writeGenericRecordJSONDecode(typ, typ.Constructors[0])
			}
			continue
		}
		for _, c := range typ.Constructors {
			targetName := g.constructorGoName(constructor{Constructor: c, result: name})
			g.writeJSONUnmarshal(targetName, c.Fields)
		}
	}
	for _, m := range g.methods {
		g.writeJSONUnmarshal(names.GoMethod(m.Name)+"Request", m.Fields)
		if g.native && len(m.HTTP) > 0 && len(m.Fields) > 0 {
			g.writeHTTPFields(names.GoMethod(m.Name), m.Fields)
		}
	}
}

func (g *goGenerator) writeGenericJSONHelpers() {
	if g.hasNonGenericSums() {
		g.line("var sumUnmarshalers = json.JoinUnmarshalers(")
		for _, name := range g.groupNames {
			if !g.isSum(name) || g.isGeneric(name) {
				continue
			}
			goName := names.Go(name)
			g.line("\tjson.UnmarshalFunc(func(data []byte, dst *%s) error {", goName)
			g.line("\t\tv, err := decode%sJSON(data)", goName)
			g.line("\t\tif err != nil {")
			g.line("\t\t\treturn err")
			g.line("\t\t}")
			g.line("\t\t*dst = v")
			g.line("\t\treturn nil")
			g.line("\t}),")
		}
		g.line(")")
		g.line("")
		g.line("func decodeJSONValue[T any](data []byte) (T, error) {")
		g.line("\tvar v T")
		g.line("\tif err := json.Unmarshal(data, &v, json.WithUnmarshalers(sumUnmarshalers)); err != nil {")
		g.line("\t\treturn v, err")
		g.line("\t}")
		g.line("\treturn v, nil")
		g.line("}")
		g.line("")
		return
	}

	g.line("func decodeJSONValue[T any](data []byte) (T, error) {")
	g.line("\tvar v T")
	g.line("\tif err := json.Unmarshal(data, &v); err != nil {")
	g.line("\t\treturn v, err")
	g.line("\t}")
	g.line("\treturn v, nil")
	g.line("}")
	g.line("")
}

func (g *goGenerator) jsonDecodeParams(typ plug.Type) string {
	parts := make([]string, len(typ.TypeParams))
	for i, p := range typ.TypeParams {
		goP := names.Go(p)
		parts[i] = fmt.Sprintf("decode%s func([]byte) (%s, error)", goP, goP)
	}
	return strings.Join(parts, ", ")
}

func (g *goGenerator) writeSumJSONDecode(name, goName string, ctors []plug.Constructor) {
	unknown := "Unknown" + goName
	g.line("func decode%sJSON(data []byte) (%s, error) {", goName, goName)
	g.line("\tvar header struct {")
	g.line("\t\tConstructor string `json:\"type\"`")
	g.line("\t}")
	g.line("\tif err := json.Unmarshal(data, &header); err != nil {")
	g.line("\t\treturn nil, err")
	g.line("\t}")
	g.line("\tif header.Constructor == \"\" {")
	g.line("\t\treturn nil, fmt.Errorf(%q)", name+" constructor type is required")
	g.line("\t}")
	g.line("\tvar v %s", goName)
	g.line("\tswitch header.Constructor {")
	for _, c := range ctors {
		variant := names.Go(c.Name)
		g.line("\tcase %s:", strconv.Quote(c.Name))
		g.line("\t\tv = new(%s)", variant)
	}
	g.line("\tdefault:")
	if g.native {
		g.line("\t\treturn nil, fmt.Errorf(%q, header.Constructor)", "unknown "+name+" constructor %q")
	} else {
		g.line("\t\treturn &%s{Constructor: header.Constructor, Payload: jsontext.Value(data).Clone()}, nil", unknown)
	}
	g.line("\t}")
	g.line("\tif err := json.Unmarshal(data, v); err != nil {")
	g.line("\t\treturn nil, err")
	g.line("\t}")
	g.line("\treturn v, nil")
	g.line("}")
	g.line("")
}

func (g *goGenerator) writeGenericSumJSONDecode(typ plug.Type, goName string, ctors []plug.Constructor) {
	var (
		paramDecl = g.goTypeParamDecl(typ)
		paramArgs = g.goTypeParamArgs(typ)
		unknown   = "Unknown" + goName + paramArgs
	)
	g.line("func decode%sJSON%s(data []byte, %s) (%s%s, error) {", goName, paramDecl, g.jsonDecodeParams(typ), goName, paramArgs)
	g.line("\tvar header struct {")
	g.line("\t\tConstructor string `json:\"type\"`")
	g.line("\t}")
	g.line("\tif err := json.Unmarshal(data, &header); err != nil {")
	g.line("\t\treturn nil, err")
	g.line("\t}")
	g.line("\tif header.Constructor == \"\" {")
	g.line("\t\treturn nil, fmt.Errorf(%q)", typ.Name+" constructor type is required")
	g.line("\t}")
	g.line("\tswitch header.Constructor {")
	for _, c := range ctors {
		variant := names.Go(c.Name) + paramArgs
		g.line("\tcase %s:", strconv.Quote(c.Name))
		g.line("\t\tvar v %s", variant)
		if len(c.Fields) > 0 {
			g.writeDecodeStructFields("\t\t", "data", "v", "nil, ", c.Fields)
		}
		g.line("\t\treturn &v, nil")
	}
	g.line("\tdefault:")
	if g.native {
		g.line("\t\treturn nil, fmt.Errorf(%q, header.Constructor)", "unknown "+typ.Name+" constructor %q")
	} else {
		g.line("\t\treturn &%s{Constructor: header.Constructor, Payload: jsontext.Value(data).Clone()}, nil", unknown)
	}
	g.line("\t}")
	g.line("}")
	g.line("")
}

func (g *goGenerator) writeGenericRecordJSONDecode(typ plug.Type, c plug.Constructor) {
	var (
		goName    = names.Go(typ.Name)
		paramDecl = g.goTypeParamDecl(typ)
		paramArgs = g.goTypeParamArgs(typ)
		fullType  = goName + paramArgs
	)
	g.line("func decode%sJSON%s(data []byte, %s) (%s, error) {", goName, paramDecl, g.jsonDecodeParams(typ), fullType)
	g.line("\tvar v %s", fullType)
	if len(c.Fields) > 0 {
		g.writeDecodeStructFields("\t", "data", "v", "v, ", c.Fields)
	}
	g.line("\treturn v, nil")
	g.line("}")
	g.line("")

	defaultArgs := make([]string, len(typ.TypeParams))
	for i, p := range typ.TypeParams {
		defaultArgs[i] = "decodeJSONValue[" + names.Go(p) + "]"
	}
	g.line("// UnmarshalJSON decodes %s fields.", typ.Name)
	g.line("func (v *%s) UnmarshalJSON(data []byte) error {", fullType)
	g.line("\tdecoded, err := decode%sJSON%s(data, %s)", goName, paramArgs, strings.Join(defaultArgs, ", "))
	g.line("\tif err != nil {")
	g.line("\t\treturn err")
	g.line("\t}")
	g.line("\t*v = decoded")
	g.line("\treturn nil")
	g.line("}")
	g.line("")
}

func (g *goGenerator) writeDecodeStructFields(indent, dataVar, targetVar, errorPrefix string, fields []plug.Field) {
	g.line("%svar raw struct {", indent)
	for _, f := range fields {
		typ := g.goType(f.Type)
		if g.typeContainsSum(f.Type) {
			typ = "jsontext.Value"
		}
		g.line("%s\t%s %s `json:%s`", indent, names.Go(f.Name), typ, strconv.Quote(f.Name))
	}
	g.line("%s}", indent)
	g.line("%sif err := json.Unmarshal(%s, &raw); err != nil {", indent, dataVar)
	g.line("%s\treturn %serr", indent, errorPrefix)
	g.line("%s}", indent)

	var counter int
	for _, f := range fields {
		var (
			target = targetVar + "." + names.Go(f.Name)
			raw    = "raw." + names.Go(f.Name)
		)
		if g.typeContainsSum(f.Type) {
			g.writeJSONDecode(f.Type, target, raw, indent, "field "+f.Name, errorPrefix, &counter)
		} else {
			g.line("%s%s = %s", indent, target, raw)
		}
	}
}

func (g *generator) hasHTTPFields() bool {
	return slices.ContainsFunc(g.methods, func(m plug.Method) bool {
		return len(m.HTTP) > 0 && len(m.Fields) > 0
	})
}

func (g *goGenerator) writeHTTPFields(name string, fields []plug.Field) {
	g.line("func decode%sHTTP(fields map[string]jsontext.Value, v *%sRequest) error {", name, name)
	var counter int
	for _, field := range fields {
		g.writeJSONDecode(field.Type, "v."+names.Go(field.Name), fmt.Sprintf("fields[%q]", field.Name), "\t", "field "+field.Name, "", &counter)
	}
	g.line("\treturn nil")
	g.line("}")
	g.line("")
}

func (g *generator) hasSumFields() bool {
	for _, c := range g.constructors {
		if g.fieldsContainSum(c.Fields) {
			return true
		}
	}
	for _, method := range g.methods {
		if g.fieldsContainSum(method.Fields) {
			return true
		}
	}
	return false
}

func (g *goGenerator) fieldsContainSum(fields []plug.Field) bool {
	return slices.ContainsFunc(fields, func(field plug.Field) bool {
		return g.typeContainsSum(field.Type)
	})
}

func (g *goGenerator) writeJSONUnmarshal(name string, fields []plug.Field) {
	if !g.fieldsContainSum(fields) {
		return
	}

	g.line("// UnmarshalJSON decodes sum fields using the type discriminator.")
	g.line("func (v *%s) UnmarshalJSON(data []byte) error {", name)
	g.writeDecodeStructFields("\t", "data", "v", "", fields)
	g.line("\treturn nil")
	g.line("}")
	g.line("")
}

func (g *goGenerator) writeJSONDecode(ref plug.TypeExpr, target, raw, indent, label, errorPrefix string, counter *int) {
	if ref.Optional {
		var (
			inner   = ref
			decoded = fmt.Sprintf("decoded%d", *counter)
		)
		inner.Optional = false
		*counter++

		g.line("%sif len(%s) == 0 || string(%s) == \"null\" {", indent, raw, raw)
		g.line("%s\t%s = %s{}", indent, target, g.goType(ref))
		g.line("%s} else {", indent)
		g.line("%s\tvar %s %s", indent, decoded, g.goType(inner))
		g.writeJSONDecode(inner, decoded, raw, indent+"\t", label, errorPrefix, counter)
		g.line("%s\t%s = %sSome(%s)", indent, target, g.optPrefix, decoded)
		g.line("%s}", indent)
		return
	}

	if ref.Kind == plug.TypeExprList {
		*counter++
		var (
			items = fmt.Sprintf("items%d", *counter)
			index = fmt.Sprintf("index%d", *counter)
		)

		g.line("%svar %s []jsontext.Value", indent, items)
		g.line("%sif err := json.Unmarshal(%s, &%s); err != nil {", indent, raw, items)
		g.line("%s\treturn %sfmt.Errorf(%q, err)", indent, errorPrefix, "decode "+label+": %w")
		g.line("%s}", indent)
		g.line("%s%s = make(%s, len(%s))", indent, target, g.goType(ref), items)
		g.line("%sfor %s := range %s {", indent, index, items)
		g.writeJSONDecode(*ref.Element, target+"["+index+"]", items+"["+index+"]", indent+"\t", label, errorPrefix, counter)
		g.line("%s}", indent)
		return
	}

	if ref.Kind == plug.TypeExprMap && g.typeContainsSum(*ref.Value) {
		*counter++
		var (
			items = fmt.Sprintf("items%d", *counter)
			key   = fmt.Sprintf("key%d", *counter)
			val   = fmt.Sprintf("val%d", *counter)
			elem  = fmt.Sprintf("elem%d", *counter)
		)
		g.line("%svar %s map[%s]jsontext.Value", indent, items, g.goType(*ref.Key))
		g.line("%sif err := json.Unmarshal(%s, &%s); err != nil {", indent, raw, items)
		g.line("%s\treturn %sfmt.Errorf(%q, err)", indent, errorPrefix, "decode "+label+": %w")
		g.line("%s}", indent)
		g.line("%s%s = make(%s, len(%s))", indent, target, g.goType(ref), items)
		g.line("%sfor %s, %s := range %s {", indent, key, val, items)
		g.line("%s\tvar %s %s", indent, elem, g.goType(*ref.Value))
		g.writeJSONDecode(*ref.Value, elem, val, indent+"\t", label, errorPrefix, counter)
		g.line("%s\t%s[%s] = %s", indent, target, key, elem)
		g.line("%s}", indent)
		return
	}

	if ref.Kind == plug.TypeExprTypeParam {
		*counter++
		decoded := fmt.Sprintf("decoded%d", *counter)
		g.line("%s%s, err := decode%s(%s)", indent, decoded, names.Go(ref.Name), raw)
		g.line("%sif err != nil {", indent)
		g.line("%s\treturn %sfmt.Errorf(%q, err)", indent, errorPrefix, "decode "+label+": %w")
		g.line("%s}", indent)
		g.line("%s%s = %s", indent, target, decoded)
		return
	}

	if ref.Kind == plug.TypeExprNamed && len(ref.TypeArgs) > 0 {
		argFuncs := make([]string, len(ref.TypeArgs))
		for i, arg := range ref.TypeArgs {
			argFuncs[i] = g.writeJSONArgDecoder(arg, indent, label, counter)
		}
		*counter++
		decoded := fmt.Sprintf("decoded%d", *counter)
		g.line("%s%s, err := decode%sJSON(%s, %s)", indent, decoded, names.Go(ref.Name), raw, strings.Join(argFuncs, ", "))
		g.line("%sif err != nil {", indent)
		g.line("%s\treturn %sfmt.Errorf(%q, err)", indent, errorPrefix, "decode "+label+": %w")
		g.line("%s}", indent)
		g.line("%s%s = %s", indent, target, decoded)
		return
	}

	if ref.Kind == plug.TypeExprNamed && g.isSum(ref.Name) {
		*counter++
		decoded := fmt.Sprintf("decoded%d", *counter)

		g.line("%s%s, err := decode%sJSON(%s)", indent, decoded, names.Go(ref.Name), raw)
		g.line("%sif err != nil {", indent)
		g.line("%s\treturn %sfmt.Errorf(%q, err)", indent, errorPrefix, "decode "+label+": %w")
		g.line("%s}", indent)
		g.line("%s%s = %s", indent, target, decoded)
		return
	}

	g.line("%sif err := json.Unmarshal(%s, &%s); err != nil {", indent, raw, target)
	g.line("%s\treturn %sfmt.Errorf(%q, err)", indent, errorPrefix, "decode "+label+": %w")
	g.line("%s}", indent)
}

func (g *goGenerator) writeJSONArgDecoder(arg plug.TypeExpr, indent, label string, counter *int) string {
	if arg.Kind == plug.TypeExprTypeParam && !arg.Optional {
		return "decode" + names.Go(arg.Name)
	}
	if !g.typeContainsSum(arg) {
		return "decodeJSONValue[" + g.goType(arg) + "]"
	}
	if arg.Kind == plug.TypeExprNamed && !arg.Optional && g.isSum(arg.Name) && len(arg.TypeArgs) == 0 {
		return "decode" + names.Go(arg.Name) + "JSON"
	}
	*counter++
	fnName := fmt.Sprintf("decodeArg%d", *counter)
	goT := g.goType(arg)
	g.line("%s%s := func(data []byte) (%s, error) {", indent, fnName, goT)
	g.line("%s\tvar out %s", indent, goT)
	g.writeJSONDecode(arg, "out", "data", indent+"\t", label, "out, ", counter)
	g.line("%s\treturn out, nil", indent)
	g.line("%s}", indent)
	return fnName
}
