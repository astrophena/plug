// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package purl

import (
	"context"
	encbin "encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"text/scanner"
	"time"

	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugimpl"
)

type pathOp struct {
	wire  plug.PathSegment
	field string
	index value // List index or map key.
}

type promise struct {
	batch *planBatch
	step  int
	path  []pathOp
}

func (p *promise) extend(op pathOp, typ *plug.TypeExpr) value {
	next := *p
	next.path = append(slices.Clone(p.path), op)
	return value{data: &next, typ: typ}
}

type deferredUnary struct {
	pos scanner.Position
	op  string
	x   value
}

type deferredBinary struct {
	pos scanner.Position
	op  string
	x   value
	y   value
}

func (p *promise) wirePath() []plug.PathSegment {
	if len(p.path) == 0 {
		return nil
	}
	out := make([]plug.PathSegment, len(p.path))
	for i, op := range p.path {
		out[i] = op.wire
	}
	return out
}

type planStep struct {
	pos          scanner.Position
	rpc          plugimpl.RPC[value, value]
	req          *record // Concrete request for a single-step batch.
	ops          []plug.PipelineOp
	deps         []int
	wantResponse bool

	result  value
	err     error
	skipped bool
}

type planBatch struct {
	steps    []*planStep
	bindings map[*binding]value
	done     bool
	flushErr error
}

type pipelinePlan struct {
	s     *session
	batch *planBatch
	trace *execTrace
}

func newPlanBatch() *planBatch {
	return &planBatch{
		bindings: make(map[*binding]value),
	}
}

func (s *session) ensureConnected(ctx context.Context) error {
	if s.dial != nil && s.client != nil && s.client.Err() != nil {
		return s.reconnect(ctx)
	}
	return nil
}

func containsPromise(v value) bool {
	switch x := v.data.(type) {
	case *promise, *deferredUnary, *deferredBinary:
		return true
	case []value:
		return slices.ContainsFunc(x, containsPromise)
	case *record:
		for _, f := range x.fields {
			if containsPromise(f.value) {
				return true
			}
		}
	case *mapValue:
		for _, e := range x.entries {
			if containsPromise(e.key) || containsPromise(e.val) {
				return true
			}
		}
	}
	return false
}

func markBatchWanted(batch *planBatch, v value) {
	switch x := v.data.(type) {
	case *promise:
		if x.batch == batch {
			batch.steps[x.step].wantResponse = true
		}
	case *deferredUnary:
		markBatchWanted(batch, x.x)
	case *deferredBinary:
		markBatchWanted(batch, x.x)
		markBatchWanted(batch, x.y)
	case []value:
		for _, item := range x {
			markBatchWanted(batch, item)
		}
	case *record:
		for _, f := range x.fields {
			markBatchWanted(batch, f.value)
		}
	case *mapValue:
		for _, e := range x.entries {
			markBatchWanted(batch, e.key)
			markBatchWanted(batch, e.val)
		}
	}
}

// resolve runs pending calls before a local operation needs their values.
func (s *session) resolve(ctx context.Context, v value) (value, error) {
	if !containsPromise(v) {
		return v, nil
	}
	if s.plan != nil {
		if err := s.plan.flush(ctx, true); err != nil {
			return value{}, err
		}
	}
	out, _, err := materialize(v)
	return out, err
}

func (s *session) resolveAll(ctx context.Context, vs []value) ([]value, error) {
	if !slices.ContainsFunc(vs, containsPromise) {
		return vs, nil
	}
	if s.plan != nil {
		if err := s.plan.flush(ctx, true); err != nil {
			return nil, err
		}
	}
	out, _, err := materializeValues(vs)
	return out, err
}

func materializeValues(vs []value) ([]value, bool, error) {
	var out []value
	for i, v := range vs {
		m, changed, err := materialize(v)
		if err != nil {
			return nil, false, err
		}
		if changed {
			if out == nil {
				out = slices.Clone(vs)
			}
			out[i] = m
		}
	}
	if out == nil {
		return vs, false, nil
	}
	return out, true, nil
}

// finish requests only the results needed by the statement or a binding.
func (p *pipelinePlan) finish(ctx context.Context, v value) (value, error) {
	if len(p.batch.steps) > 0 {
		markBatchWanted(p.batch, v)
		if err := p.flush(ctx, false); err != nil {
			return value{}, err
		}
	}
	return materializeValue(v)
}

