// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package generate

import (
	"strings"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/names"
)

func (g *generator) writeCodecs() {
	for _, nt := range g.newtypes {
		g.writeNewtypeCodec(nt)
	}

	for _, name := range g.groupNames {
		typ := g.types[name]
		if typ.Error {
			g.writeErrorCodec(name, typ.Constructors)
			continue
		}
		if !g.isSum(name) {
			g.writeRecordCodec(name, typ.Constructors[0])
			continue
		}
		g.writeSumCodec(name, typ.Constructors)
	}

	for _, m := range g.methods {
		if len(m.Fields) == 0 {
			continue
		}
		g.writeRequestCodec(names.GoMethod(m.Name)+"Request", m.Fields)
	}
}

func (g *generator) writeNewtypeCodec(nt plug.Type) {
	var (
		goName    = names.Go(nt.Name)
		codec     = codecName(nt.Name)
		primitive = primitiveCodec(nt.Underlying)
	)

	g.line("var %s = plugimpl.Codec[%s]{", codec, goName)
	g.line("\tEncode: func(enc *plugimpl.Encoder, v %s) {", goName)
	g.line("\t\t%s.Encode(enc, %s(v))", primitive, primitiveGoType(nt.Underlying))
	g.line("\t},")
	g.line("\tDecode: func(dec *plugimpl.Decoder) %s {", goName)
	g.line("\t\treturn %s(%s.Decode(dec))", goName, primitive)
	g.line("\t},")
	g.line("}")
	g.line("")
}

func (g *generator) writeRequestCodec(goName string, fields []plug.Field) {
	g.line("var codec%s = plugimpl.Codec[%s]{", goName, goName)
	g.line("\tEncode: func(enc *plugimpl.Encoder, v %s) {", goName)
	g.writeEncodeFields("\t\t", fields)
	g.line("\t},")
	g.line("\tDecode: func(dec *plugimpl.Decoder) (v %s) {", goName)
	g.writeDecodeFields("\t\t", fields)
	g.line("\t\tdec.IgnoreRemaining()")
	g.line("\t\treturn v")
	g.line("\t},")
	g.line("}")
	g.line("")
}

func (g *generator) codecParamArgs(typ plug.Type) string {
	parts := make([]string, len(typ.TypeParams))
	for i, p := range typ.TypeParams {
		goP := names.Go(p)
		parts[i] = "codec" + goP + " plugimpl.Codec[" + goP + "]"
	}
	return strings.Join(parts, ", ")
}

func (g *generator) writeRecordCodec(name string, c plug.Constructor) {
	var (
		typ       = g.types[name]
		goName    = names.Go(name)
		paramArgs = g.goTypeParamArgs(typ)
		fullType  = goName + paramArgs
		indent    = "\t"
	)

	if len(typ.TypeParams) > 0 {
		g.line("func %s%s(%s) plugimpl.Codec[%s] {", codecName(name), g.goTypeParamDecl(typ), g.codecParamArgs(typ), fullType)
		g.line("\treturn plugimpl.Codec[%s]{", fullType)
		indent = "\t\t"
	} else {
		g.line("var %s = plugimpl.Codec[%s]{", codecName(name), fullType)
	}
	g.line("%sEncode: func(enc *plugimpl.Encoder, v %s) {", indent, fullType)
	g.line("%s\tbody := enc.BeginRecord()", indent)
	g.writeEncodeFields(indent+"\t", c.Fields)
	g.line("%s\tenc.EndValue(body)", indent)
	g.line("%s},", indent)
	g.line("%sDecode: func(dec *plugimpl.Decoder) (v %s) {", indent, fullType)
	g.line("%s\tbody := dec.BeginRecord()", indent)
	g.writeDecodeFields(indent+"\t", c.Fields)
	g.line("%s\tdec.FinishValue(body)", indent)
	g.line("%s\treturn v", indent)
	g.line("%s},", indent)
	if len(typ.TypeParams) > 0 {
		g.line("\t}")
		g.line("}")
	} else {
		g.line("}")
	}
	g.line("")
}

func (g *generator) writeNilGuard(indent, result string) {
	g.line("%sif v == nil {", indent)
	g.line("%s\tenc.Unsupported(%q, v)", indent, result)
	g.line("%s\treturn", indent)
	g.line("%s}", indent)
}

