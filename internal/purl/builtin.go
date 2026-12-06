// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package purl

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var builtins = sync.OnceValue(initBuiltins)

func initBuiltins() map[string]*function {
	funcs := make(map[string]*function)
	add := func(name string, params []string, doc string, invoke func(context.Context, []value) (value, error)) {
		funcs[name] = &function{
			name:   name,
			params: params,
			doc:    doc,
			invoke: invoke,
		}
	}
	addSession := func(name string, params []string, doc string, invoke func(context.Context, *session, []value) (value, error)) {
		funcs[name] = &function{
			name:          name,
			params:        params,
			doc:           doc,
			invoke:        func(ctx context.Context, args []value) (value, error) { return invoke(ctx, nil, args) },
			invokeSession: invoke,
		}
	}

	for name, doc := range map[string]string{
		"map":      "Apply fn to each item.",
		"filter":   "Keep items whose predicate is true.",
		"sortBy":   "Stable-sort items by their computed keys.",
		"find":     "First match, or nil; stop at the first match.",
		"any":      "Whether any item matches; stop on true.",
		"all":      "Whether all items match; stop on false.",
		"uniqueBy": "Keep the first item for each equal key.",
		"groupBy":  "Group equal keys into {key, items} records in first-seen order.",
	} {
		addSession(name, []string{"items", "fn"}, doc, func(ctx context.Context, s *session, args []value) (value, error) {
			return builtinListOp(ctx, s, name, args)
		})
	}

	for name, match := range map[string]struct {
		test func(string, string) bool
		doc  string
	}{
		"contains":   {strings.Contains, "Case-sensitive substring match."},
		"startsWith": {strings.HasPrefix, "Case-sensitive prefix match."},
		"endsWith":   {strings.HasSuffix, "Case-sensitive suffix match."},
	} {
		add(name, []string{"text", "part"}, match.doc, func(_ context.Context, args []value) (value, error) {
			return builtinStringMatch(name, match.test, args)
		})
	}

	add("sum", []string{"items"}, "Sum numbers; empty lists yield 0.", builtinSum)
	add("age", []string{"timestamp"}, "Whole seconds since a time or RFC 3339 timestamp; future is negative.", builtinAge)
	add("assert", []string{"condition", "message"}, "Return nil on true; otherwise fail with message.", builtinAssert)
	addSession("take", []string{"items", "n"}, "First n items.", builtinTake)
	add("count", []string{"items"}, "Count items, entries, fields, bytes, or Unicode characters.", builtinCount)
	add("keys", []string{"value"}, "List record field names or map keys.", builtinKeys)
	add("parseJSON", []string{"text"}, "Parse JSON without losing integer precision.", builtinParseJSON)
	add("toJSON", []string{"value"}, "Encode a value as JSON.", builtinToJSON)
	add("bytes", []string{"text"}, "Encode a string as UTF-8 bytes.", builtinBytes)
	add("text", []string{"bytes"}, "Decode UTF-8 bytes into a string.", builtinText)
	add("time", []string{"text"}, "Parse an RFC 3339 timestamp.", builtinTime)
	add("now", nil, "Current UTC time.", builtinNow)
	return funcs
}

func resolveListArg(ctx context.Context, s *session, v value) (value, error) {
	switch v.data.(type) {
	case *promise, *deferredUnary, *deferredBinary:
		if s != nil {
			return s.resolve(ctx, v)
		}
	}
	return v, nil
}

func builtinListOp(ctx context.Context, s *session, name string, args []value) (value, error) {
	listVal, err := resolveListArg(ctx, s, args[0])
	if err != nil {
		return value{}, err
	}
	fnVal := args[1]
	if s != nil {
		fnVal, err = s.resolve(ctx, fnVal)
		if err != nil {
			return value{}, err
		}
	}
	xs, ok := listVal.data.([]value)
	if !ok {
		return value{}, fmt.Errorf("%s: expected a list", name)
	}
	fn, ok := fnVal.data.(*function)
	if !ok || len(fn.params) != 1 {
		return value{}, fmt.Errorf("%s: expected a function of one argument", name)
	}
	switch name {
	case "sortBy":
		return sortList(ctx, s, xs, fn)
	case "uniqueBy", "groupBy":
		return groupList(ctx, s, name, xs, fn)
	default:
		return walkList(ctx, s, name, xs, fn)
	}
}

