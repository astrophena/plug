// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"time"

	"go.astrophena.name/plug/plugimpl"
)

// Invoke calls method's handler without encoding or copying values.
// The Go request and response types must match the registered handler.
// Declared errors are returned unchanged.
//
// The handler receives ctx unchanged.
// Derive ctx from [Server.Context] for shutdown cancellation.
func (s *Server) Invoke[Request, Response any](
	ctx context.Context,
	rpc plugimpl.RPC[Request, Response],
	req Request,
) (Response, error) {
	var zero Response

	if s == nil {
		return zero, fmt.Errorf("plug: server is nil")
	}
	if err := rpc.Validate(s.schema); err != nil {
		return zero, err
	}
	if err := s.Seal(); err != nil {
		return zero, err
	}

	entry := s.handlers[rpc.ID()]
	handle, ok := entry.reg.Typed.(func(context.Context, Request) (Response, error))
	if !ok || handle == nil {
		return zero, fmt.Errorf("plug: method %s has different Go request or response types", entry.info.Name)
	}

	if err := s.addActiveCall(); err != nil {
		return zero, err
	}

	defer s.activeCalls.Done()

	call := s.newCall(ctx, entry.info)
	var (
		resp    Response
		callErr error
	)
	result := invokeSafely(func() callResult {
		// Public calls need no request boxing for the authorizer.
		if !entry.info.Public {
			if result, ok := call.authorize(req); !ok {
				return result
			}
		}
		duration, err, panicErr := call.run(func() error {
			var err error
			resp, err = handle(ctx, req)
			return err
		})
		if panicErr != nil {
			return call.internal(StageHandler, panicErr, duration, "internal server error")
		}
		if err != nil {
			if result, ok := call.localError(entry.reg.Errors, err, duration); ok {
				callErr = err
				return result
			}
			return call.internal(StageHandler, err, duration, "internal server error")
		}
		return call.succeed(callResult{
			kind: frameResponse,
		}, duration)
	})
	result.observe(s, payloadStats{})
	if result.kind == frameProtocolError {
		return zero, &RemoteError{
			Code:    ErrorCode(result.code),
			Message: string(result.payload),
		}
	}
	if callErr != nil {
		return zero, callErr
	}
	return resp, nil
}

func (c *callState) localError(codec plugimpl.ErrorCodec, err error, duration time.Duration) (callResult, bool) {
	if codec.Match == nil {
		return callResult{}, false
	}
	id, value, ok := codec.Match(err)
	if !ok || value == nil {
		return callResult{}, false
	}

	return c.complete(callResult{
		kind: frameApplicationError,
		code: id,
	}, duration, CallApplicationError, err), true
}

type callResult struct {
	kind       frameKind
	code       uint32
	payload    []byte
	enc        *plugimpl.Encoder
	fatal      bool
	observeCtx context.Context
	event      CallEvent
}

func (r *callResult) release() {
	if r.enc != nil {
		plugimpl.ReleaseEncoder(r.enc)
		r.enc = nil
		r.payload = nil
	}
}

func (r *callResult) observe(s *Server, stats payloadStats) {
	if r.observeCtx == nil {
		return
	}
	r.event.PayloadSize = stats.size
	r.event.Compressed = stats.compressed
	r.event.CompressedSize = stats.compressedSize
	s.safeObserveCall(r.observeCtx, r.event)
	r.observeCtx = nil
}

func (s *Server) invokeFramed(ctx context.Context, requestID uint64, entry *handlerEntry, payload []byte, suppressResponse bool) callResult {
	call, request, result, ok := s.beginCall(ctx, requestID, entry, payload)
	if !ok {
		return result
	}

	var response any
	duration, callErr, panicErr := call.run(func() error {
		var err error
		response, err = entry.reg.Handle(ctx, request)
		return err
	})
	if panicErr != nil {
		return call.internal(StageHandler, panicErr, duration, "internal server error")
	}
	if callErr != nil {
		if result, ok := call.applicationError(entry.reg.Errors, callErr, duration); ok {
			return result
		}
		return call.internal(StageHandler, callErr, duration, "internal server error")
	}

	enc, err := entry.reg.Encode(response, s.limits.MaxListElements)
	if err != nil {
		return call.internal(
			StageEncodeResponse,
			err,
			duration,
			fmt.Sprintf("encode %s response: %v", entry.info.Name, err),
		)
	}
	if !suppressResponse {
		if err := checkFrameSize(frame{
			kind:      frameResponse,
			requestID: requestID,
			payload:   enc.Data(),
		}, s.limits.MaxFrameSize); err != nil {
			plugimpl.ReleaseEncoder(enc)
			return call.internal(
				StageEncodeResponse,
				err,
				duration,
				fmt.Sprintf("encode %s response: %v", entry.info.Name, err),
			)
		}
	}
	return call.succeed(callResult{
		kind:    frameResponse,
		payload: enc.Data(),
		enc:     enc,
	}, duration)
}

func invokeSafely(invoke func() callResult) (result callResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = protocolResult(ErrorInternal, "internal server error", false)
		}
	}()
	return invoke()
}

func protocolResult(code ErrorCode, message string, fatal bool) callResult {
	return callResult{
		kind:    frameProtocolError,
		code:    uint32(code),
		payload: []byte(strings.ToValidUTF8(message, "")),
		fatal:   fatal,
	}
}

