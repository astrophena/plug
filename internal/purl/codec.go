// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package purl

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"time"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugimpl"
)

func (s *session) coerce(ctx context.Context, v value, t plug.TypeExpr) (value, error) {
	switch x := v.data.(type) {
	case *deferredUnary, *deferredBinary:
		resolved, err := s.resolve(ctx, v)
		if err != nil {
			return value{}, err
		}
		v = resolved
	case *promise:
		if !x.batch.done {
			if v.typ == nil || plugimpl.SpliceCompatible(s.schema, *v.typ, t) {
				return v, nil
			}
			// RFC 3339 strings must be parsed on the client before encoding a time.
			if v.typ.Kind != plug.TypeExprPrimitive || v.typ.Name != "string" ||
				t.Kind != plug.TypeExprPrimitive || t.Name != "time" {
				return value{}, fmt.Errorf("expected %s, got %s", t, v.typ)
			}
			if err := s.plan.flush(ctx, true); err != nil {
				return value{}, err
			}
		}
		resolved, err := materializeValue(v)
		if err != nil {
			return value{}, err
		}
		v = resolved
	}

	if t.Optional {
		if v.data == nil {
			return value{
				typ: &t,
			}, nil
		}
		inner := t
		inner.Optional = false
		v, err := s.coerce(ctx, v, inner)
		if err != nil {
			return value{}, err
		}
		v.typ = &t
		return v, nil
	}

	switch t.Kind {
	case plug.TypeExprList:
		xs, ok := v.data.([]value)
		if !ok {
			return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
		}
		out := make([]value, len(xs))
		for i, x := range xs {
			item, err := s.coerce(ctx, x, *t.Element)
			if err != nil {
				return value{}, fmt.Errorf("element %d: %w", i, err)
			}
			out[i] = item
		}
		return value{
			data: out,
			typ:  &t,
		}, nil
	case plug.TypeExprMap:
		return s.coerceMap(ctx, v, t)
	case plug.TypeExprNamed:
		return s.coerceNamed(ctx, v, t)
	default:
		return coercePrimitive(v, t)
	}
}

func (s *session) coerceMap(ctx context.Context, v value, t plug.TypeExpr) (value, error) {
	var rawEntries []mapEntry
	switch x := v.data.(type) {
	case *mapValue:
		rawEntries = x.entries
	case *record:
		if x.ctor != "" {
			return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
		}
		rawEntries = make([]mapEntry, len(x.fields))
		for i, f := range x.fields {
			rawEntries[i] = mapEntry{
				key: value{data: f.name},
				val: f.value,
			}
		}
	default:
		return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
	}

	out := &mapValue{entries: make([]mapEntry, 0, len(rawEntries))}
	for _, entry := range rawEntries {
		k, err := s.coerce(ctx, entry.key, *t.Key)
		if err != nil {
			return value{}, fmt.Errorf("map key: %w", err)
		}
		if !containsPromise(k) {
			if _, dup := out.lookup(k); dup {
				return value{}, fmt.Errorf("duplicate map key %s", format(k, 0))
			}
		}
		val, err := s.coerce(ctx, entry.val, *t.Value)
		if err != nil {
			return value{}, fmt.Errorf("map value for %s: %w", format(k, 0), err)
		}
		out.entries = append(out.entries, mapEntry{key: k, val: val})
	}
	return value{
		data: out,
		typ:  &t,
	}, nil
}

func (s *session) coerceNamed(ctx context.Context, v value, t plug.TypeExpr) (value, error) {
	typ := s.types[t.Name]
	if typ == nil {
		return value{}, fmt.Errorf("unknown schema type %q", t.Name)
	}
	if v.typ != nil && v.typ.Kind == plug.TypeExprNamed && v.typ.String() != t.String() {
		return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
	}
	if typ.Kind == plug.TypeNewtype {
		v, err := s.coerce(ctx, v, plugimpl.PrimitiveType(typ.Underlying))
		if err != nil {
			return value{}, err
		}
		v.typ = &t
		return v, nil
	}
	r, ok := v.data.(*record)
	if !ok {
		return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
	}
	env := plugimpl.TypeParamEnv(typ, t.TypeArgs)
	for _, ctor := range typ.Constructors {
		if r.ctor != ctor.Name && !(r.ctor == "" && len(typ.Constructors) == 1) {
			continue
		}
		fields := plugimpl.SubstituteFields(ctor.Fields, env)
		out := &record{ctor: ctor.Name}
		for _, f := range r.fields {
			if !slices.ContainsFunc(fields, func(want plug.Field) bool {
				return f.name == want.Name
			}) {
				return value{}, fmt.Errorf("%s: unknown field %q", t.Name, f.name)
			}
		}
		for _, f := range fields {
			x, found := r.lookup(f.Name)
			if !found && !f.Type.Optional {
				return value{}, fmt.Errorf("%s: missing field %q", t.Name, f.Name)
			}
			x, err := s.coerce(ctx, x, f.Type)
			if err != nil {
				return value{}, fmt.Errorf("%s: %w", f.Name, err)
			}
			out.fields = append(out.fields, field{
				name:  f.Name,
				value: x,
			})
		}
		return value{
			data: out,
			typ:  &t,
		}, nil
	}
	return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
}