func builtinStringMatch(name string, test func(string, string) bool, args []value) (value, error) {
	text, textOK := args[0].data.(string)
	part, partOK := args[1].data.(string)
	if !textOK || !partOK {
		return value{}, fmt.Errorf("%s: expected two strings", name)
	}
	return value{
		data: test(text, part),
	}, nil
}

func builtinSum(ctx context.Context, args []value) (value, error) {
	xs, ok := args[0].data.([]value)
	if !ok {
		return value{}, fmt.Errorf("sum: expected a list")
	}
	total := integer(0)
	for _, x := range xs {
		if err := ctx.Err(); err != nil {
			return value{}, err
		}
		if z, ok := total.data.(*big.Int); ok {
			if n, ok := x.data.(*big.Int); ok {
				z.Add(z, n)
				continue
			}
		}
		if _, ok := number(x); !ok {
			return value{}, fmt.Errorf("sum: expected numbers")
		}
		var err error
		total, err = binary("+", total, x)
		if err != nil {
			return value{}, err
		}
	}
	return total, nil
}

func builtinAge(_ context.Context, args []value) (value, error) {
	var t time.Time
	switch x := args[0].data.(type) {
	case time.Time:
		t = x
	case string:
		parsed, err := time.Parse(time.RFC3339Nano, x)
		if err != nil {
			return value{}, fmt.Errorf("age: %w", err)
		}
		t = parsed
	default:
		return value{}, fmt.Errorf("age: expected a time or RFC 3339 timestamp string")
	}
	now := time.Now()
	seconds := now.Unix() - t.Unix()
	if seconds > 0 && now.Nanosecond() < t.Nanosecond() {
		seconds--
	} else if seconds < 0 && now.Nanosecond() > t.Nanosecond() {
		seconds++
	}
	return integer(seconds), nil
}

func builtinAssert(_ context.Context, args []value) (value, error) {
	condition, ok := args[0].data.(bool)
	if !ok {
		return value{}, fmt.Errorf("assert: expected a bool condition")
	}
	message, ok := args[1].data.(string)
	if !ok {
		return value{}, fmt.Errorf("assert: expected a string message")
	}
	if !condition {
		return value{}, fmt.Errorf("assert: %s", message)
	}
	return value{}, nil
}

func builtinTake(ctx context.Context, s *session, args []value) (value, error) {
	listVal, err := resolveListArg(ctx, s, args[0])
	if err != nil {
		return value{}, err
	}
	nVal := args[1]
	if s != nil {
		nVal, err = s.resolve(ctx, nVal)
		if err != nil {
			return value{}, err
		}
	}
	xs, ok := listVal.data.([]value)
	if !ok {
		return value{}, fmt.Errorf("take: expected a list")
	}
	n, ok := nVal.data.(*big.Int)
	if !ok || n.Sign() < 0 || !n.IsInt64() {
		return value{}, fmt.Errorf("take: expected a nonnegative integer")
	}
	return value{
		data: xs[:min(int64(len(xs)), n.Int64())],
	}, nil
}

func builtinCount(_ context.Context, args []value) (value, error) {
	switch x := args[0].data.(type) {
	case []value:
		return integer(int64(len(x))), nil
	case []byte:
		return integer(int64(len(x))), nil
	case string:
		return integer(int64(utf8.RuneCountInString(x))), nil
	case *mapValue:
		return integer(int64(len(x.entries))), nil
	case *record:
		return integer(int64(len(x.fields))), nil
	}
	return value{}, fmt.Errorf("count: expected a list, map, record, string, or bytes")
}