func (p *pipelinePlan) flush(ctx context.Context, keepAll bool) error {
	batch := p.batch
	if len(batch.steps) == 0 {
		return nil
	}
	p.batch = newPlanBatch()

	// Mid-statement, sibling expressions may still need any of the results.
	if keepAll {
		for _, step := range batch.steps {
			step.wantResponse = true
		}
	}

	batch.flushErr = p.runBatch(ctx, batch)
	batch.done = true
	for b, planned := range batch.bindings {
		v, err := materializeValue(planned)
		*b = binding{done: true, value: v, err: err}
	}
	return batch.flushErr
}

func (p *pipelinePlan) runBatch(ctx context.Context, batch *planBatch) error {
	if err := p.s.ensureConnected(ctx); err != nil {
		return err
	}

	if len(batch.steps) == 1 && batch.steps[0].req != nil {
		step := batch.steps[0]
		v, err := p.s.call(ctx, step.rpc, step.req)
		step.result = v
		step.err = wrapStepPos(step.pos, err)
		if err != nil && isConnectionOrCancelErr(ctx, step.err) {
			return step.err
		}
		return nil
	}

	started := time.Now()
	pipe := p.s.client.Pipeline()
	promises := make([]*plug.Promise[value], len(batch.steps))
	for i, step := range batch.steps {
		pr := pipe.CallOps(step.rpc, step.ops)
		if !step.wantResponse {
			pr.SuppressResponse()
		}
		promises[i] = pr
	}

	err := pipe.Do(ctx)
	dur := time.Since(started)
	if err != nil {
		if p.trace != nil {
			p.trace.recordPipeline(dur, batch.steps, err)
		}
		return err
	}

	// Dependencies precede their consumers, so their errors already carry
	// the original source position.
	for i, pr := range promises {
		step := batch.steps[i]
		v, err := pr.Value()
		step.result = v
		if re, ok := errors.AsType[*plug.RemoteError](err); ok {
			switch re.Code {
			case plug.ErrorDependencyFailed:
				step.skipped = true
				for _, dep := range step.deps {
					if cause := batch.steps[dep].err; cause != nil {
						err = cause
						break
					}
				}
			case plug.ErrorPipeline:
				err = errors.New(re.Message)
			}
		}
		step.err = wrapStepPos(step.pos, err)
	}
	if p.trace != nil {
		p.trace.recordPipeline(dur, batch.steps, nil)
	}
	return nil
}

func wrapStepPos(pos scanner.Position, err error) error {
	if err == nil || pos.Line == 0 {
		return err
	}
	if _, ok := errors.AsType[*evalError](err); ok {
		return err
	}
	return &evalError{
		pos: pos,
		err: err,
	}
}

func isConnectionOrCancelErr(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, plug.ErrClientClosed)
}

func materializeValue(v value) (value, error) {
	if !containsPromise(v) {
		return v, nil
	}
	out, _, err := materialize(v)
	return out, err
}

// materialize reports whether it replaced a promise or deferred expression.
// Values are immutable, so only containers on a changed path need a copy.
func materialize(v value) (value, bool, error) {
	switch x := v.data.(type) {
	case *promise:
		if !x.batch.done {
			return value{}, false, errors.New("internal: unresolved promise")
		}
		if x.batch.flushErr != nil {
			return value{}, false, x.batch.flushErr
		}
		out := x.batch.steps[x.step]
		if out.err != nil {
			return value{}, false, out.err
		}
		res, err := applyPath(out.result, x.path)
		return res, true, err
	case *deferredUnary:
		val, _, err := materialize(x.x)
		if err != nil {
			return value{}, false, err
		}
		res, err := applyUnary(x.op, val)
		if err != nil {
			return value{}, false, wrapStepPos(x.pos, err)
		}
		return res, true, nil
	case *deferredBinary:
		left, _, err := materialize(x.x)
		if err != nil {
			return value{}, false, err
		}
		right, _, err := materialize(x.y)
		if err != nil {
			return value{}, false, err
		}
		res, err := binary(x.op, left, right)
		if err != nil {
			return value{}, false, wrapStepPos(x.pos, err)
		}
		return res, true, nil
	case []value:
		out, changed, err := materializeValues(x)
		if err != nil {
			return value{}, false, err
		}
		if changed {
			return value{data: out, typ: v.typ}, true, nil
		}
	case *record:
		var fields []field
		for i, f := range x.fields {
			m, changed, err := materialize(f.value)
			if err != nil {
				return value{}, false, err
			}
			if changed {
				if fields == nil {
					fields = slices.Clone(x.fields)
				}
				fields[i].value = m
			}
		}
		if fields != nil {
			return value{data: &record{ctor: x.ctor, fields: fields}, typ: v.typ}, true, nil
		}
	case *mapValue:
		entries := x.entries
		var copied, keysChanged bool
		for i, e := range x.entries {
			k, keyChanged, err := materialize(e.key)
			if err != nil {
				return value{}, false, err
			}
			// A resolved key may also collide with a later concrete key.
			keysChanged = keysChanged || keyChanged
			if keysChanged {
				prev := mapValue{entries: entries[:i]}
				if _, dup := prev.lookup(k); dup {
					return value{}, false, fmt.Errorf("duplicate map key %s", format(k, 0))
				}
			}
			val, valChanged, err := materialize(e.val)
			if err != nil {
				return value{}, false, err
			}
			if keyChanged || valChanged {
				if !copied {
					entries = slices.Clone(x.entries)
					copied = true
				}
				entries[i] = mapEntry{key: k, val: val}
			}
		}
		if copied {
			return value{data: &mapValue{entries: entries}, typ: v.typ}, true, nil
		}
	}
	return v, false, nil
}