func (g *generator) writeSumCodec(result string, ctors []plug.Constructor) {
	var (
		typ       = g.types[result]
		goName    = names.Go(result)
		paramArgs = g.goTypeParamArgs(typ)
		fullType  = goName + paramArgs
		indent    = "\t"
	)

	if len(typ.TypeParams) > 0 {
		g.line("func %s%s(%s) plugimpl.Codec[%s] {", codecName(result), g.goTypeParamDecl(typ), g.codecParamArgs(typ), fullType)
		g.line("\treturn plugimpl.Codec[%s]{", fullType)
		indent = "\t\t"
	} else {
		g.line("var %s = plugimpl.Codec[%s]{", codecName(result), fullType)
	}
	g.line("%sEncode: func(enc *plugimpl.Encoder, v %s) {", indent, fullType)
	g.line("%s\tswitch v := v.(type) {", indent)
	for _, c := range ctors {
		variant := names.Go(c.Name) + paramArgs
		g.line("%s\tcase *%s:", indent, variant)
		g.writeNilGuard(indent+"\t\t", result)
		g.line("%s\t\tbody := enc.BeginSum(%s)", indent, constructorIDName(c.Name))
		g.writeEncodeFields(indent+"\t\t", c.Fields)
		g.line("%s\t\tenc.EndValue(body)", indent)
	}

	unknownName := "Unknown" + goName + paramArgs
	g.line("%s\tcase *%s:", indent, unknownName)
	g.writeNilGuard(indent+"\t\t", result)
	g.line("%s\t\tbody := enc.BeginSum(v.ConstructorID)", indent)
	g.line("%s\t\tenc.Raw(v.Payload)", indent)
	g.line("%s\t\tenc.EndValue(body)", indent)
	g.line("%s\tdefault:", indent)
	g.line("%s\t\tenc.Unsupported(%q, v)", indent, result)
	g.line("%s\t}", indent)
	g.line("%s},", indent)
	g.line("%sDecode: func(dec *plugimpl.Decoder) %s {", indent, fullType)
	g.line("%s\tid, body := dec.BeginSum()", indent)
	g.line("%s\tswitch id {", indent)
	for _, c := range ctors {
		variant := names.Go(c.Name) + paramArgs
		g.line("%s\tcase %s:", indent, constructorIDName(c.Name))
		g.line("%s\t\tif !plugimpl.Reserve[%s](dec, 1) {", indent, variant)
		g.line("%s\t\t\treturn nil", indent)
		g.line("%s\t\t}", indent)
		g.line("%s\t\tv := new(%s)", indent, variant)
		g.writeDecodeFields(indent+"\t\t", c.Fields)
		g.line("%s\t\tdec.FinishValue(body)", indent)
		g.line("%s\t\treturn v", indent)
	}
	g.line("%s\tdefault:", indent)
	g.line("%s\t\tif !plugimpl.Reserve[%s](dec, 1) {", indent, unknownName)
	g.line("%s\t\t\treturn nil", indent)
	g.line("%s\t\t}", indent)
	g.line("%s\t\tv := &%s{", indent, unknownName)
	g.line("%s\t\t\tConstructorID: id,", indent)
	g.line("%s\t\t\tPayload: dec.CopyRemaining(),", indent)
	g.line("%s\t\t}", indent)
	g.line("%s\t\tdec.FinishValue(body)", indent)
	g.line("%s\t\treturn v", indent)
	g.line("%s\t}", indent)
	g.line("%s},", indent)
	if len(typ.TypeParams) > 0 {
		g.line("\t}")
		g.line("}")
	} else {
		g.line("}")
	}
	g.line("")
}