type callState struct {
	server       *Server
	ctx          context.Context
	requestID    uint64
	method       *Method
	principal    Principal
	hasPrincipal bool
	started      time.Time
}

func (s *Server) beginCall(
	ctx context.Context,
	requestID uint64,
	entry *handlerEntry,
	payload []byte,
) (callState, any, callResult, bool) {
	c := s.newCall(ctx, entry.info)
	c.requestID = requestID
	request, err := entry.reg.Decode(payload, s.limits.MaxListElements, s.limits.MaxDecodeBytes)
	if err != nil {
		return c, request, c.reject(
			StageDecodeRequest,
			err,
			ErrorBadRequest,
			fmt.Sprintf("decode %s request: %v", entry.info.Name, err),
			true,
		), false
	}
	result, ok := c.authorize(request)
	return c, request, result, ok
}

func (s *Server) newCall(ctx context.Context, method *Method) callState {
	principal, found := PrincipalFromContext(ctx)
	c := callState{
		server:       s,
		ctx:          ctx,
		method:       method,
		principal:    principal,
		hasPrincipal: found,
	}
	if s.observeCall != nil {
		c.started = time.Now()
	}
	return c
}

func (c *callState) authorize(request any) (callResult, bool) {
	if c.method.Public {
		return callResult{}, true
	}

	if !c.hasPrincipal {
		err := fmt.Errorf("method requires an authenticated principal")
		return c.reject(
			StageAuthorize,
			err,
			ErrorUnauthenticated,
			"method requires an authenticated principal",
			false,
		), false
	}
	if err := c.server.security.Authorize(c.ctx, c.principal, c.method.Permission, *c.method, request); err != nil {
		return c.reject(
			StageAuthorize,
			err,
			ErrorPermissionDenied,
			"permission denied",
			false,
		), false
	}
	return callResult{}, true
}

func (c *callState) protocolError(code ErrorCode, message string, fatal bool) callResult {
	if c.requestID != 0 {
		message = fitProtocolErrorMessage(c.requestID, c.server.limits.MaxFrameSize, message)
	}
	return protocolResult(code, message, fatal)
}

func (c *callState) reject(
	stage ErrorStage,
	err error,
	code ErrorCode,
	message string,
	fatal bool,
) callResult {
	c.report(stage, err)
	return c.complete(c.protocolError(code, message, fatal), 0, CallRejected, err)
}

func (c *callState) applicationError(codec plugimpl.ErrorCodec, err error, duration time.Duration) (callResult, bool) {
	if codec.Encode == nil {
		return callResult{}, false
	}
	id, enc, ok := plugimpl.EncodeError(codec, err, c.server.limits.MaxListElements)
	if !ok {
		return callResult{}, false
	}
	if encodeErr := enc.Err(); encodeErr != nil {
		plugimpl.ReleaseEncoder(enc)
		return c.internal(
			StageEncodeResponse,
			encodeErr,
			duration,
			fmt.Sprintf("encode %s application error: %v", c.method.Name, encodeErr),
		), true
	}
	if sizeErr := checkFrameSize(frame{
		kind:      frameApplicationError,
		requestID: c.requestID,
		code:      id,
		payload:   enc.Data(),
	}, c.server.limits.MaxFrameSize); sizeErr != nil {
		plugimpl.ReleaseEncoder(enc)
		return c.internal(
			StageEncodeResponse,
			sizeErr,
			duration,
			fmt.Sprintf("encode %s application error: %v", c.method.Name, sizeErr),
		), true
	}
	return c.complete(callResult{
		kind:    frameApplicationError,
		code:    id,
		payload: enc.Data(),
		enc:     enc,
	}, duration, CallApplicationError, err), true
}

func (c *callState) internal(stage ErrorStage, err error, duration time.Duration, message string) callResult {
	c.report(stage, err)
	return c.complete(c.protocolError(ErrorInternal, message, false), duration, CallInternalError, err)
}

func (c *callState) succeed(result callResult, duration time.Duration) callResult {
	return c.complete(result, duration, CallSucceeded, nil)
}

func (c *callState) report(stage ErrorStage, err error) {
	c.server.safeReportError(c.ctx, ErrorEvent{
		Stage:     stage,
		Method:    *c.method,
		Principal: c.principal,
		Err:       err,
	})
}

func (c *callState) complete(result callResult, duration time.Duration, outcome CallOutcome, err error) callResult {
	if c.server.observeCall == nil {
		return result
	}
	result.observeCtx = c.ctx
	result.event = CallEvent{
		Method:          *c.method,
		Principal:       c.principal,
		HasPrincipal:    c.hasPrincipal,
		Duration:        time.Since(c.started),
		HandlerDuration: duration,
		Outcome:         outcome,
		Err:             err,
	}
	return result
}

func (c *callState) run(handler func() error) (duration time.Duration, err, panicErr error) {
	var started time.Time
	if c.server.observeCall != nil {
		started = time.Now()
	}
	defer func() {
		if !started.IsZero() {
			duration = time.Since(started)
		}
		if recovered := recover(); recovered != nil {
			panicErr = fmt.Errorf("panic: %v\n%s", recovered, debug.Stack())
		}
	}()
	err = handler()
	return duration, err, panicErr
}