func coercePrimitive(v value, t plug.TypeExpr) (value, error) {
	bad := func() (value, error) {
		return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
	}
	switch t.Name {
	case "void":
		if v.data != nil {
			return bad()
		}
	case "bool":
		if _, ok := v.data.(bool); !ok {
			return bad()
		}
	case "string":
		if _, ok := v.data.(string); !ok {
			return bad()
		}
	case "bytes":
		if _, ok := v.data.([]byte); !ok {
			return bad()
		}
	case "time":
		switch x := v.data.(type) {
		case time.Time:
			v.data = x.UTC()
		case string:
			parsed, err := time.Parse(time.RFC3339Nano, x)
			if err != nil {
				return value{}, fmt.Errorf("invalid time %q: %w", x, err)
			}
			v.data = parsed.UTC()
		default:
			return bad()
		}
	case "f64":
		f, ok := number(v)
		if !ok || math.IsInf(f, 0) {
			return bad()
		}
		v.data = f
	case "i32", "i64", "u32", "u64":
		n, ok := v.data.(*big.Int)
		if !ok {
			return bad()
		}
		valid := false
		switch t.Name {
		case "i32":
			valid = n.IsInt64() && n.Int64() >= math.MinInt32 && n.Int64() <= math.MaxInt32
		case "i64":
			valid = n.IsInt64()
		case "u32":
			valid = n.IsUint64() && n.Uint64() <= math.MaxUint32
		case "u64":
			valid = n.IsUint64()
		}
		if !valid {
			return value{}, fmt.Errorf("integer %s is out of range for %s", n, t.Name)
		}
	default:
		return value{}, fmt.Errorf("unsupported schema type %q", t.Name)
	}
	v.typ = &t
	return v, nil
}

func (s *session) coerceFields(ctx context.Context, fields []plug.Field, args []value) (*record, error) {
	r := &record{}
	for i, f := range fields {
		v, err := s.coerce(ctx, args[i], f.Type)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		r.fields = append(r.fields, field{
			name:  f.Name,
			value: v,
		})
	}
	return r, nil
}

// codec delegates scalar validation and allocation limits to Plug.
func (s *session) codec(t plug.TypeExpr) plugimpl.Codec[value] {
	var c plugimpl.Codec[value]
	switch {
	case t.Optional:
		inner := t
		inner.Optional = false
		optional := plugimpl.OptionalCodec(s.codec(inner))
		c = plugimpl.Codec[value]{
			Encode: func(e *plugimpl.Encoder, v value) {
				if v.data == nil {
					optional.Encode(e, plugimpl.None[value]())
				} else {
					optional.Encode(e, plugimpl.Some(v))
				}
			},
			Decode: func(d *plugimpl.Decoder) value {
				v, _ := optional.Decode(d).Value()
				return v
			},
		}
	case t.Kind == plug.TypeExprList:
		list := plugimpl.ListCodec(s.codec(*t.Element))
		c = plugimpl.Codec[value]{
			Encode: func(e *plugimpl.Encoder, v value) { list.Encode(e, v.data.([]value)) },
			Decode: func(d *plugimpl.Decoder) value {
				if !plugimpl.Reserve[[]value](d, 1) {
					return value{}
				}
				return value{
					data: list.Decode(d),
				}
			},
		}
	case t.Kind == plug.TypeExprMap:
		c = s.mapCodec(*t.Key, *t.Value)
	case t.Kind == plug.TypeExprNamed:
		typ := s.types[t.Name]
		if typ.Kind == plug.TypeNewtype {
			c = s.codec(plugimpl.PrimitiveType(typ.Underlying))
			break
		}

		type ctorCodec struct {
			name  string
			id    uint32
			codec plugimpl.Codec[value]
		}
		env := plugimpl.TypeParamEnv(typ, t.TypeArgs)
		byName := make(map[string]ctorCodec, len(typ.Constructors))
		byID := make(map[uint32]ctorCodec, len(typ.Constructors))
		for _, ctor := range typ.Constructors {
			cc := ctorCodec{
				name:  ctor.Name,
				id:    ctor.ID,
				codec: s.fieldsCodec(plugimpl.SubstituteFields(ctor.Fields, env)),
			}
			byName[ctor.Name] = cc
			byID[ctor.ID] = cc
		}
		c = plugimpl.Codec[value]{
			Encode: func(e *plugimpl.Encoder, v value) {
				r := v.data.(*record)
				cc, ok := byName[r.ctor]
				if !ok {
					e.Fail(fmt.Errorf("unknown %s constructor %q", typ.Name, r.ctor))
					return
				}
				var mark int
				if typ.Kind == plug.TypeSum {
					mark = e.BeginSum(cc.id)
				} else {
					mark = e.BeginRecord()
				}
				cc.codec.Encode(e, v)
				e.EndValue(mark)
			},
			Decode: func(d *plugimpl.Decoder) value {
				var (
					id   uint32
					mark int
				)
				if typ.Kind == plug.TypeSum {
					id, mark = d.BeginSum()
				} else {
					mark = d.BeginRecord()
					id = typ.Constructors[0].ID
				}
				cc, ok := byID[id]
				if !ok {
					d.UnknownConstructor(typ.Name, id)
					return value{}
				}
				v := cc.codec.Decode(d)
				if d.Err() != nil {
					return value{}
				}
				v.data.(*record).ctor = cc.name
				d.FinishValue(mark)
				return v
			},
		}
	default:
		c = scalarCodec(t.Name)
	}

	decode := c.Decode
	c.Decode = func(d *plugimpl.Decoder) value {
		v := decode(d)
		v.typ = &t
		return v
	}
	return c
}