func (g *generator) writeErrorCodec(result string, ctors []plug.Constructor) {
	var (
		goName = names.Go(result)
		codec  = errorCodecName(result)
		sum    = g.isSum(result)
	)

	g.line("var %s = plugimpl.ErrorCodec{", codec)
	g.line("\tMatch: match%s,", goName)
	if !sum && len(ctors[0].Fields) == 0 {
		g.line("\tEncode: func(_ *plugimpl.Encoder, err error) (uint32, bool) {")
		g.line("\t\tid, _, ok := match%s(err)", goName)
		g.line("\t\treturn id, ok")
		g.line("\t},")
	} else {
		g.line("\tEncode: func(enc *plugimpl.Encoder, err error) (uint32, bool) {")
		g.line("\t\tid, matched, ok := match%s(err)", goName)
		g.line("\t\tif !ok {")
		g.line("\t\t\treturn 0, false")
		g.line("\t\t}")
		if !sum {
			g.line("\t\tv := matched.(*%s)", goName)
			g.writeEncodeFields("\t\t", ctors[0].Fields)
		} else {
			g.line("\t\tswitch v := matched.(type) {")
			for _, c := range ctors {
				if len(c.Fields) == 0 {
					continue
				}
				g.line("\t\tcase *%s:", names.Go(c.Name))
				g.writeEncodeFields("\t\t\t", c.Fields)
			}
			g.line("\t\tcase *Unknown%s:", goName)
			g.line("\t\t\tenc.Raw(v.Payload)")
			g.line("\t\t}")
		}
		g.line("\t\treturn id, true")
		g.line("\t},")
	}

	g.line("\tDecode: func(dec *plugimpl.Decoder, id uint32) error {")
	g.line("\t\tswitch id {")
	for _, c := range ctors {
		returnType := g.constructorGoName(constructor{Constructor: c, result: result})
		g.line("\t\tcase %s:", constructorIDName(c.Name))
		g.line("\t\t\tif !plugimpl.Reserve[%s](dec, 1) {", returnType)
		g.line("\t\t\t\treturn nil")
		g.line("\t\t\t}")
		g.line("\t\t\tv := new(%s)", returnType)
		g.writeDecodeFields("\t\t\t", c.Fields)
		g.line("\t\t\tdec.IgnoreRemaining()")
		g.line("\t\t\treturn v")
	}
	g.line("\t\tdefault:")
	if !sum {
		g.line("\t\t\tdec.UnknownConstructor(%q, id)", result)
		g.line("\t\t\treturn nil")
	} else {
		g.line("\t\t\tif !plugimpl.Reserve[Unknown%s](dec, 1) {", goName)
		g.line("\t\t\t\treturn nil")
		g.line("\t\t\t}")
		g.line("\t\t\tpayload := dec.CopyRemaining()")
		g.line("\t\t\treturn &Unknown%s{ConstructorID: id, Payload: payload}", goName)
	}
	g.line("\t\t}")
	g.line("\t},")
	g.line("}")
	g.line("")

	g.line("func match%s(err error) (uint32, error, bool) {", goName)
	if !sum {
		g.line("\tvar v *%s", goName)
		g.line("\tif errors.As(err, &v) && v != nil {")
		g.line("\t\treturn %s, v, true", constructorIDName(ctors[0].Name))
		g.line("\t}")
	} else {
		g.line("\tvar v %s", goName)
		g.line("\tif !errors.As(err, &v) {")
		g.line("\t\treturn 0, nil, false")
		g.line("\t}")
		g.line("\tswitch v := v.(type) {")
		for _, c := range ctors {
			g.line("\tcase *%s:", names.Go(c.Name))
			g.line("\t\tif v != nil {")
			g.line("\t\t\treturn %s, v, true", constructorIDName(c.Name))
			g.line("\t\t}")
		}
		g.line("\tcase *Unknown%s:", goName)
		g.line("\t\tif v != nil {")
		g.line("\t\t\treturn v.ConstructorID, v, true")
		g.line("\t\t}")
		g.line("\t}")
	}
	g.line("\treturn 0, nil, false")
	g.line("}")
	g.line("")
}

func (g *generator) writeEncodeFields(indent string, fields []plug.Field) {
	first := len(fields)
	for i, f := range fields {
		if f.Type.Optional {
			first = i
			break
		}
		g.line("%s%s.Encode(enc, v.%s)", indent, g.codec(f.Type), names.Go(f.Name))
	}

	fields = fields[first:]
	if len(fields) > 1 {
		var present []string
		for _, f := range fields {
			present = append(present, "v."+names.Go(f.Name)+".Present()")
		}
		g.line("%slast := plugimpl.LastPresent(%s)", indent, strings.Join(present, ", "))
	}

	for i, f := range fields {
		if len(fields) == 1 {
			g.line("%sif v.%s.Present() {", indent, names.Go(f.Name))
		} else {
			g.line("%sif last >= %d {", indent, i)
		}
		g.line("%s\t%s.Encode(enc, v.%s)", indent, g.codec(f.Type), names.Go(f.Name))
		g.line("%s}", indent)
	}
}

func (g *generator) writeDecodeFields(indent string, fields []plug.Field) {
	for _, f := range fields {
		g.line("%sv.%s = %s.Decode(dec)", indent, names.Go(f.Name), g.codec(f.Type))
	}
}

func (g *generator) codec(ref plug.TypeExpr) string {
	var result string
	switch ref.Kind {
	case plug.TypeExprList:
		result = "plugimpl.ListCodec(" + g.codec(*ref.Element) + ")"
	case plug.TypeExprMap:
		result = "plugimpl.MapCodec(" + g.codec(*ref.Key) + ", " + g.codec(*ref.Value) + ")"
	case plug.TypeExprPrimitive:
		result = primitiveCodec(ref.Name)
	case plug.TypeExprTypeParam:
		result = "codec" + names.Go(ref.Name)
	default:
		result = codecName(ref.Name)
		if len(ref.TypeArgs) > 0 {
			args := make([]string, len(ref.TypeArgs))
			for i, arg := range ref.TypeArgs {
				args[i] = g.codec(arg)
			}
			result += "(" + strings.Join(args, ", ") + ")"
		}
	}

	if ref.Optional {
		result = "plugimpl.OptionalCodec(" + result + ")"
	}
	return result
}

func primitiveCodec(name string) string {
	switch name {
	case "bool":
		return "plugimpl.BoolCodec"
	case "bytes":
		return "plugimpl.BytesCodec"
	case "f64":
		return "plugimpl.F64Codec"
	case "i32":
		return "plugimpl.I32Codec"
	case "i64":
		return "plugimpl.I64Codec"
	case "string":
		return "plugimpl.StringCodec"
	case "time":
		return "plugimpl.TimeCodec"
	case "u32":
		return "plugimpl.U32Codec"
	case "u64":
		return "plugimpl.U64Codec"
	case "void":
		return "plugimpl.VoidCodec"
	default:
		panic("unknown primitive " + name)
	}
}