func applyPath(v value, path []pathOp) (value, error) {
	for _, op := range path {
		var err error
		if op.field != "" {
			v, err = selectField(v, op.field)
		} else {
			v, err = evalIndexConcrete(v, op.index)
		}
		if err != nil {
			return value{}, err
		}
	}
	return v, nil
}

func (s *session) selectPromise(p *promise, typ *plug.TypeExpr, name string) (value, error) {
	if p.batch.done {
		v, err := materializeValue(value{data: p})
		if err != nil {
			return value{}, err
		}
		return selectField(v, name)
	}

	op := pathOp{wire: plug.FieldPath(name), field: name}
	if typ == nil {
		return p.extend(op, nil), nil
	}
	t := s.types[typ.Name]
	if typ.Kind != plug.TypeExprNamed || t == nil || (t.Kind != plug.TypeRecord && t.Kind != plug.TypeSum) {
		return value{}, fmt.Errorf("%s has no field %q", typ, name)
	}

	env := plugimpl.TypeParamEnv(t, typ.TypeArgs)
	var fieldType *plug.TypeExpr
	for _, ctor := range t.Constructors {
		for _, f := range ctor.Fields {
			if f.Name != name {
				continue
			}
			ft := plugimpl.SubstituteTypeExpr(f.Type, env)
			if fieldType != nil && fieldType.String() != ft.String() {
				// Only the returned constructor can tell us this field's type.
				return p.extend(op, nil), nil
			}
			fieldType = &ft
		}
	}
	if fieldType == nil {
		return value{}, fmt.Errorf("%s has no field %q", typ, name)
	}
	return p.extend(op, fieldType), nil
}

func (s *session) indexPromise(ctx context.Context, p *promise, typ *plug.TypeExpr, idx value) (value, error) {
	idx, err := s.resolve(ctx, idx)
	if err != nil {
		return value{}, err
	}
	if p.batch.done || typ == nil {
		if !p.batch.done {
			if err := s.plan.flush(ctx, true); err != nil {
				return value{}, err
			}
		}
		v, err := materializeValue(value{data: p})
		if err != nil {
			return value{}, err
		}
		return evalIndexConcrete(v, idx)
	}

	switch typ.Kind {
	case plug.TypeExprNamed:
		t := s.types[typ.Name]
		key, ok := idx.data.(string)
		if !ok || t == nil || (t.Kind != plug.TypeRecord && t.Kind != plug.TypeSum) {
			return value{}, fmt.Errorf("cannot index %s", typ)
		}
		return s.selectPromise(p, typ, key)

	case plug.TypeExprList:
		n, ok := idx.data.(*big.Int)
		if !ok || !n.IsUint64() || n.Uint64() > math.MaxUint32 {
			return value{}, fmt.Errorf("list index out of range")
		}
		return p.extend(pathOp{
			wire:  plug.IndexPath(uint32(n.Uint64())),
			index: idx,
		}, typ.Element), nil

	case plug.TypeExprMap:
		key, err := s.coerce(ctx, idx, *typ.Key)
		if err != nil {
			return value{}, fmt.Errorf("no key %s", format(idx, 0))
		}
		data, err := plugimpl.Encode(s.codec(*typ.Key), key, s.client.Limits().MaxListElements)
		if err != nil {
			return value{}, err
		}
		return p.extend(pathOp{
			wire:  plug.MapKeyPath(data),
			index: key,
		}, typ.Value), nil
	default:
		return value{}, fmt.Errorf("cannot index %s", typ)
	}
}