func (s *session) mapCodec(keyType, valType plug.TypeExpr) plugimpl.Codec[value] {
	valCodec := s.codec(valType)
	keyName := keyType.Name
	if keyType.Kind == plug.TypeExprNamed {
		if typ := s.types[keyName]; typ != nil && typ.Kind == plug.TypeNewtype {
			keyName = typ.Underlying
		}
	}
	switch keyName {
	case "i32":
		return typedMapCodec(
			plugimpl.I32Codec, valCodec,
			func(v value) int32 { return int32(v.data.(*big.Int).Int64()) },
			func(k int32) value { return integer(int64(k)) },
			keyType,
		)
	case "i64":
		return typedMapCodec(
			plugimpl.I64Codec, valCodec,
			func(v value) int64 { return v.data.(*big.Int).Int64() },
			func(k int64) value { return integer(k) },
			keyType,
		)
	case "u32":
		return typedMapCodec(
			plugimpl.U32Codec, valCodec,
			func(v value) uint32 { return uint32(v.data.(*big.Int).Uint64()) },
			func(k uint32) value { return integer(int64(k)) },
			keyType,
		)
	case "u64":
		return typedMapCodec(
			plugimpl.U64Codec, valCodec,
			func(v value) uint64 { return v.data.(*big.Int).Uint64() },
			func(k uint64) value { return value{data: new(big.Int).SetUint64(k)} },
			keyType,
		)
	default:
		return typedMapCodec(
			plugimpl.StringCodec, valCodec,
			func(v value) string { return v.data.(string) },
			func(k string) value { return value{data: k} },
			keyType,
		)
	}
}

func typedMapCodec[K cmp.Ordered](
	keyCodec plugimpl.Codec[K],
	valCodec plugimpl.Codec[value],
	toKey func(value) K,
	fromKey func(K) value,
	keyType plug.TypeExpr,
) plugimpl.Codec[value] {
	mc := plugimpl.MapCodec(keyCodec, valCodec)
	return plugimpl.Codec[value]{
		Encode: func(e *plugimpl.Encoder, v value) {
			mv := v.data.(*mapValue)
			m := make(map[K]value, len(mv.entries))
			for _, entry := range mv.entries {
				m[toKey(entry.key)] = entry.val
			}
			mc.Encode(e, m)
		},
		Decode: func(d *plugimpl.Decoder) value {
			m := mc.Decode(d)
			if d.Err() != nil {
				return value{}
			}
			if !plugimpl.Reserve[mapValue](d, 1) || !plugimpl.Reserve[mapEntry](d, len(m)) {
				return value{}
			}
			mv := &mapValue{entries: make([]mapEntry, 0, len(m))}
			for _, k := range slices.Sorted(maps.Keys(m)) {
				kv := fromKey(k)
				kv.typ = &keyType
				mv.entries = append(mv.entries, mapEntry{
					key: kv,
					val: m[k],
				})
			}
			return value{data: mv}
		},
	}
}

