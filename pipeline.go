// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"go.astrophena.name/plug/plugimpl"
)

const (
	stepFlagSuppressResponse byte = 1 << 0

	maxPipelinePathDepth    = 64
	maxPipelineNestingDepth = 64
)

type pathSegKind uint8

const (
	pathField pathSegKind = iota + 1
	pathIndex
	pathMapKey
)

// PathSegment addresses a field, list element, or map entry in a response.
// Construct values with [FieldPath], [IndexPath], or [MapKeyPath].
type PathSegment struct {
	kind  pathSegKind
	name  string
	index uint32
	key   []byte
}

// FieldPath addresses a record or sum constructor field by name.
func FieldPath(name string) PathSegment {
	return PathSegment{
		kind: pathField,
		name: name,
	}
}

// IndexPath addresses a list element by zero-based index.
func IndexPath(index uint32) PathSegment {
	return PathSegment{
		kind:  pathIndex,
		index: index,
	}
}

// MapKeyPath addresses a map entry using its canonical wire-encoded key bytes.
func MapKeyPath(encodedKey []byte) PathSegment {
	return PathSegment{
		kind: pathMapKey,
		key:  bytes.Clone(encodedKey),
	}
}

type pipelineOpKind uint8

const (
	opLiteral pipelineOpKind = iota + 1
	opSplice
	opBeginLength
	opEndLength
)

// PipelineOp builds part of a pipelined request payload.
// Construct values with [LiteralOp], [SpliceOp], [BeginLengthOp], or [EndLengthOp].
type PipelineOp struct {
	kind    pipelineOpKind
	literal []byte
	step    int
	path    []PathSegment
	expect  TypeExpr
}

// LiteralOp appends pre-encoded wire bytes directly to a pipelined request.
func LiteralOp(data []byte) PipelineOp {
	return PipelineOp{
		kind:    opLiteral,
		literal: bytes.Clone(data),
	}
}

// SpliceOp inserts a value extracted from an earlier step's response.
// step must be less than the current step's index.
// expect specifies the target schema type at this splice site.
func SpliceOp(step int, path []PathSegment, expect TypeExpr) PipelineOp {
	return PipelineOp{
		kind:   opSplice,
		step:   step,
		path:   slices.Clone(path),
		expect: plugimpl.CopyTypeExpr(expect),
	}
}

// BeginLengthOp starts a length-delimited record or sum body in a pipelined request.
func BeginLengthOp() PipelineOp { return PipelineOp{kind: opBeginLength} }

// EndLengthOp finishes the innermost body started by [BeginLengthOp].
func EndLengthOp() PipelineOp { return PipelineOp{kind: opEndLength} }

// Pipeline builds a DAG of RPC calls to execute on the server in a single round trip.
// Its methods are not safe for concurrent use.
type Pipeline struct {
	client *Client
	steps  []*pipelineStep
	err    error
	done   bool
}

type pipelineStep struct {
	index            int
	method           Method
	ops              []PipelineOp
	deps             []int
	suppressResponse bool
	finish           func(result frame, limits Limits) error
}

// Promise holds the result of a step in a [Pipeline].
// Call [Promise.Value] after [Pipeline.Do] returns nil.
type Promise[Response any] struct {
	step  *pipelineStep
	value Response
	err   error
	ready bool
}

// Step returns the zero-based step index of pr in its pipeline.
func (pr *Promise[Response]) Step() int { return pr.step.index }

// SuppressResponse asks the server to omit the success response payload for pr.
// Downstream steps can still splice values from pr.
// Calling [Promise.Value] after a suppressed success returns the zero value and nil error.
func (pr *Promise[Response]) SuppressResponse() { pr.step.suppressResponse = true }

// Value returns the decoded response or error after [Pipeline.Do] completes.
func (pr *Promise[Response]) Value() (Response, error) {
	if !pr.ready {
		var zero Response
		return zero, errors.New("plug: pipeline has not completed")
	}
	return pr.value, pr.err
}

// Pipeline returns a new [Pipeline] bound to c.
func (c *Client) Pipeline() *Pipeline { return &Pipeline{client: c} }

func (p *Pipeline) fail(err error) {
	if p.err == nil {
		p.err = err
	}
}

// Call appends a step with a concrete request to p.
func (p *Pipeline) Call[Request, Response any](
	rpc plugimpl.RPC[Request, Response],
	req Request,
) *Promise[Response] {
	if p.client == nil {
		return p.failedPromise[Response](errors.New("plug: client is nil"))
	}
	payload, err := plugimpl.Encode(rpc.Request(), req, p.client.limits.MaxListElements)
	if err != nil {
		return p.failedPromise[Response](fmt.Errorf("plug: encode request for %s: %w", rpc.Method().Name, err))
	}
	return p.CallOps(rpc, []PipelineOp{{kind: opLiteral, literal: payload}})
}

// CallOps appends a step whose request payload is assembled from ops on the server.
func (p *Pipeline) CallOps[Request, Response any](
	rpc plugimpl.RPC[Request, Response],
	ops []PipelineOp,
) *Promise[Response] {
	if p.client == nil {
		return p.failedPromise[Response](errors.New("plug: client is nil"))
	}
	if p.done {
		return p.failedPromise[Response](errors.New("plug: pipeline has already been executed"))
	}
	if err := rpc.Validate(p.client.schema); err != nil {
		return p.failedPromise[Response](err)
	}

	idx := len(p.steps)
	var deps []int
	for _, op := range ops {
		if op.kind != opSplice {
			continue
		}
		if op.step < 0 || op.step >= idx {
			p.fail(fmt.Errorf("plug: pipeline step %d references invalid step %d", idx, op.step))
		} else if !slices.Contains(deps, op.step) {
			deps = append(deps, op.step)
		}
	}

	step := &pipelineStep{
		index:  idx,
		method: rpc.Method(),
		ops:    slices.Clone(ops),
		deps:   deps,
	}
	pr := &Promise[Response]{step: step}
	step.finish = func(result frame, limits Limits) error {
		if step.suppressResponse && result.kind == frameResponse {
			if len(result.payload) != 0 {
				return fmt.Errorf("plug: suppressed pipeline response for %s has %d bytes", step.method.Name, len(result.payload))
			}
			pr.ready = true
			return nil
		}
		resp, err, protocolErr := decodeMethodResult(rpc, result, limits)
		if protocolErr {
			return err
		}
		pr.value = resp
		pr.err = err
		pr.ready = true
		return nil
	}
	p.steps = append(p.steps, step)
	return pr
}