// planCall adds a call to the current batch.
func (s *session) planCall(ctx context.Context, info plug.Method, rpc plugimpl.RPC[value, value], args []value) (value, error) {
	if uint64(len(s.plan.batch.steps)) >= uint64(s.client.Limits().MaxPipelineSteps) {
		if err := s.plan.flush(ctx, true); err != nil {
			return value{}, err
		}
	}

	r, err := s.coerceFields(ctx, info.Fields, args)
	if err != nil {
		return value{}, err
	}

	b := &opsBuilder{
		s:               s,
		batch:           s.plan.batch,
		maxListElements: s.client.Limits().MaxListElements,
	}
	if err := b.fields(info.Fields, r); err != nil {
		return value{}, err
	}
	b.flushLit()

	stepIdx := len(s.plan.batch.steps)
	var directReq *record
	if stepIdx == 0 && !containsPromise(value{data: r}) {
		directReq = r
	}
	s.plan.batch.steps = append(s.plan.batch.steps, &planStep{
		pos:  s.callPos,
		rpc:  rpc,
		req:  directReq,
		ops:  b.ops,
		deps: b.deps,
	})

	respType := info.Response
	return value{
		data: &promise{
			batch: s.plan.batch,
			step:  stepIdx,
		},
		typ: &respType,
	}, nil
}

type opsBuilder struct {
	s               *session
	batch           *planBatch
	maxListElements uint32
	lit             []byte
	ops             []plug.PipelineOp
	deps            []int
}

func (b *opsBuilder) flushLit() {
	if len(b.lit) == 0 {
		return
	}
	b.ops = append(b.ops, plug.LiteralOp(b.lit))
	b.lit = nil
}

func (b *opsBuilder) fields(fields []plug.Field, r *record) error {
	last := encodedFieldCount(fields, r)
	for _, f := range fields[:last] {
		x, _ := r.lookup(f.Name)
		if err := b.value(x, f.Type); err != nil {
			return err
		}
	}
	return nil
}

func (b *opsBuilder) value(v value, t plug.TypeExpr) error {
	if p, ok := v.data.(*promise); ok {
		if p.batch != b.batch {
			// Already flushed in an earlier batch.
			concrete, err := materializeValue(v)
			if err != nil {
				return err
			}
			return b.value(concrete, t)
		}
		b.flushLit()
		if !slices.Contains(b.deps, p.step) {
			b.deps = append(b.deps, p.step)
		}
		b.ops = append(b.ops, plug.SpliceOp(p.step, p.wirePath(), t))
		return nil
	}

	if !containsPromise(v) {
		data, err := plugimpl.Encode(b.s.codec(t), v, b.maxListElements)
		if err != nil {
			return err
		}
		b.lit = append(b.lit, data...)
		return nil
	}

	if t.Optional {
		b.lit = append(b.lit, 1)
		inner := t
		inner.Optional = false
		return b.value(v, inner)
	}

	switch t.Kind {
	case plug.TypeExprList:
		xs := v.data.([]value)
		if uint64(len(xs)) > uint64(b.maxListElements) {
			return fmt.Errorf("plug: list has %d elements; maximum is %d", len(xs), b.maxListElements)
		}
		b.lit = encbin.AppendUvarint(b.lit, uint64(len(xs)))
		for _, item := range xs {
			if err := b.value(item, *t.Element); err != nil {
				return err
			}
		}
		return nil

	case plug.TypeExprMap:
		mv := v.data.(*mapValue)
		if uint64(len(mv.entries)) > uint64(b.maxListElements) {
			return fmt.Errorf("plug: map has %d entries; maximum is %d", len(mv.entries), b.maxListElements)
		}
		b.lit = encbin.AppendUvarint(b.lit, uint64(len(mv.entries)))
		for _, entry := range mv.entries {
			if err := b.value(entry.key, *t.Key); err != nil {
				return err
			}
			if err := b.value(entry.val, *t.Value); err != nil {
				return err
			}
		}
		return nil

	case plug.TypeExprNamed:
		typ := b.s.types[t.Name]
		if typ.Kind == plug.TypeNewtype {
			return b.value(v, plugimpl.PrimitiveType(typ.Underlying))
		}
		r := v.data.(*record)
		env := plugimpl.TypeParamEnv(typ, t.TypeArgs)
		for _, ctor := range typ.Constructors {
			if r.ctor != ctor.Name {
				continue
			}
			if typ.Kind == plug.TypeSum {
				b.lit = encbin.LittleEndian.AppendUint32(b.lit, ctor.ID)
			}
			b.flushLit()
			b.ops = append(b.ops, plug.BeginLengthOp())
			if err := b.fields(plugimpl.SubstituteFields(ctor.Fields, env), r); err != nil {
				return err
			}
			b.flushLit()
			b.ops = append(b.ops, plug.EndLengthOp())
			return nil
		}
		return fmt.Errorf("unknown %s constructor %q", typ.Name, r.ctor)
	}
	return fmt.Errorf("cannot encode promised %s", t)
}