func scalarCodec(name string) plugimpl.Codec[value] {
	return plugimpl.Codec[value]{
		Encode: func(e *plugimpl.Encoder, v value) {
			switch name {
			case "void":
			case "bool":
				e.Bool(v.data.(bool))
			case "string":
				e.String(v.data.(string))
			case "bytes":
				e.Bytes(v.data.([]byte))
			case "time":
				e.Time(v.data.(time.Time))
			case "f64":
				e.F64(v.data.(float64))
			case "i32":
				e.I32(int32(v.data.(*big.Int).Int64()))
			case "i64":
				e.I64(v.data.(*big.Int).Int64())
			case "u32":
				e.U32(uint32(v.data.(*big.Int).Uint64()))
			case "u64":
				e.U64(v.data.(*big.Int).Uint64())
			}
		},
		Decode: func(d *plugimpl.Decoder) value {
			var v value
			switch name {
			case "string":
				if !plugimpl.Reserve[string](d, 1) {
					return v
				}
			case "bytes":
				if !plugimpl.Reserve[[]byte](d, 1) {
					return v
				}
			case "time":
				if !plugimpl.Reserve[time.Time](d, 1) {
					return v
				}
			case "f64":
				if !plugimpl.Reserve[float64](d, 1) {
					return v
				}
			case "i32", "i64", "u32", "u64":
				if !plugimpl.Reserve[big.Int](d, 1) || !plugimpl.Reserve[uint64](d, 1) {
					return v
				}
			}

			switch name {
			case "bool":
				v.data = d.Bool()
			case "string":
				v.data = d.String()
			case "bytes":
				v.data = d.Bytes()
			case "time":
				v.data = d.Time()
			case "f64":
				v.data = d.F64()
			case "i32":
				return integer(int64(d.I32()))
			case "i64":
				return integer(d.I64())
			case "u32":
				return integer(int64(d.U32()))
			case "u64":
				v.data = new(big.Int).SetUint64(d.U64())
			}
			return v
		},
	}
}

func (s *session) fieldsCodec(fields []plug.Field) plugimpl.Codec[value] {
	codecs := make([]plugimpl.Codec[value], len(fields))
	for i, f := range fields {
		codecs[i] = s.codec(f.Type)
	}

	return plugimpl.Codec[value]{
		Encode: func(e *plugimpl.Encoder, v value) {
			r := v.data.(*record)
			last := encodedFieldCount(fields, r)
			for i, f := range fields[:last] {
				x, _ := r.lookup(f.Name)
				codecs[i].Encode(e, x)
			}
		},
		Decode: func(d *plugimpl.Decoder) value {
			if !plugimpl.Reserve[record](d, 1) || !plugimpl.Reserve[field](d, len(fields)) {
				return value{}
			}
			r := &record{
				fields: make([]field, 0, len(fields)),
			}
			for i, f := range fields {
				r.fields = append(r.fields, field{
					name:  f.Name,
					value: codecs[i].Decode(d),
				})
				if d.Err() != nil {
					return value{}
				}
			}
			return value{
				data: r,
			}
		},
	}
}

func encodedFieldCount(fields []plug.Field, r *record) int {
	last := len(fields)
	for last > 0 && fields[last-1].Type.Optional {
		x, _ := r.lookup(fields[last-1].Name)
		if x.data != nil {
			break
		}
		last--
	}
	return last
}

type appError struct {
	value value
}

func (e *appError) Error() string { return format(e.value, 0) }

func (s *session) errorCodec(name string) plugimpl.ErrorCodec {
	type errCtor struct {
		name  string
		codec plugimpl.Codec[value]
	}
	var byID map[uint32]errCtor
	if typ := s.types[name]; typ != nil {
		byID = make(map[uint32]errCtor, len(typ.Constructors))
		for _, ctor := range typ.Constructors {
			byID[ctor.ID] = errCtor{
				name:  ctor.Name,
				codec: s.fieldsCodec(ctor.Fields),
			}
		}
	}
	return plugimpl.ErrorCodec{
		Decode: func(d *plugimpl.Decoder, id uint32) error {
			ec, ok := byID[id]
			if !ok {
				d.UnknownConstructor(name, id)
				return nil
			}
			v := ec.codec.Decode(d)
			if !plugimpl.Reserve[appError](d, 1) || !plugimpl.Reserve[plug.TypeExpr](d, 1) {
				return nil
			}
			v.data.(*record).ctor = ec.name
			v.typ = &plug.TypeExpr{
				Kind: plug.TypeExprNamed,
				Name: name,
			}
			d.IgnoreRemaining()
			return &appError{
				value: v,
			}
		},
	}
}