func builtinKeys(_ context.Context, args []value) (value, error) {
	switch x := args[0].data.(type) {
	case *record:
		out := make([]value, 0, len(x.fields))
		for _, f := range x.fields {
			out = append(out, value{
				data: f.name,
			})
		}
		return value{
			data: out,
		}, nil
	case *mapValue:
		out := make([]value, 0, len(x.entries))
		for _, e := range x.entries {
			out = append(out, e.key)
		}
		return value{
			data: out,
		}, nil
	}
	return value{}, fmt.Errorf("keys: expected a record or map")
}

func builtinParseJSON(_ context.Context, args []value) (value, error) {
	text, ok := args[0].data.(string)
	if !ok {
		return value{}, fmt.Errorf("parseJSON: expected a string")
	}
	d := jsontext.NewDecoder(strings.NewReader(text))
	v, err := readJSON(d, 0)
	if err != nil {
		return value{}, err
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return value{}, fmt.Errorf("parseJSON: trailing data")
	}
	return v, nil
}

func builtinToJSON(_ context.Context, args []value) (value, error) {
	text, err := marshalJSON(args[0])
	return value{
		data: text,
	}, err
}

func builtinBytes(_ context.Context, args []value) (value, error) {
	text, ok := args[0].data.(string)
	if !ok {
		return value{}, fmt.Errorf("bytes: expected a string")
	}
	return value{
		data: []byte(text),
	}, nil
}

func builtinText(_ context.Context, args []value) (value, error) {
	b, ok := args[0].data.([]byte)
	if !ok || !utf8.Valid(b) {
		return value{}, fmt.Errorf("text: expected UTF-8 bytes")
	}
	return value{
		data: string(b),
	}, nil
}

func builtinTime(_ context.Context, args []value) (value, error) {
	text, ok := args[0].data.(string)
	if !ok {
		return value{}, fmt.Errorf("time: expected an RFC 3339 timestamp string")
	}
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return value{}, fmt.Errorf("time: %w", err)
	}
	return value{
		data: t.UTC(),
	}, nil
}

func builtinNow(_ context.Context, _ []value) (value, error) {
	return value{
		data: time.Now().UTC(),
	}, nil
}

func walkList(ctx context.Context, s *session, name string, xs []value, fn *function) (value, error) {
	if name == "map" {
		out := make([]value, 0, len(xs))
		for _, x := range xs {
			if err := ctx.Err(); err != nil {
				return value{}, err
			}
			v, err := fn.call(ctx, s, []value{x})
			if err != nil {
				return value{}, err
			}
			out = append(out, v)
		}
		return value{data: out}, nil
	}

	if name == "filter" {
		preds := make([]value, len(xs))
		for i, x := range xs {
			if err := ctx.Err(); err != nil {
				return value{}, err
			}
			v, err := fn.call(ctx, s, []value{x})
			if err != nil {
				return value{}, err
			}
			preds[i] = v
		}
		if s != nil {
			var err error
			preds, err = s.resolveAll(ctx, preds)
			if err != nil {
				return value{}, err
			}
		}
		out := make([]value, 0, len(xs))
		for i, v := range preds {
			b, ok := v.data.(bool)
			if !ok {
				return value{}, fmt.Errorf("%s: predicate must return bool", name)
			}
			if b {
				out = append(out, xs[i])
			}
		}
		return value{data: out}, nil
	}

	// find, any, and all short-circuit; resolve each predicate before evaluating the next item.
	for _, x := range xs {
		if err := ctx.Err(); err != nil {
			return value{}, err
		}
		v, err := fn.call(ctx, s, []value{x})
		if err != nil {
			return value{}, err
		}
		if s != nil {
			v, err = s.resolve(ctx, v)
			if err != nil {
				return value{}, err
			}
		}
		b, ok := v.data.(bool)
		if !ok {
			return value{}, fmt.Errorf("%s: predicate must return bool", name)
		}
		if name == "find" && b {
			return x, nil
		}
		if name == "any" && b || name == "all" && !b {
			return v, nil
		}
	}

	if name == "find" {
		return value{}, nil
	}
	return value{
		data: name == "all",
	}, nil
}

