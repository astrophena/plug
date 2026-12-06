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
	index int
	key   value
	kind  uint8
}

const (
	pathOpField uint8 = iota + 1
	pathOpIndex
	pathOpMapKey
)

type promise struct {
	batch   *planBatch
	step    int
	path    []pathOp
	typ     plug.TypeExpr
	hasType bool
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

type stepOutcome struct {
	value value
	err   error
	raw   error
}

type planStep struct {
	info         plug.Method
	pos          scanner.Position
	rpc          plugimpl.RPC[value, value]
	req          *record // non-nil when step has no splices; enables direct client.Call for single-step batches
	ops          []plug.PipelineOp
	deps         []int
	wantResponse bool
}

type planBatch struct {
	steps        []*planStep
	bindings     map[*binding]value
	bindingOrder []*binding
	done         bool
	outcomes     []stepOutcome
	flushErr     error
}

type pipelinePlan struct {
	s     *session
	batch *planBatch
	trace *execTrace
}

func newPipelinePlan(s *session, trace *execTrace) *pipelinePlan {
	return &pipelinePlan{
		s:     s,
		batch: newPlanBatch(),
		trace: trace,
	}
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

func (s *session) maxPipelineSteps() int {
	if s.client != nil {
		if n := int(s.client.Limits().MaxPipelineSteps); n > 0 {
			return n
		}
	}
	return int(plug.DefaultMaxPipelineSteps)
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

// resolve flushes any pending promises needed by v and materializes concrete values.
func (s *session) resolve(ctx context.Context, v value) (value, error) {
	if !containsPromise(v) {
		return v, nil
	}
	if s.plan != nil && len(s.plan.batch.steps) > 0 {
		// Mid-statement flush: retain all pending step results because sibling expressions
		// on the call stack may still reference them.
		if err := s.plan.flush(ctx, true); err != nil {
			return value{}, err
		}
	}
	return materializeValue(v)
}

// resolveAll flushes any pending promises referenced across vs in one round trip.
func (s *session) resolveAll(ctx context.Context, vs []value) ([]value, error) {
	if !slices.ContainsFunc(vs, containsPromise) {
		return vs, nil
	}
	if s.plan != nil && len(s.plan.batch.steps) > 0 {
		if err := s.plan.flush(ctx, true); err != nil {
			return nil, err
		}
	}
	out := make([]value, len(vs))
	for i, v := range vs {
		m, err := materializeValue(v)
		if err != nil {
			return nil, err
		}
		out[i] = m
	}
	return out, nil
}

// finish flushes the final statement batch, suppressing unreferenced intermediate responses.
func (p *pipelinePlan) finish(ctx context.Context, v value) (value, error) {
	if len(p.batch.steps) > 0 {
		markBatchWanted(p.batch, v)
		if err := p.flush(ctx, false); err != nil {
			return value{}, err
		}
	}
	if !containsPromise(v) {
		return v, nil
	}
	return materializeValue(v)
}

func (p *pipelinePlan) flush(ctx context.Context, keepAll bool) error {
	batch := p.batch
	if len(batch.steps) == 0 {
		return nil
	}
	// Replace the active batch immediately so any future work starts fresh.
	p.batch = newPlanBatch()

	if keepAll {
		for _, step := range batch.steps {
			step.wantResponse = true
		}
	}

	if err := p.s.ensureConnected(ctx); err != nil {
		p.failBatch(batch, err)
		return err
	}

	batch.outcomes = make([]stepOutcome, len(batch.steps))

	started := time.Now()
	if len(batch.steps) == 1 && batch.steps[0].req != nil {
		step := batch.steps[0]
		val, err := p.s.client.Call(ctx, step.rpc, value{data: step.req})
		dur := time.Since(started)
		if p.trace != nil {
			p.trace.recordRound(traceRound{
				pipelined: false,
				duration:  dur,
				steps: []traceStep{{
					method: step.info.Name,
					err:    err,
				}},
			})
		}
		if err != nil {
			err = wrapStepPos(step.pos, err)
			if isConnectionOrCancelErr(ctx, err) {
				p.failBatch(batch, err)
				return err
			}
		}
		batch.outcomes[0] = stepOutcome{value: val, err: err, raw: err}
		batch.done = true
		p.cacheBindings(batch)
		return nil
	}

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
			p.trace.recordRound(buildTraceRound(true, dur, batch.steps, nil, err))
		}
		p.failBatch(batch, err)
		return err
	}

	for i, pr := range promises {
		v, stepErr := pr.Value()
		batch.outcomes[i] = stepOutcome{
			value: v,
			err:   stepErr,
			raw:   stepErr,
		}
	}
	// Recover root-cause errors for steps skipped due to ErrorDependencyFailed.
	for i, step := range batch.steps {
		if isDependencyFailedErr(batch.outcomes[i].err) {
			for _, dep := range step.deps {
				if batch.outcomes[dep].err != nil {
					batch.outcomes[i].err = batch.outcomes[dep].err
					break
				}
			}
		}
		// Unwrap non-fatal ErrorPipeline into its clean runtime message.
		if re, ok := errors.AsType[*plug.RemoteError](batch.outcomes[i].err); ok && re.Code == plug.ErrorPipeline {
			batch.outcomes[i].err = errors.New(re.Message)
		}
		if batch.outcomes[i].err != nil {
			batch.outcomes[i].err = wrapStepPos(step.pos, batch.outcomes[i].err)
		}
	}
	if p.trace != nil {
		p.trace.recordRound(buildTraceRound(true, dur, batch.steps, batch.outcomes, nil))
	}

	batch.done = true
	p.cacheBindings(batch)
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
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return errors.Is(err, plug.ErrClientClosed)
}

func isDependencyFailedErr(err error) bool {
	re, ok := errors.AsType[*plug.RemoteError](err)
	return ok && re.Code == plug.ErrorDependencyFailed
}

func (p *pipelinePlan) failBatch(batch *planBatch, err error) {
	batch.done = true
	batch.flushErr = err
	for i := range batch.outcomes {
		if batch.outcomes[i].err == nil {
			batch.outcomes[i].err = err
		}
	}
	p.cacheBindings(batch)
}

func (p *pipelinePlan) cacheBindings(batch *planBatch) {
	for _, b := range batch.bindingOrder {
		if b.done {
			continue
		}
		planned := batch.bindings[b]
		val, err := materializeValue(planned)
		b.value = val
		b.err = err
		b.done = true
		b.env = nil
		b.x = expr{}
	}
}

func materializeValue(v value) (value, error) {
	switch x := v.data.(type) {
	case *promise:
		if !x.batch.done {
			return value{}, errors.New("internal: unresolved promise")
		}
		if x.batch.flushErr != nil {
			return value{}, x.batch.flushErr
		}
		out := x.batch.outcomes[x.step]
		if out.err != nil {
			return value{}, out.err
		}
		return applyPath(out.value, x.path)
	case *deferredUnary:
		val, err := materializeValue(x.x)
		if err != nil {
			return value{}, err
		}
		res, err := applyUnary(x.op, val)
		if err != nil {
			return value{}, wrapStepPos(x.pos, err)
		}
		return res, nil
	case *deferredBinary:
		left, err := materializeValue(x.x)
		if err != nil {
			return value{}, err
		}
		right, err := materializeValue(x.y)
		if err != nil {
			return value{}, err
		}
		res, err := binary(x.op, left, right)
		if err != nil {
			return value{}, wrapStepPos(x.pos, err)
		}
		return res, nil
	case []value:
		if !containsPromise(v) {
			return v, nil
		}
		out := make([]value, len(x))
		for i, item := range x {
			m, err := materializeValue(item)
			if err != nil {
				return value{}, err
			}
			out[i] = m
		}
		return value{data: out, typ: v.typ}, nil
	case *record:
		if !containsPromise(v) {
			return v, nil
		}
		out := &record{
			ctor:   x.ctor,
			fields: make([]field, len(x.fields)),
		}
		for i, f := range x.fields {
			m, err := materializeValue(f.value)
			if err != nil {
				return value{}, err
			}
			out.fields[i] = field{name: f.name, value: m}
		}
		return value{data: out, typ: v.typ}, nil
	case *mapValue:
		if !containsPromise(v) {
			return v, nil
		}
		out := &mapValue{
			entries: make([]mapEntry, 0, len(x.entries)),
		}
		for _, e := range x.entries {
			k, err := materializeValue(e.key)
			if err != nil {
				return value{}, err
			}
			if _, dup := out.lookup(k); dup {
				return value{}, fmt.Errorf("duplicate map key %s", format(k, 0))
			}
			val, err := materializeValue(e.val)
			if err != nil {
				return value{}, err
			}
			out.entries = append(out.entries, mapEntry{key: k, val: val})
		}
		return value{data: out, typ: v.typ}, nil
	default:
		return v, nil
	}
}

func applyPath(v value, path []pathOp) (value, error) {
	cur := v
	for _, op := range path {
		switch op.kind {
		case pathOpField:
			r, ok := cur.data.(*record)
			if !ok {
				return value{}, fmt.Errorf("%s has no field %q", typeName(cur), op.field)
			}
			f, ok := r.lookup(op.field)
			if !ok {
				return value{}, fmt.Errorf("%s has no field %q", typeName(cur), op.field)
			}
			cur = f
		case pathOpIndex:
			xs, ok := cur.data.([]value)
			if !ok {
				return value{}, fmt.Errorf("cannot index %s", typeName(cur))
			}
			if op.index < 0 || op.index >= len(xs) {
				return value{}, fmt.Errorf("list index out of range")
			}
			cur = xs[op.index]
		case pathOpMapKey:
			m, ok := cur.data.(*mapValue)
			if !ok {
				return value{}, fmt.Errorf("cannot index %s", typeName(cur))
			}
			val, ok := m.lookup(op.key)
			if !ok {
				return value{}, fmt.Errorf("no key %s", format(op.key, 0))
			}
			cur = val
		}
	}
	return cur, nil
}

// selectPromise extends p with a field access after validating against the schema.
func (s *session) selectPromise(p *promise, name string) (value, error) {
	if p.batch.done {
		v, err := materializeValue(value{data: p})
		if err != nil {
			return value{}, err
		}
		if r, ok := v.data.(*record); ok {
			if f, ok := r.lookup(name); ok {
				return f, nil
			}
		}
		return value{}, fmt.Errorf("%s has no field %q", typeName(v), name)
	}

	var (
		fieldType plug.TypeExpr
		hasType   bool
	)
	if p.hasType {
		base := p.typ
		base.Optional = false
		if base.Kind != plug.TypeExprNamed {
			return value{}, fmt.Errorf("%s has no field %q", p.typ, name)
		}
		t := s.types[base.Name]
		if t == nil || (t.Kind != plug.TypeRecord && t.Kind != plug.TypeSum) {
			return value{}, fmt.Errorf("%s has no field %q", p.typ, name)
		}
		env := plugimpl.TypeParamEnv(t, base.TypeArgs)
		matched := 0
		sameType := true
		for _, ctor := range t.Constructors {
			fields := plugimpl.SubstituteFields(ctor.Fields, env)
			for _, f := range fields {
				if f.Name != name {
					continue
				}
				if matched == 0 {
					fieldType = f.Type
				} else if fieldType.String() != f.Type.String() {
					sameType = false
				}
				matched++
			}
		}
		if matched == 0 {
			return value{}, fmt.Errorf("%s has no field %q", p.typ, name)
		}
		hasType = sameType
	}

	path := append(slices.Clone(p.path), pathOp{
		wire:  plug.FieldPath(name),
		field: name,
		kind:  pathOpField,
	})
	np := &promise{
		batch:   p.batch,
		step:    p.step,
		path:    path,
		typ:     fieldType,
		hasType: hasType,
	}
	var typPtr *plug.TypeExpr
	if hasType {
		t := fieldType
		typPtr = &t
	}
	return value{data: np, typ: typPtr}, nil
}

// indexPromise extends p with a field, list index, or map key lookup.
func (s *session) indexPromise(ctx context.Context, p *promise, idx value) (value, error) {
	idx, err := s.resolve(ctx, idx)
	if err != nil {
		return value{}, err
	}
	if p.batch.done {
		v, err := materializeValue(value{data: p})
		if err != nil {
			return value{}, err
		}
		return evalIndexConcrete(v, idx)
	}
	if !p.hasType {
		v, err := s.resolve(ctx, value{data: p})
		if err != nil {
			return value{}, err
		}
		return evalIndexConcrete(v, idx)
	}

	base := p.typ
	base.Optional = false
	switch base.Kind {
	case plug.TypeExprNamed:
		t := s.types[base.Name]
		if t != nil && (t.Kind == plug.TypeRecord || t.Kind == plug.TypeSum) {
			key, ok := idx.data.(string)
			if !ok {
				return value{}, fmt.Errorf("cannot index %s", p.typ)
			}
			return s.selectPromise(p, key)
		}
		return value{}, fmt.Errorf("cannot index %s", p.typ)

	case plug.TypeExprList:
		n, ok := idx.data.(*big.Int)
		if !ok || !n.IsUint64() || n.Uint64() > math.MaxUint32 {
			return value{}, fmt.Errorf("list index out of range")
		}
		u := uint32(n.Uint64())
		elemType := *base.Element
		path := append(slices.Clone(p.path), pathOp{
			wire:  plug.IndexPath(u),
			index: int(u),
			kind:  pathOpIndex,
		})
		np := &promise{
			batch:   p.batch,
			step:    p.step,
			path:    path,
			typ:     elemType,
			hasType: true,
		}
		return value{data: np, typ: &elemType}, nil

	case plug.TypeExprMap:
		coercedKey, err := s.coerce(idx, *base.Key)
		if err != nil {
			// A key of an incompatible type cannot exist in the map.
			return value{}, fmt.Errorf("no key %s", format(idx, 0))
		}
		keyBytes, err := plugimpl.Encode(s.codec(*base.Key), coercedKey, s.maxListElements())
		if err != nil {
			return value{}, err
		}
		valType := *base.Value
		path := append(slices.Clone(p.path), pathOp{
			wire: plug.MapKeyPath(keyBytes),
			key:  coercedKey,
			kind: pathOpMapKey,
		})
		np := &promise{
			batch:   p.batch,
			step:    p.step,
			path:    path,
			typ:     valType,
			hasType: true,
		}
		return value{data: np, typ: &valType}, nil

	default:
		return value{}, fmt.Errorf("cannot index %s", p.typ)
	}
}

func (s *session) maxListElements() uint32 {
	if s.client != nil {
		if n := s.client.Limits().MaxListElements; n > 0 {
			return n
		}
	}
	return plug.DefaultMaxListElements
}

// planCall compiles a method call with possibly promised arguments into the active pipeline batch.
func (s *session) planCall(ctx context.Context, info plug.Method, rpc plugimpl.RPC[value, value], args []value) (value, error) {
	// If the current batch is full, flush it first so chunked pipelines stay within MaxPipelineSteps.
	if len(s.plan.batch.steps) >= s.maxPipelineSteps() {
		if err := s.plan.flush(ctx, true); err != nil {
			return value{}, err
		}
	}

	r, err := s.coercePlanFields(ctx, info.Fields, args)
	if err != nil {
		return value{}, err
	}

	b := &opsBuilder{
		s:               s,
		batch:           s.plan.batch,
		maxListElements: s.maxListElements(),
	}
	if err := b.fields(info.Fields, r); err != nil {
		return value{}, err
	}
	b.flushLit()

	stepIdx := len(s.plan.batch.steps)
	var directReq *record
	if len(b.deps) == 0 && !containsPromise(value{data: r}) {
		directReq = r
	}
	s.plan.batch.steps = append(s.plan.batch.steps, &planStep{
		info: info,
		pos:  s.callPos,
		rpc:  rpc,
		req:  directReq,
		ops:  b.ops,
		deps: b.deps,
	})

	respType := info.Response
	return value{
		data: &promise{
			batch:   s.plan.batch,
			step:    stepIdx,
			typ:     respType,
			hasType: true,
		},
		typ: &respType,
	}, nil
}

func (s *session) coercePlanFields(ctx context.Context, fields []plug.Field, args []value) (*record, error) {
	r := &record{}
	for i, f := range fields {
		v, err := s.coercePlan(ctx, args[i], f.Type)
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

func (s *session) coercePlan(ctx context.Context, v value, t plug.TypeExpr) (value, error) {
	switch v.data.(type) {
	case *deferredUnary, *deferredBinary:
		concrete, err := s.resolve(ctx, v)
		if err != nil {
			return value{}, err
		}
		return s.coerce(concrete, t)
	}
	if p, ok := v.data.(*promise); ok {
		if p.batch.done {
			concrete, err := materializeValue(v)
			if err != nil {
				return value{}, err
			}
			return s.coerce(concrete, t)
		}
		if p.hasType {
			// RFC 3339 strings coerce to time on the client; flush so coercePrimitive can parse them.
			baseSrc := p.typ
			baseSrc.Optional = false
			baseDst := t
			baseDst.Optional = false
			if baseSrc.Kind == plug.TypeExprPrimitive && baseSrc.Name == "string" &&
				baseDst.Kind == plug.TypeExprPrimitive && baseDst.Name == "time" {
				concrete, err := s.resolve(ctx, v)
				if err != nil {
					return value{}, err
				}
				return s.coerce(concrete, t)
			}
			if !s.purlTypesCompatible(p.typ, t) {
				return value{}, fmt.Errorf("expected %s, got %s", t, p.typ)
			}
		}
		return v, nil
	}

	if !containsPromise(v) {
		return s.coerce(v, t)
	}

	if t.Optional {
		inner := t
		inner.Optional = false
		coerced, err := s.coercePlan(ctx, v, inner)
		if err != nil {
			return value{}, err
		}
		coerced.typ = &t
		return coerced, nil
	}

	switch t.Kind {
	case plug.TypeExprList:
		xs, ok := v.data.([]value)
		if !ok {
			return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
		}
		out := make([]value, len(xs))
		for i, x := range xs {
			item, err := s.coercePlan(ctx, x, *t.Element)
			if err != nil {
				return value{}, fmt.Errorf("element %d: %w", i, err)
			}
			out[i] = item
		}
		return value{data: out, typ: &t}, nil
	case plug.TypeExprMap:
		return s.coercePlanMap(ctx, v, t)
	case plug.TypeExprNamed:
		return s.coercePlanNamed(ctx, v, t)
	default:
		return coercePrimitive(v, t)
	}
}

func (s *session) coercePlanMap(ctx context.Context, v value, t plug.TypeExpr) (value, error) {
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
		k, err := s.coercePlan(ctx, entry.key, *t.Key)
		if err != nil {
			return value{}, fmt.Errorf("map key: %w", err)
		}
		if !containsPromise(k) {
			if _, dup := out.lookup(k); dup {
				return value{}, fmt.Errorf("duplicate map key %s", format(k, 0))
			}
		}
		val, err := s.coercePlan(ctx, entry.val, *t.Value)
		if err != nil {
			return value{}, fmt.Errorf("map value for %s: %w", format(k, 0), err)
		}
		out.entries = append(out.entries, mapEntry{key: k, val: val})
	}
	return value{data: out, typ: &t}, nil
}

func (s *session) coercePlanNamed(ctx context.Context, v value, t plug.TypeExpr) (value, error) {
	typ := s.types[t.Name]
	if typ == nil {
		return value{}, fmt.Errorf("unknown schema type %q", t.Name)
	}
	if v.typ != nil && v.typ.Kind == plug.TypeExprNamed && v.typ.String() != t.String() {
		return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
	}
	if typ.Kind == plug.TypeNewtype {
		v, err := s.coercePlan(ctx, v, plugimpl.PrimitiveType(typ.Underlying))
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
			if !slices.ContainsFunc(fields, func(want plug.Field) bool { return f.name == want.Name }) {
				return value{}, fmt.Errorf("%s: unknown field %q", t.Name, f.name)
			}
		}
		for _, f := range fields {
			x, found := r.lookup(f.Name)
			if !found && !f.Type.Optional {
				return value{}, fmt.Errorf("%s: missing field %q", t.Name, f.Name)
			}
			x, err := s.coercePlan(ctx, x, f.Type)
			if err != nil {
				return value{}, fmt.Errorf("%s: %w", f.Name, err)
			}
			out.fields = append(out.fields, field{name: f.Name, value: x})
		}
		return value{data: out, typ: &t}, nil
	}
	return value{}, fmt.Errorf("expected %s, got %s", t, typeName(v))
}

func (s *session) purlTypesCompatible(src, dst plug.TypeExpr) bool {
	src.Optional = false
	dst.Optional = false
	if src.Kind == plug.TypeExprNamed && dst.Kind == plug.TypeExprPrimitive {
		if t := s.types[src.Name]; t != nil && t.Kind == plug.TypeNewtype {
			return t.Underlying == dst.Name
		}
		return false
	}
	if src.Kind == plug.TypeExprPrimitive && dst.Kind == plug.TypeExprNamed {
		if t := s.types[dst.Name]; t != nil && t.Kind == plug.TypeNewtype {
			return t.Underlying == src.Name
		}
		return false
	}
	if src.Kind != dst.Kind {
		return false
	}
	switch src.Kind {
	case plug.TypeExprPrimitive:
		return src.Name == dst.Name
	case plug.TypeExprList:
		return src.Element != nil && dst.Element != nil && s.purlTypesCompatible(*src.Element, *dst.Element)
	case plug.TypeExprMap:
		return src.Key != nil && dst.Key != nil && src.Value != nil && dst.Value != nil &&
			s.purlTypesCompatible(*src.Key, *dst.Key) &&
			s.purlTypesCompatible(*src.Value, *dst.Value)
	case plug.TypeExprNamed:
		if src.Name != dst.Name || len(src.TypeArgs) != len(dst.TypeArgs) {
			return false
		}
		for i := range src.TypeArgs {
			if !s.purlTypesCompatible(src.TypeArgs[i], dst.TypeArgs[i]) {
				return false
			}
		}
		return true
	default:
		return false
	}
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
	last := len(fields)
	for last > 0 && fields[last-1].Type.Optional {
		x, _ := r.lookup(fields[last-1].Name)
		if x.data != nil {
			break
		}
		last--
	}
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