func (p *Pipeline) failedPromise[Response any](err error) *Promise[Response] {
	p.fail(err)
	return &Promise[Response]{step: &pipelineStep{index: len(p.steps)}}
}

// Do executes all steps in p and waits for every step's result.
// When the connection does not support Plug Pipelines,
// Do executes steps sequentially on the client.
//
// Do returns an error for validation, cancellation, or connection failures.
// Per-step application and protocol errors are reported via each [Promise.Value].
func (p *Pipeline) Do(ctx context.Context) error {
	if p == nil || p.client == nil {
		return errors.New("plug: client is nil")
	}
	if p.err != nil {
		return p.err
	}
	if p.done {
		return errors.New("plug: pipeline has already been executed")
	}
	if len(p.steps) == 0 {
		return errors.New("plug: pipeline has no steps")
	}
	if uint64(len(p.steps)) > uint64(p.client.limits.MaxPipelineSteps) {
		return fmt.Errorf("plug: pipeline has %d steps; maximum is %d", len(p.steps), p.client.limits.MaxPipelineSteps)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.done = true

	if !p.client.SupportsPipelines() {
		return p.doSequential(ctx)
	}

	var (
		pipelineID = p.client.nextRequestID()
		specs      = make([]pipelineStepSpec, len(p.steps))
		idToStep   = make(map[uint64]*pipelineStep, len(p.steps))
		results    = make(chan frame, len(p.steps))
	)
	for i, step := range p.steps {
		id := p.client.nextRequestID()
		specs[i] = pipelineStepSpec{
			requestID:        id,
			methodID:         step.method.ID,
			suppressResponse: step.suppressResponse,
			ops:              step.ops,
		}
		idToStep[id] = step
	}

	payload, err := encodePipelinePayload(specs, p.client.limits.MaxFrameSize, p.client.limits.MaxPipelineOps)
	if err != nil {
		return err
	}

	for i, spec := range specs {
		if err := p.client.addPending(spec.requestID, results); err != nil {
			for j := range i {
				p.client.takePending(specs[j].requestID)
			}
			return err
		}
	}
	removeAll := func() {
		for _, spec := range specs {
			p.client.takePending(spec.requestID)
		}
	}

	if err := p.client.send(ctx, clientRequest{
		frame: frame{kind: framePipeline, requestID: pipelineID, payload: payload},
	}); err != nil {
		removeAll()
		return err
	}

	for range len(p.steps) {
		select {
		case fr := <-results:
			step := idToStep[fr.requestID]
			if protocolErr := step.finish(fr, p.client.limits); protocolErr != nil {
				removeAll()
				p.client.shutdown(protocolErr)
				return protocolErr
			}
		case <-ctx.Done():
			removeAll()
			p.client.sendCancel(pipelineID)
			return ctx.Err()
		case <-p.client.done:
			removeAll()
			return p.client.closeErr
		}
	}
	return nil
}

func (p *Pipeline) doSequential(ctx context.Context) error {
	var (
		responses = make([]stepResponse, len(p.steps))
		failed    = make([]bool, len(p.steps))
	)
	for i, step := range p.steps {
		failedDep := -1
		for _, dep := range step.deps {
			if failed[dep] {
				failedDep = dep
				break
			}
		}
		if failedDep >= 0 {
			failed[i] = true
			fr := frame{
				kind:    frameProtocolError,
				code:    uint32(ErrorDependencyFailed),
				payload: fmt.Appendf(nil, "dependency step %d failed", failedDep),
			}
			if err := step.finish(fr, p.client.limits); err != nil {
				return err
			}
			continue
		}

		payload, err := assemblePipelineRequest(p.client.schema, step.ops, responses, p.client.limits)
		if err != nil {
			failed[i] = true
			fr := frame{
				kind:    frameProtocolError,
				code:    uint32(ErrorPipeline),
				payload: []byte(err.Error()),
			}
			if finishErr := step.finish(fr, p.client.limits); finishErr != nil {
				return finishErr
			}
			continue
		}

		fr, err := p.client.call(ctx, clientRequest{
			frame: frame{kind: frameRequest, code: step.method.ID, payload: payload},
		})
		if err != nil {
			return err
		}
		if fr.kind == frameResponse {
			responses[i] = stepResponse{
				typ:     step.method.Response,
				payload: fr.payload,
			}
			if step.suppressResponse {
				fr.payload = nil
			}
		} else {
			failed[i] = true
		}
		if protocolErr := step.finish(fr, p.client.limits); protocolErr != nil {
			p.client.shutdown(protocolErr)
			return protocolErr
		}
	}
	return nil
}

// Server pipeline execution.

func (s *Server) handlePipelineFrame(
	connCtx, callCtx context.Context,
	conn net.Conn,
	f *framer,
	calls *connCalls,
	fr frame,
	sequence uint64,
	principal Principal,
) error {
	steps, err := decodePipelinePayload(fr.payload, s.limits.MaxPipelineSteps, s.limits.MaxPipelineOps)
	if err != nil {
		return s.rejectFrame(connCtx, f, fr.requestID, Method{}, principal, err.Error())
	}

	stepIDs := make([]uint64, len(steps))
	for i, step := range steps {
		if step.requestID == fr.requestID {
			return s.rejectFrame(connCtx, f, fr.requestID, Method{}, principal, "pipeline step reuses pipeline request ID")
		}
		stepIDs[i] = step.requestID
		if entry, ok := s.handlers[step.methodID]; ok && entry.reg.Raw {
			return s.rejectFrame(connCtx, f, fr.requestID, entry.info, principal, "raw method cannot be called in a pipeline")
		}
	}

	rejectSteps := func(message string) error {
		for _, id := range stepIDs {
			if err := f.writeProtocolError(id, ErrorInternal, message); err != nil {
				return err
			}
		}
		return nil
	}
	if !calls.tryAcquirePipeline() {
		return rejectSteps("maximum concurrent pipelines reached")
	}

	pipelineCtx, cancel, err := s.trackConnectionCall(callCtx)
	if err != nil {
		calls.releasePipeline()
		return rejectSteps("server is shutting down")
	}

	stepCtxs := make([]context.Context, len(steps))
	stepCancels := make([]context.CancelFunc, len(steps))
	for i := range steps {
		stepCtxs[i], stepCancels[i] = context.WithCancel(pipelineCtx)
	}

	call := activeCall{
		sequence: sequence,
		cancel:   cancel,
	}
	if !calls.addPipeline(fr.requestID, stepIDs, call, stepCancels) {
		calls.releasePipeline()
		s.finishConnectionCall(cancel)
		return s.rejectFrame(connCtx, f, fr.requestID, Method{}, principal, "duplicate active request ID")
	}

	go s.servePipeline(pipelineCtx, conn, f, calls, fr.requestID, call, principal, steps, stepCtxs)
	return nil
}

func (s *Server) servePipeline(
	ctx context.Context,
	conn net.Conn,
	f *framer,
	calls *connCalls,
	pipelineID uint64,
	call activeCall,
	principal Principal,
	steps []pipelineStepSpec,
	stepCtxs []context.Context,
) {
	defer s.activeCalls.Done()
	defer calls.releasePipeline()
	defer calls.finish(pipelineID, call)

	type stepState struct {
		dependents []int
		remaining  atomic.Int32
		failure    atomic.Pointer[RemoteError]

		// The last consumer releases the encoder after assembling its request.
		consumers atomic.Int32
		encoder   *plugimpl.Encoder
	}
	var (
		state         = make([]stepState, len(steps))
		responses     = make([]stepResponse, len(steps))
		retainedBytes atomic.Int64
		maxRetained   = int64(min(s.limits.MaxPipelineRetainedBytes, math.MaxInt64))
		wg            sync.WaitGroup
	)
	for i, step := range steps {
		state[i].remaining.Store(int32(len(step.deps)))
		for _, dep := range step.deps {
			state[dep].dependents = append(state[dep].dependents, i)
			state[dep].consumers.Add(1)
		}
	}

	reserveRetained := func(size int64) bool {
		for {
			cur := retainedBytes.Load()
			if size > maxRetained-cur {
				return false
			}
			if retainedBytes.CompareAndSwap(cur, cur+size) {
				return true
			}
		}
	}
	releaseDeps := func(deps []int) {
		for _, dep := range deps {
			d := &state[dep]
			if d.consumers.Add(-1) == 0 && d.encoder != nil {
				size := len(responses[dep].payload)
				plugimpl.ReleaseEncoder(d.encoder)
				d.encoder = nil
				responses[dep] = stepResponse{}
				retainedBytes.Add(-int64(size))
			}
		}
	}

	var runStep func(int)
	notifyDependents := func(idx int, failure *RemoteError) {
		for _, next := range state[idx].dependents {
			if failure != nil {
				state[next].failure.CompareAndSwap(nil, failure)
			}
			if state[next].remaining.Add(-1) == 0 {
				wg.Go(func() { runStep(next) })
			}
		}
	}
	failStep := func(idx int, info Method, code ErrorCode, msg string) {
		id := steps[idx].requestID
		if calls.remove(id, call.sequence) {
			if err := f.writeProtocolError(id, code, msg); err != nil {
				s.reportWriteError(ctx, info, err)
				conn.Close()
			}
		}
		notifyDependents(idx, &RemoteError{
			Code:    ErrorDependencyFailed,
			Message: fmt.Sprintf("dependency step %d failed", idx),
		})
	}
	cancelStepDependents := func(idx int) {
		if ctx.Err() == nil {
			notifyDependents(idx, &RemoteError{
				Code:    ErrorDependencyFailed,
				Message: fmt.Sprintf("dependency step %d canceled", idx),
			})
		}
	}

	runStep = func(idx int) {
		if ctx.Err() != nil {
			return
		}
		step := steps[idx]
		stepCtx := stepCtxs[idx]

		if stepCtx.Err() != nil {
			releaseDeps(step.deps)
			cancelStepDependents(idx)
			return
		}

		if failure := state[idx].failure.Load(); failure != nil {
			releaseDeps(step.deps)
			failStep(idx, Method{}, failure.Code, failure.Message)
			return
		}
		if !calls.acquireSlot(stepCtx) {
			releaseDeps(step.deps)
			cancelStepDependents(idx)
			return
		}

		payload, err := assemblePipelineRequest(s.schema, step.ops, responses, s.limits)
		releaseDeps(step.deps)
		if err != nil {
			calls.releaseSlot()
			failStep(idx, Method{}, ErrorPipeline, err.Error())
			return
		}

		entry, ok := s.handlers[step.methodID]
		if !ok {
			calls.releaseSlot()
			info, msg := s.reportUnknownMethod(ctx, step.methodID, principal)
			failStep(idx, info, ErrorUnimplemented, msg)
			return
		}

		result := invokeSafely(func() callResult {
			return s.invokeFramed(stepCtx, entry, payload)
		})
		calls.releaseSlot()

		defer result.release()
		if !calls.remove(step.requestID, call.sequence) {
			result.observe(s, payloadStats{size: len(result.payload)})
			cancelStepDependents(idx)
			return
		}

		if result.kind != frameResponse {
			notifyDependents(idx, &RemoteError{
				Code:    ErrorDependencyFailed,
				Message: fmt.Sprintf("dependency step %d failed", idx),
			})
			stats, err := f.writeResult(step.requestID, result.kind, result.code, result.payload)
			result.observe(s, stats)
			if err != nil {
				s.reportWriteError(ctx, entry.info, err)
			}
			if err != nil || result.fatal {
				conn.Close()
			}
			return
		}

		var failure *RemoteError
		if len(state[idx].dependents) > 0 {
			if reserveRetained(int64(len(result.payload))) {
				responses[idx] = stepResponse{typ: entry.info.Response, payload: result.payload}
				state[idx].encoder = result.enc
				result.enc = nil
			} else {
				failure = &RemoteError{
					Code:    ErrorPipeline,
					Message: fmt.Sprintf("pipeline retained response bytes exceed maximum %d", s.limits.MaxPipelineRetainedBytes),
				}
			}
		}

		wirePayload := result.payload
		if step.suppressResponse {
			wirePayload = nil
		}
		stats, err := f.writeResult(step.requestID, frameResponse, 0, wirePayload)
		result.observe(s, stats)
		if err != nil {
			s.reportWriteError(ctx, entry.info, err)
			call.cancel()
			conn.Close()
			return
		}
		notifyDependents(idx, failure)
	}

	for i, step := range steps {
		if len(step.deps) == 0 {
			wg.Go(func() { runStep(i) })
		}
	}
	wg.Wait()

	// Cancellation or a failed write can leave consumers unscheduled.
	for i := range state {
		if enc := state[i].encoder; enc != nil {
			plugimpl.ReleaseEncoder(enc)
		}
	}
}

// Wire encoding, decoding, schema navigation, and request assembly.

type pipelineStepSpec struct {
	requestID        uint64
	methodID         uint32
	suppressResponse bool
	ops              []PipelineOp
	deps             []int
}

func encodePipelinePayload(steps []pipelineStepSpec, maxFrameSize, maxOps uint32) ([]byte, error) {
	if len(steps) == 0 {
		return nil, errors.New("plug: pipeline has no steps")
	}

	var (
		buf      = binary.AppendUvarint(nil, uint64(len(steps)))
		totalOps uint64
	)
	for i, step := range steps {
		totalOps += uint64(len(step.ops))
		if totalOps > uint64(maxOps) {
			return nil, fmt.Errorf("plug: pipeline has %d ops; maximum is %d", totalOps, maxOps)
		}
		var err error
		buf, err = encodePipelineStep(buf, i, step, maxFrameSize)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

func encodePipelineStep(buf []byte, idx int, step pipelineStepSpec, maxFrameSize uint32) ([]byte, error) {
	if step.requestID == 0 {
		return nil, fmt.Errorf("plug: pipeline step %d uses reserved request ID zero", idx)
	}
	buf = binary.AppendUvarint(buf, step.requestID)
	buf = binary.LittleEndian.AppendUint32(buf, step.methodID)
	var flags byte
	if step.suppressResponse {
		flags |= stepFlagSuppressResponse
	}
	buf = append(buf, flags)
	buf = binary.AppendUvarint(buf, uint64(len(step.ops)))

	lengthDepth := 0
	for _, op := range step.ops {
		var err error
		buf, lengthDepth, err = encodePipelineOp(buf, idx, op, lengthDepth, maxFrameSize)
		if err != nil {
			return nil, err
		}
		if uint64(len(buf)) > uint64(maxFrameSize) {
			return nil, fmt.Errorf("plug: pipeline payload exceeds maximum frame size %d", maxFrameSize)
		}
	}
	if lengthDepth != 0 {
		return nil, fmt.Errorf("plug: pipeline step %d has %d unclosed length ops", idx, lengthDepth)
	}
	return buf, nil
}

func encodePipelineOp(buf []byte, stepIdx int, op PipelineOp, lengthDepth int, maxFrameSize uint32) ([]byte, int, error) {
	appendBytes := func(p []byte) error {
		if uint64(len(buf))+uint64(len(p)) > uint64(maxFrameSize) {
			return fmt.Errorf("plug: pipeline payload exceeds maximum frame size %d", maxFrameSize)
		}
		buf = append(buf, p...)
		return nil
	}

	switch op.kind {
	case opLiteral:
		buf = append(buf, byte(opLiteral))
		buf = binary.AppendUvarint(buf, uint64(len(op.literal)))
		if err := appendBytes(op.literal); err != nil {
			return nil, 0, err
		}
	case opSplice:
		if op.step < 0 || op.step >= stepIdx {
			return nil, 0, fmt.Errorf("plug: pipeline step %d references invalid step %d", stepIdx, op.step)
		}
		if len(op.path) > maxPipelinePathDepth {
			return nil, 0, fmt.Errorf("plug: pipeline step %d path depth %d exceeds maximum %d", stepIdx, len(op.path), maxPipelinePathDepth)
		}
		expectStr := canonicalTypeExpr(op.expect)
		if expectStr == "" {
			return nil, 0, fmt.Errorf("plug: pipeline step %d splice has empty expected type", stepIdx)
		}
		buf = append(buf, byte(opSplice))
		buf = binary.AppendUvarint(buf, uint64(op.step))
		buf = binary.AppendUvarint(buf, uint64(len(op.path)))
		for _, seg := range op.path {
			switch seg.kind {
			case pathField:
				if seg.name == "" || !utf8.ValidString(seg.name) {
					return nil, 0, fmt.Errorf("plug: pipeline step %d has invalid field path %q", stepIdx, seg.name)
				}
				buf = append(buf, byte(pathField))
				buf = binary.AppendUvarint(buf, uint64(len(seg.name)))
				if err := appendBytes([]byte(seg.name)); err != nil {
					return nil, 0, err
				}
			case pathIndex:
				buf = append(buf, byte(pathIndex))
				buf = binary.AppendUvarint(buf, uint64(seg.index))
			case pathMapKey:
				buf = append(buf, byte(pathMapKey))
				buf = binary.AppendUvarint(buf, uint64(len(seg.key)))
				if err := appendBytes(seg.key); err != nil {
					return nil, 0, err
				}
			default:
				return nil, 0, fmt.Errorf("plug: pipeline step %d has invalid path segment kind %d", stepIdx, seg.kind)
			}
		}
		buf = binary.AppendUvarint(buf, uint64(len(expectStr)))
		if err := appendBytes([]byte(expectStr)); err != nil {
			return nil, 0, err
		}
	case opBeginLength:
		lengthDepth++
		if lengthDepth > maxPipelineNestingDepth {
			return nil, 0, fmt.Errorf("plug: pipeline step %d exceeds maximum length nesting %d", stepIdx, maxPipelineNestingDepth)
		}
		buf = append(buf, byte(opBeginLength))
	case opEndLength:
		if lengthDepth == 0 {
			return nil, 0, fmt.Errorf("plug: pipeline step %d has unmatched end-length op", stepIdx)
		}
		lengthDepth--
		buf = append(buf, byte(opEndLength))
	default:
		return nil, 0, fmt.Errorf("plug: pipeline step %d has invalid op kind %d", stepIdx, op.kind)
	}
	return buf, lengthDepth, nil
}

func decodePipelinePayload(payload []byte, maxSteps, maxOps uint32) ([]pipelineStepSpec, error) {
	r := wireCursor{
		data:  payload,
		limit: len(payload),
	}
	stepCount, err := r.uvarint()
	if err != nil {
		return nil, fmt.Errorf("decode pipeline step count: %w", err)
	}
	if stepCount == 0 || stepCount > uint64(maxSteps) {
		return nil, fmt.Errorf("pipeline step count %d out of range 1..%d", stepCount, maxSteps)
	}

	var (
		steps        = make([]pipelineStepSpec, int(stepCount))
		seenIDs      = make(map[uint64]struct{}, int(stepCount))
		remainingOps = uint64(maxOps)
	)
	for i := range steps {
		step, err := decodePipelineStep(&r, i, seenIDs, maxOps, &remainingOps)
		if err != nil {
			return nil, err
		}
		steps[i] = step
	}
	if r.remaining() != 0 {
		return nil, fmt.Errorf("pipeline payload has %d trailing bytes", r.remaining())
	}
	return steps, nil
}

func decodePipelineStep(r *wireCursor, idx int, seenIDs map[uint64]struct{}, maxOps uint32, remainingOps *uint64) (pipelineStepSpec, error) {
	reqID, err := r.uvarint()
	if err != nil {
		return pipelineStepSpec{}, fmt.Errorf("decode step %d request ID: %w", idx, err)
	}
	if reqID == 0 {
		return pipelineStepSpec{}, fmt.Errorf("step %d uses reserved request ID zero", idx)
	}
	if _, dup := seenIDs[reqID]; dup {
		return pipelineStepSpec{}, fmt.Errorf("duplicate step request ID %d", reqID)
	}
	seenIDs[reqID] = struct{}{}

	methodBytes, err := r.take(4)
	if err != nil {
		return pipelineStepSpec{}, fmt.Errorf("decode step %d method ID: %w", idx, err)
	}
	methodID := binary.LittleEndian.Uint32(methodBytes)

	flagByte, err := r.readByte()
	if err != nil {
		return pipelineStepSpec{}, fmt.Errorf("decode step %d flags: %w", idx, err)
	}
	if flagByte&^stepFlagSuppressResponse != 0 {
		return pipelineStepSpec{}, fmt.Errorf("step %d has unknown flags 0x%02x", idx, flagByte)
	}

	opCount, err := r.uvarint()
	if err != nil {
		return pipelineStepSpec{}, fmt.Errorf("decode step %d op count: %w", idx, err)
	}
	if opCount > *remainingOps {
		return pipelineStepSpec{}, fmt.Errorf("pipeline op count exceeds maximum %d", maxOps)
	}
	if opCount > uint64(r.remaining()) {
		return pipelineStepSpec{}, fmt.Errorf("step %d op count %d exceeds remaining payload", idx, opCount)
	}
	*remainingOps -= opCount

	var (
		ops         = make([]PipelineOp, int(opCount))
		deps        []int
		seenDeps    map[int]struct{}
		lengthDepth int
	)
	for j := range ops {
		op, nextDepth, err := decodePipelineOp(r, idx, j, lengthDepth)
		if err != nil {
			return pipelineStepSpec{}, err
		}
		lengthDepth = nextDepth
		if op.kind == opSplice {
			if _, exists := seenDeps[op.step]; !exists {
				if seenDeps == nil {
					seenDeps = make(map[int]struct{})
				}
				seenDeps[op.step] = struct{}{}
				deps = append(deps, op.step)
			}
		}
		ops[j] = op
	}
	if lengthDepth != 0 {
		return pipelineStepSpec{}, fmt.Errorf("step %d has %d unclosed length ops", idx, lengthDepth)
	}

	return pipelineStepSpec{
		requestID:        reqID,
		methodID:         methodID,
		suppressResponse: flagByte&stepFlagSuppressResponse != 0,
		ops:              ops,
		deps:             deps,
	}, nil
}

func decodePipelineOp(r *wireCursor, stepIdx, opIdx, lengthDepth int) (PipelineOp, int, error) {
	kindByte, err := r.readByte()
	if err != nil {
		return PipelineOp{}, 0, fmt.Errorf("decode step %d op %d: %w", stepIdx, opIdx, err)
	}
	switch pipelineOpKind(kindByte) {
	case opLiteral:
		n, err := r.u32()
		if err != nil {
			return PipelineOp{}, 0, fmt.Errorf("decode step %d literal length: %w", stepIdx, err)
		}
		lit, err := r.take(int(n))
		if err != nil {
			return PipelineOp{}, 0, fmt.Errorf("decode step %d literal bytes: %w", stepIdx, err)
		}
		return PipelineOp{kind: opLiteral, literal: lit}, lengthDepth, nil
	case opSplice:
		op, err := decodeSpliceOp(r, stepIdx)
		return op, lengthDepth, err
	case opBeginLength:
		lengthDepth++
		if lengthDepth > maxPipelineNestingDepth {
			return PipelineOp{}, 0, fmt.Errorf("step %d length nesting exceeds maximum %d", stepIdx, maxPipelineNestingDepth)
		}
		return PipelineOp{kind: opBeginLength}, lengthDepth, nil
	case opEndLength:
		if lengthDepth == 0 {
			return PipelineOp{}, 0, fmt.Errorf("step %d has unmatched end-length op", stepIdx)
		}
		return PipelineOp{kind: opEndLength}, lengthDepth - 1, nil
	default:
		return PipelineOp{}, 0, fmt.Errorf("step %d has unknown op kind %d", stepIdx, kindByte)
	}
}

func decodeSpliceOp(r *wireCursor, stepIdx int) (PipelineOp, error) {
	srcStep, err := r.uvarint()
	if err != nil {
		return PipelineOp{}, fmt.Errorf("decode step %d splice source: %w", stepIdx, err)
	}
	if srcStep >= uint64(stepIdx) {
		return PipelineOp{}, fmt.Errorf("step %d splice references invalid step %d", stepIdx, srcStep)
	}
	pathLen, err := r.uvarint()
	if err != nil {
		return PipelineOp{}, fmt.Errorf("decode step %d path length: %w", stepIdx, err)
	}
	if pathLen > maxPipelinePathDepth {
		return PipelineOp{}, fmt.Errorf("step %d path depth %d exceeds maximum %d", stepIdx, pathLen, maxPipelinePathDepth)
	}
	var path []PathSegment
	if pathLen > 0 {
		path = make([]PathSegment, int(pathLen))
	}
	for k := range path {
		segByte, err := r.readByte()
		if err != nil {
			return PipelineOp{}, fmt.Errorf("decode step %d path segment %d: %w", stepIdx, k, err)
		}
		switch pathSegKind(segByte) {
		case pathField:
			nameLen, err := r.u32()
			if err != nil {
				return PipelineOp{}, fmt.Errorf("decode step %d field name length: %w", stepIdx, err)
			}
			nameBytes, err := r.take(int(nameLen))
			if err != nil {
				return PipelineOp{}, fmt.Errorf("decode step %d field name: %w", stepIdx, err)
			}
			if len(nameBytes) == 0 || !utf8.Valid(nameBytes) {
				return PipelineOp{}, fmt.Errorf("step %d field name is empty or invalid UTF-8", stepIdx)
			}
			path[k] = PathSegment{kind: pathField, name: string(nameBytes)}
		case pathIndex:
			idx, err := r.u32()
			if err != nil {
				return PipelineOp{}, fmt.Errorf("decode step %d index: %w", stepIdx, err)
			}
			path[k] = PathSegment{kind: pathIndex, index: idx}
		case pathMapKey:
			keyLen, err := r.u32()
			if err != nil {
				return PipelineOp{}, fmt.Errorf("decode step %d map key length: %w", stepIdx, err)
			}
			keyBytes, err := r.take(int(keyLen))
			if err != nil {
				return PipelineOp{}, fmt.Errorf("decode step %d map key: %w", stepIdx, err)
			}
			path[k] = PathSegment{kind: pathMapKey, key: keyBytes}
		default:
			return PipelineOp{}, fmt.Errorf("step %d has unknown path segment kind %d", stepIdx, segByte)
		}
	}
	expectLen, err := r.u32()
	if err != nil {
		return PipelineOp{}, fmt.Errorf("decode step %d expected type length: %w", stepIdx, err)
	}
	expectBytes, err := r.take(int(expectLen))
	if err != nil {
		return PipelineOp{}, fmt.Errorf("decode step %d expected type: %w", stepIdx, err)
	}
	if !utf8.Valid(expectBytes) {
		return PipelineOp{}, fmt.Errorf("step %d expected type is not UTF-8", stepIdx)
	}
	expectType, err := parseCanonicalTypeExpr(string(expectBytes))
	if err != nil {
		return PipelineOp{}, fmt.Errorf("step %d expected type %q: %w", stepIdx, string(expectBytes), err)
	}
	return PipelineOp{
		kind:   opSplice,
		step:   int(srcStep),
		path:   path,
		expect: expectType,
	}, nil
}

func canonicalTypeExpr(t TypeExpr) string {
	var base string
	switch t.Kind {
	case TypeExprList:
		if t.Element == nil {
			return ""
		}
		elem := canonicalTypeExpr(*t.Element)
		if elem == "" {
			return ""
		}
		base = "list<" + elem + ">"
	case TypeExprMap:
		if t.Key == nil || t.Value == nil {
			return ""
		}
		k := canonicalTypeExpr(*t.Key)
		v := canonicalTypeExpr(*t.Value)
		if k == "" || v == "" {
			return ""
		}
		base = "map<" + k + "," + v + ">"
	case TypeExprNamed:
		if t.Name == "" {
			return ""
		}
		base = t.Name
		if len(t.TypeArgs) > 0 {
			args := make([]string, len(t.TypeArgs))
			for i, arg := range t.TypeArgs {
				s := canonicalTypeExpr(arg)
				if s == "" {
					return ""
				}
				args[i] = s
			}
			base += "<" + strings.Join(args, ",") + ">"
		}
	case TypeExprPrimitive, TypeExprTypeParam:
		base = t.Name
	default:
		return ""
	}
	if t.Optional {
		return base + "?"
	}
	return base
}

func parseCanonicalTypeExpr(src string) (TypeExpr, error) {
	p := typeExprParser{src: src}
	expr, err := p.parse(0)
	if err != nil {
		return TypeExpr{}, err
	}
	if p.pos != len(p.src) {
		return TypeExpr{}, fmt.Errorf("unexpected trailing text %q", p.src[p.pos:])
	}
	return expr, nil
}

type typeExprParser struct {
	src string
	pos int
}

func (p *typeExprParser) parse(depth int) (TypeExpr, error) {
	if depth > maxPipelineNestingDepth {
		return TypeExpr{}, errors.New("type expression is too deeply nested")
	}
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			p.pos++
			continue
		}
		break
	}
	name := p.src[start:p.pos]
	if name == "" {
		return TypeExpr{}, errors.New("expected type name")
	}

	var expr TypeExpr
	switch name {
	case "list":
		if err := p.expect('<'); err != nil {
			return TypeExpr{}, err
		}
		elem, err := p.parse(depth + 1)
		if err != nil {
			return TypeExpr{}, err
		}
		if err := p.expect('>'); err != nil {
			return TypeExpr{}, err
		}
		expr = plugimpl.ListType(elem)
	case "map":
		if err := p.expect('<'); err != nil {
			return TypeExpr{}, err
		}
		k, err := p.parse(depth + 1)
		if err != nil {
			return TypeExpr{}, err
		}
		if err := p.expect(','); err != nil {
			return TypeExpr{}, err
		}
		v, err := p.parse(depth + 1)
		if err != nil {
			return TypeExpr{}, err
		}
		if err := p.expect('>'); err != nil {
			return TypeExpr{}, err
		}
		expr = plugimpl.MapType(k, v)
	case "bool", "bytes", "f64", "i32", "i64", "string", "time", "u32", "u64", "void":
		expr = plugimpl.PrimitiveType(name)
	default:
		var args []TypeExpr
		if p.pos < len(p.src) && p.src[p.pos] == '<' {
			p.pos++
			for {
				arg, err := p.parse(depth + 1)
				if err != nil {
					return TypeExpr{}, err
				}
				args = append(args, arg)
				if p.pos < len(p.src) && p.src[p.pos] == ',' {
					p.pos++
					continue
				}
				break
			}
			if err := p.expect('>'); err != nil {
				return TypeExpr{}, err
			}
		}
		expr = plugimpl.NamedType(name, args...)
	}

	if p.pos < len(p.src) && p.src[p.pos] == '?' {
		p.pos++
		expr.Optional = true
	}
	return expr, nil
}

func (p *typeExprParser) expect(c byte) error {
	if p.pos >= len(p.src) || p.src[p.pos] != c {
		return fmt.Errorf("expected %q", c)
	}
	p.pos++
	return nil
}

type stepResponse struct {
	typ     TypeExpr
	payload []byte
}

func assemblePipelineRequest(schema *Schema, ops []PipelineOp, responses []stepResponse, limits Limits) ([]byte, error) {
	var (
		buf     []byte
		markers []int
	)
	appendChecked := func(p []byte) error {
		if uint64(len(buf))+uint64(len(p)) > uint64(limits.MaxFrameSize) {
			return fmt.Errorf("assembled pipeline request exceeds maximum frame size %d", limits.MaxFrameSize)
		}
		buf = append(buf, p...)
		return nil
	}

	for _, op := range ops {
		switch op.kind {
		case opLiteral:
			if err := appendChecked(op.literal); err != nil {
				return nil, err
			}
		case opBeginLength:
			if err := appendChecked([]byte{0}); err != nil {
				return nil, err
			}
			markers = append(markers, len(buf))
		case opEndLength:
			if len(markers) == 0 {
				return nil, errors.New("unmatched end-length op")
			}
			bodyStart := markers[len(markers)-1]
			markers = markers[:len(markers)-1]

			size := len(buf) - bodyStart
			if uint64(size) > math.MaxUint32 {
				return nil, fmt.Errorf("record body size %d exceeds maximum", size)
			}
			var prefix [binary.MaxVarintLen32]byte
			prefixSize := binary.PutUvarint(prefix[:], uint64(size))
			if prefixSize > 1 {
				if uint64(len(buf))+uint64(prefixSize-1) > uint64(limits.MaxFrameSize) {
					return nil, fmt.Errorf("assembled pipeline request exceeds maximum frame size %d", limits.MaxFrameSize)
				}
				oldSize := len(buf)
				buf = append(buf, prefix[:prefixSize-1]...)
				copy(buf[bodyStart+prefixSize-1:], buf[bodyStart:oldSize])
			}
			copy(buf[bodyStart-1:bodyStart-1+prefixSize], prefix[:prefixSize])
		case opSplice:
			src := responses[op.step]
			extracted, gotType, err := extractWireValue(schema, src.typ, src.payload, op.path, limits)
			if err != nil {
				return nil, err
			}
			if !plugimpl.SpliceCompatible(schema, gotType, op.expect) {
				return nil, fmt.Errorf("expected %s, got %s", op.expect, gotType)
			}
			switch {
			case !gotType.Optional && op.expect.Optional:
				if err := appendChecked([]byte{1}); err != nil {
					return nil, err
				}
			case gotType.Optional && !op.expect.Optional:
				if len(extracted) == 0 || extracted[0] == 0 {
					return nil, fmt.Errorf("expected %s, got nil", op.expect)
				}
				if extracted[0] != 1 {
					return nil, fmt.Errorf("invalid optional tag %d", extracted[0])
				}
				extracted = extracted[1:]
			}
			if err := appendChecked(extracted); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("invalid pipeline op kind %d", op.kind)
		}
	}
	if len(markers) != 0 {
		return nil, errors.New("unclosed length op")
	}
	return buf, nil
}

func extractWireValue(schema *Schema, typ TypeExpr, data []byte, path []PathSegment, limits Limits) ([]byte, TypeExpr, error) {
	cur := data
	curType := typ

	for _, seg := range path {
		if curType.Optional {
			if len(cur) == 0 || cur[0] == 0 {
				return nil, TypeExpr{}, errors.New("value is nil")
			}
			if cur[0] != 1 {
				return nil, TypeExpr{}, fmt.Errorf("invalid optional tag %d", cur[0])
			}
			cur = cur[1:]
			curType.Optional = false
		}

		r := wireCursor{
			data:         cur,
			limit:        len(cur),
			elementsLeft: limits.MaxListElements,
		}

		var err error
		switch seg.kind {
		case pathField:
			cur, curType, err = extractWireField(schema, &r, curType, seg.name)
		case pathIndex:
			cur, curType, err = extractWireIndex(schema, &r, curType, seg.index, limits.MaxListElements)
		case pathMapKey:
			cur, curType, err = extractWireMapKey(schema, &r, curType, seg.key, limits.MaxListElements)
		default:
			return nil, TypeExpr{}, fmt.Errorf("invalid path segment kind %d", seg.kind)
		}
		if err != nil {
			return nil, TypeExpr{}, err
		}
	}

	return cur, curType, nil
}

func extractWireField(schema *Schema, r *wireCursor, curType TypeExpr, name string) ([]byte, TypeExpr, error) {
	if curType.Kind != TypeExprNamed {
		return nil, TypeExpr{}, fmt.Errorf("%s has no field %q", curType, name)
	}
	t := plugimpl.LookupType(schema, curType.Name)
	if t == nil || (t.Kind != TypeRecord && t.Kind != TypeSum) {
		return nil, TypeExpr{}, fmt.Errorf("%s has no field %q", curType, name)
	}

	var ctor Constructor
	if t.Kind == TypeSum {
		idBytes, err := r.take(4)
		if err != nil {
			return nil, TypeExpr{}, fmt.Errorf("decode %s constructor: %w", curType, err)
		}
		ctorID := binary.LittleEndian.Uint32(idBytes)
		idx := slices.IndexFunc(t.Constructors, func(c Constructor) bool { return c.ID == ctorID })
		if idx < 0 {
			return nil, TypeExpr{}, fmt.Errorf("unknown %s constructor 0x%08x", curType, ctorID)
		}
		ctor = t.Constructors[idx]
	} else {
		ctor = t.Constructors[0]
	}

	bodyLen, err := r.u32()
	if err != nil {
		return nil, TypeExpr{}, fmt.Errorf("decode %s body length: %w", curType, err)
	}
	if int(bodyLen) > r.remaining() {
		return nil, TypeExpr{}, fmt.Errorf("decode %s body: %w", curType, io.ErrUnexpectedEOF)
	}
	r.limit = r.offset + int(bodyLen)

	fields := plugimpl.SubstituteFields(ctor.Fields, plugimpl.TypeParamEnv(t, curType.TypeArgs))
	targetIdx := slices.IndexFunc(fields, func(f Field) bool { return f.Name == name })
	if targetIdx < 0 {
		return nil, TypeExpr{}, fmt.Errorf("%s has no field %q", curType, name)
	}

	omitted := false
	for i := range targetIdx {
		if fields[i].Type.Optional && r.remaining() == 0 {
			omitted = true
			break
		}
		if err := skipWireValue(schema, r, fields[i].Type, 0); err != nil {
			return nil, TypeExpr{}, fmt.Errorf("skip %s.%s: %w", curType, fields[i].Name, err)
		}
	}
	targetField := fields[targetIdx]
	if omitted || (targetField.Type.Optional && r.remaining() == 0) {
		return []byte{0}, targetField.Type, nil
	}
	start := r.offset
	if err := skipWireValue(schema, r, targetField.Type, 0); err != nil {
		return nil, TypeExpr{}, fmt.Errorf("extract %s.%s: %w", curType, targetField.Name, err)
	}
	return r.data[start:r.offset], targetField.Type, nil
}

func extractWireIndex(schema *Schema, r *wireCursor, curType TypeExpr, index, maxListElements uint32) ([]byte, TypeExpr, error) {
	if curType.Kind != TypeExprList || curType.Element == nil {
		return nil, TypeExpr{}, fmt.Errorf("cannot index %s", curType)
	}
	count, err := r.u32()
	if err != nil {
		return nil, TypeExpr{}, fmt.Errorf("decode list length: %w", err)
	}
	if count > r.elementsLeft {
		return nil, TypeExpr{}, fmt.Errorf("list has %d elements; maximum is %d", count, maxListElements)
	}
	r.elementsLeft -= count
	if index >= count {
		return nil, TypeExpr{}, errors.New("list index out of range")
	}
	elemType := *curType.Element
	for range index {
		if err := skipWireValue(schema, r, elemType, 0); err != nil {
			return nil, TypeExpr{}, fmt.Errorf("skip list element: %w", err)
		}
	}
	start := r.offset
	if err := skipWireValue(schema, r, elemType, 0); err != nil {
		return nil, TypeExpr{}, fmt.Errorf("extract list element: %w", err)
	}
	return r.data[start:r.offset], elemType, nil
}

func extractWireMapKey(schema *Schema, r *wireCursor, curType TypeExpr, key []byte, maxListElements uint32) ([]byte, TypeExpr, error) {
	if curType.Kind != TypeExprMap || curType.Key == nil || curType.Value == nil {
		return nil, TypeExpr{}, fmt.Errorf("cannot index %s", curType)
	}
	count, err := r.u32()
	if err != nil {
		return nil, TypeExpr{}, fmt.Errorf("decode map length: %w", err)
	}
	if count > r.elementsLeft {
		return nil, TypeExpr{}, fmt.Errorf("map has %d entries; maximum is %d", count, maxListElements)
	}
	r.elementsLeft -= count
	keyType, valType := *curType.Key, *curType.Value
	for range count {
		kStart := r.offset
		if err := skipWireValue(schema, r, keyType, 0); err != nil {
			return nil, TypeExpr{}, fmt.Errorf("decode map key: %w", err)
		}
		kBytes := r.data[kStart:r.offset]
		vStart := r.offset
		if err := skipWireValue(schema, r, valType, 0); err != nil {
			return nil, TypeExpr{}, fmt.Errorf("decode map value: %w", err)
		}
		if bytes.Equal(kBytes, key) {
			return r.data[vStart:r.offset], valType, nil
		}
	}
	return nil, TypeExpr{}, errors.New("map key not found")
}

func skipWireValue(schema *Schema, r *wireCursor, typ TypeExpr, depth int) error {
	if depth > maxPipelineNestingDepth {
		return errors.New("value is too deeply nested")
	}
	if typ.Optional {
		b, err := r.readByte()
		if err != nil {
			return err
		}
		switch b {
		case 0:
			return nil
		case 1:
			typ.Optional = false
		default:
			return fmt.Errorf("invalid boolean tag %d", b)
		}
	}
	switch typ.Kind {
	case TypeExprPrimitive:
		switch typ.Name {
		case "void":
			return nil
		case "bool":
			b, err := r.readByte()
			if err != nil {
				return err
			}
			if b != 0 && b != 1 {
				return fmt.Errorf("invalid boolean tag %d", b)
			}
			return nil
		case "i32", "i64":
			_, err := r.varint()
			return err
		case "u32", "u64":
			_, err := r.uvarint()
			return err
		case "f64":
			_, err := r.take(8)
			return err
		case "string", "bytes":
			n, err := r.u32()
			if err != nil {
				return err
			}
			_, err = r.take(int(n))
			return err
		case "time":
			if _, err := r.varint(); err != nil {
				return err
			}
			_, err := r.u32()
			return err
		default:
			return fmt.Errorf("unknown primitive %q", typ.Name)
		}
	case TypeExprList:
		if typ.Element == nil {
			return errors.New("list has no element type")
		}
		n, err := r.u32()
		if err != nil {
			return err
		}
		if n > r.elementsLeft {
			return errors.New("total list elements exceed limit")
		}
		r.elementsLeft -= n
		for range n {
			if err := skipWireValue(schema, r, *typ.Element, depth+1); err != nil {
				return err
			}
		}
		return nil
	case TypeExprMap:
		if typ.Key == nil || typ.Value == nil {
			return errors.New("map has no key or value type")
		}
		n, err := r.u32()
		if err != nil {
			return err
		}
		if n > r.elementsLeft {
			return errors.New("total map entries exceed limit")
		}
		r.elementsLeft -= n
		for range n {
			if err := skipWireValue(schema, r, *typ.Key, depth+1); err != nil {
				return err
			}
			if err := skipWireValue(schema, r, *typ.Value, depth+1); err != nil {
				return err
			}
		}
		return nil
	case TypeExprNamed:
		t := plugimpl.LookupType(schema, typ.Name)
		if t == nil {
			return fmt.Errorf("unknown schema type %q", typ.Name)
		}
		switch t.Kind {
		case TypeNewtype:
			return skipWireValue(schema, r, plugimpl.PrimitiveType(t.Underlying), depth+1)
		case TypeRecord:
			size, err := r.u32()
			if err != nil {
				return err
			}
			_, err = r.take(int(size))
			return err
		case TypeSum:
			if _, err := r.take(4); err != nil {
				return err
			}
			size, err := r.u32()
			if err != nil {
				return err
			}
			_, err = r.take(int(size))
			return err
		default:
			return fmt.Errorf("unsupported schema type kind %v", t.Kind)
		}
	default:
		return fmt.Errorf("unsupported type expression kind %v", typ.Kind)
	}
}

type wireCursor struct {
	data         []byte
	offset       int
	limit        int
	elementsLeft uint32
}

func (c *wireCursor) remaining() int { return c.limit - c.offset }

func (c *wireCursor) readByte() (byte, error) {
	if c.offset >= c.limit {
		return 0, io.ErrUnexpectedEOF
	}
	b := c.data[c.offset]
	c.offset++
	return b, nil
}

func (c *wireCursor) take(n int) ([]byte, error) {
	if n < 0 || n > c.limit-c.offset {
		return nil, io.ErrUnexpectedEOF
	}
	v := c.data[c.offset : c.offset+n]
	c.offset += n
	return v, nil
}

func (c *wireCursor) uvarint() (uint64, error) {
	v, n := binary.Uvarint(c.data[c.offset:c.limit])
	if n == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if n < 0 {
		return 0, errors.New("unsigned varint overflows 64 bits")
	}
	c.offset += n
	return v, nil
}

func (c *wireCursor) varint() (int64, error) {
	v, n := binary.Varint(c.data[c.offset:c.limit])
	if n == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if n < 0 {
		return 0, errors.New("signed varint overflows 64 bits")
	}
	c.offset += n
	return v, nil
}

func (c *wireCursor) u32() (uint32, error) {
	v, err := c.uvarint()
	if err != nil {
		return 0, err
	}
	if v > math.MaxUint32 {
		return 0, fmt.Errorf("unsigned integer %d overflows u32", v)
	}
	return uint32(v), nil
}