func sortList(ctx context.Context, s *session, xs []value, fn *function) (value, error) {
	var (
		keys  = make([]value, len(xs))
		order = make([]int, len(xs))
	)
	for i, x := range xs {
		if err := ctx.Err(); err != nil {
			return value{}, err
		}
		v, err := fn.call(ctx, s, []value{x})
		if err != nil {
			return value{}, err
		}
		keys[i] = v
		order[i] = i
	}
	if s != nil {
		var err error
		keys, err = s.resolveAll(ctx, keys)
		if err != nil {
			return value{}, err
		}
	}

	var sortErr error
	slices.SortStableFunc(order, func(i, j int) int {
		cmp, err := compare(keys[i], keys[j])
		if err != nil {
			sortErr = err
		}
		return cmp
	})
	if sortErr != nil {
		return value{}, sortErr
	}

	out := make([]value, 0, len(xs))
	for _, i := range order {
		out = append(out, xs[i])
	}
	return value{
		data: out,
	}, nil
}

func groupList(ctx context.Context, s *session, name string, xs []value, fn *function) (value, error) {
	rawKeys := make([]value, len(xs))
	for i, x := range xs {
		if err := ctx.Err(); err != nil {
			return value{}, err
		}
		v, err := fn.call(ctx, s, []value{x})
		if err != nil {
			return value{}, err
		}
		rawKeys[i] = v
	}
	if s != nil {
		var err error
		rawKeys, err = s.resolveAll(ctx, rawKeys)
		if err != nil {
			return value{}, err
		}
	}

	var (
		group      = name == "groupBy"
		keys       = make([]value, 0, len(xs))
		unique     = make([]value, 0, len(xs))
		groups     [][]value
		scalarIdx  map[any]int
		composites []int
	)
	if group {
		groups = make([][]value, 0, len(xs))
	}

	for i, x := range xs {
		if err := ctx.Err(); err != nil {
			return value{}, err
		}
		v := rawKeys[i]
		if !equal(v, v) {
			return value{}, fmt.Errorf("%s: key must support equality", name)
		}

		at := -1
		key, scalar := groupKey(v)
		if scalar {
			if idx, ok := scalarIdx[key]; ok {
				at = idx
			}
		} else {
			for _, idx := range composites {
				if err := ctx.Err(); err != nil {
					return value{}, err
				}
				if equal(keys[idx], v) {
					at = idx
					break
				}
			}
		}

		if at < 0 {
			at = len(keys)
			keys = append(keys, v)
			if scalar {
				if scalarIdx == nil {
					scalarIdx = make(map[any]int, len(xs))
				}
				scalarIdx[key] = at
			} else {
				composites = append(composites, at)
			}
			if group {
				groups = append(groups, nil)
			} else {
				unique = append(unique, x)
			}
		}
		if group {
			groups[at] = append(groups[at], x)
		}
	}

	if !group {
		return value{
			data: unique,
		}, nil
	}

	out := make([]value, 0, len(keys))
	for i, key := range keys {
		out = append(out, value{
			data: &record{
				fields: []field{
					{
						name:  "key",
						value: key,
					},
					{
						name: "items",
						value: value{
							data: groups[i],
						},
					},
				},
			},
		})
	}
	return value{
		data: out,
	}, nil
}

type numKey string
type bytesKey string
type timeKey struct {
	sec  int64
	nsec int32
}

// groupKey shares numeric equality across scalar keys. Composites keep the scan.
func groupKey(v value) (any, bool) {
	switch x := v.data.(type) {
	case nil, bool, string:
		return v.data, true
	case []byte:
		return bytesKey(x), true
	case time.Time:
		return timeKey{sec: x.Unix(), nsec: int32(x.Nanosecond())}, true
	case *big.Int:
		if x.IsInt64() {
			return x.Int64(), true
		}
		return numKey(x.String()), true
	case float64:
		if x >= math.MinInt64 && x < math.MaxInt64 && x == math.Trunc(x) {
			return int64(x), true
		}
		if math.IsInf(x, 0) {
			return numKey(strconv.FormatFloat(x, 'g', -1, 64)), true
		}
		return numKey(new(big.Rat).SetFloat64(x).RatString()), true
	}
	return nil, false
}

func readJSON(d *jsontext.Decoder, depth int) (value, error) {
	if depth > maxDepth {
		return value{}, fmt.Errorf("JSON is too deeply nested")
	}
	tok, err := d.ReadToken()
	if err != nil {
		return value{}, err
	}
	switch tok.Kind() {
	case 'n':
		return value{}, nil
	case 't', 'f':
		return value{
			data: tok.Bool(),
		}, nil
	case '"':
		return value{
			data: tok.String(),
		}, nil
	case '0':
		raw := tok.String()
		if z, ok := new(big.Int).SetString(raw, 10); ok {
			return value{
				data: z,
			}, nil
		}
		f, err := strconv.ParseFloat(raw, 64)
		return value{
			data: f,
		}, err
	case '[':
		xs := make([]value, 0)
		for d.PeekKind() != ']' {
			v, err := readJSON(d, depth+1)
			if err != nil {
				return value{}, err
			}
			xs = append(xs, v)
		}
		_, err := d.ReadToken()
		return value{
			data: xs,
		}, err
	case '{':
		r := &record{}
		for d.PeekKind() != '}' {
			key, err := d.ReadToken()
			if err != nil {
				return value{}, err
			}
			name := key.String()
			v, err := readJSON(d, depth+1)
			if err != nil {
				return value{}, err
			}
			r.fields = append(r.fields, field{
				name:  name,
				value: v,
			})
		}
		_, err := d.ReadToken()
		return value{
			data: r,
		}, err
	default:
		return value{}, fmt.Errorf("unexpected JSON token %q", tok.Kind())
	}
}

func marshalJSON(v value) (string, error) {
	var b strings.Builder
	enc := jsontext.NewEncoder(&b, jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true), jsontext.AllowInvalidUTF8(true))
	if err := writeJSON(enc, v, 0); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func writeJSON(enc *jsontext.Encoder, v value, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("value is too deeply nested")
	}
	switch x := v.data.(type) {
	case nil:
		return enc.WriteToken(jsontext.Null)
	case bool:
		return enc.WriteToken(jsontext.Bool(x))
	case string:
		return enc.WriteToken(jsontext.String(x))
	case []byte:
		return enc.WriteToken(jsontext.String(base64.StdEncoding.EncodeToString(x)))
	case time.Time:
		return enc.WriteToken(jsontext.String(x.UTC().Format(time.RFC3339Nano)))
	case *big.Int:
		return enc.WriteValue(jsontext.Value(x.String()))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("cannot encode %v as JSON", x)
		}
		return enc.WriteToken(jsontext.Float(x))
	case []value:
		if err := enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
		for _, item := range x {
			if err := writeJSON(enc, item, depth+1); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndArray)
	case *mapValue:
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		for _, entry := range x.entries {
			var keyStr string
			switch k := entry.key.data.(type) {
			case string:
				keyStr = k
			case *big.Int:
				keyStr = k.String()
			default:
				return fmt.Errorf("cannot encode map key of type %s as JSON", typeName(entry.key))
			}
			if err := enc.WriteToken(jsontext.String(keyStr)); err != nil {
				return err
			}
			if err := writeJSON(enc, entry.val, depth+1); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	case *record:
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		if x.ctor != "" {
			if err := enc.WriteToken(jsontext.String("type")); err != nil {
				return err
			}
			if err := enc.WriteToken(jsontext.String(x.ctor)); err != nil {
				return err
			}
		}
		for _, f := range x.fields {
			if err := enc.WriteToken(jsontext.String(f.name)); err != nil {
				return err
			}
			if err := writeJSON(enc, f.value, depth+1); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	case *function:
		return fmt.Errorf("cannot encode a function as JSON")
	default:
		return fmt.Errorf("cannot encode %T as JSON", x)
	}
}
