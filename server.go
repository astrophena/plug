// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"go.astrophena.name/plug/plugimpl"
)

// Server serves the methods in a schema.
type Server struct {
	schema       *Schema
	limits       Limits
	compression  bool
	strictSchema bool
	security     Security
	observeCall  CallObserver
	reportError  ErrorReporter

	handlersMu sync.Mutex
	handlers   map[uint32]*handlerEntry
	sealed     atomic.Bool

	compressionPool compressionPool

	shutdownMu   sync.RWMutex
	shuttingDown bool
	shutdownDone chan struct{}
	serverCtx    context.Context
	cancelCalls  context.CancelFunc
	activeCalls  sync.WaitGroup
}

// A handlerEntry is shared by all calls and stays immutable after registration.
type handlerEntry struct {
	info *Method
	reg  plugimpl.Handler
}

// NewServer creates a server with an independent copy of schema.
func NewServer(schema *Schema, opts ServerOptions) (*Server, error) {
	schema, limits, err := prepareSchema(schema, opts.Limits)
	if err != nil {
		return nil, err
	}

	serverCtx, cancelCalls := context.WithCancel(context.Background())
	return &Server{
		schema:       schema,
		limits:       limits,
		compression:  opts.Compression,
		strictSchema: opts.StrictSchema,
		security:     opts.Security,
		observeCall:  opts.ObserveCall,
		reportError:  opts.ReportError,
		handlers:     make(map[uint32]*handlerEntry),
		serverCtx:    serverCtx,
		cancelCalls:  cancelCalls,
		shutdownDone: make(chan struct{}),
	}, nil
}

// Schema returns an independent copy of the server's schema.
func (s *Server) Schema() *Schema { return plugimpl.CopySchema(s.schema) }

// Limits returns the server's resource limits.
func (s *Server) Limits() Limits { return s.limits }

// Context returns the server's context, canceled by [Server.Shutdown].
func (s *Server) Context() context.Context { return s.serverCtx }

// Shutdown rejects new calls and cancels [Server.Context] and binary calls.
// It waits for active handlers to return or ctx to expire.
// Repeated calls wait for the same shutdown.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil {
		return fmt.Errorf("plug: server is nil")
	}

	s.shutdownMu.Lock()
	if !s.shuttingDown {
		s.shuttingDown = true
		s.cancelCalls()
		go func() {
			s.activeCalls.Wait()
			close(s.shutdownDone)
		}()
	}
	s.shutdownMu.Unlock()

	select {
	case <-s.shutdownDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// trackConnectionCall registers work for Server.Shutdown to wait for.
func (s *Server) trackConnectionCall(parentCtx context.Context) (context.Context, context.CancelFunc, error) {
	// serveConn links parentCtx to server shutdown once for the whole connection.
	if err := s.addActiveCall(); err != nil {
		return nil, nil, err
	}

	callCtx, cancel := context.WithCancel(parentCtx)
	return callCtx, cancel, nil
}

func (s *Server) finishConnectionCall(cancel context.CancelFunc) {
	cancel()
	s.activeCalls.Done()
}

func (s *Server) addActiveCall() error {
	s.shutdownMu.RLock()
	defer s.shutdownMu.RUnlock()

	if s.shuttingDown {
		return fmt.Errorf("plug: server is shutting down")
	}

	s.activeCalls.Add(1)
	return nil
}

// RegisterHandlers validates and registers handlers atomically.
// Registration closes after a successful [Server.Seal].
func (s *Server) RegisterHandlers(handlers ...plugimpl.Handler) error {
	if s == nil {
		return fmt.Errorf("plug: server is nil")
	}

	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	if s.sealed.Load() {
		return fmt.Errorf("plug: cannot register handlers after serving started")
	}

	staged := make(map[uint32]*handlerEntry, len(handlers))
	for _, h := range handlers {
		info, err := plugimpl.ResolveMethod(h.Schema, s.schema, h.ID, h.Raw)
		if err != nil {
			return err
		}
		if err := validateHandler(info, h); err != nil {
			return err
		}
		if prev, ok := s.handlers[h.ID]; ok {
			return fmt.Errorf("plug: method %s already has handler %s", info.Name, prev.info.Name)
		}
		if _, ok := staged[h.ID]; ok {
			return fmt.Errorf("plug: duplicate handler for method %s", info.Name)
		}
		staged[h.ID] = &handlerEntry{
			info: info,
			reg:  h,
		}
	}

	maps.Copy(s.handlers, staged)
	return nil
}

func validateHandler(info *Method, h plugimpl.Handler) error {
	if h.Decode == nil {
		return fmt.Errorf("plug: request decoder for method %s (0x%08x) is nil", info.Name, h.ID)
	}
	if h.Raw {
		if h.HandleRaw == nil {
			if h.Field != "" {
				return fmt.Errorf("plug: handler for method %s (%s) is nil", info.Name, h.Field)
			}
			return fmt.Errorf("plug: raw handler for method %s (0x%08x) is nil", info.Name, h.ID)
		}
		if h.Handle != nil || h.Encode != nil || h.Typed != nil {
			return fmt.Errorf("plug: raw method %s (0x%08x) has framed callbacks", info.Name, h.ID)
		}
		return nil
	}
	if h.Handle == nil {
		if h.Field != "" {
			return fmt.Errorf("plug: handler for method %s (%s) is nil", info.Name, h.Field)
		}
		return fmt.Errorf("plug: handler for method %s (0x%08x) is nil", info.Name, h.ID)
	}
	if h.Typed == nil {
		return fmt.Errorf("plug: typed handler for method %s (0x%08x) is nil", info.Name, h.ID)
	}
	if h.Encode == nil {
		return fmt.Errorf("plug: response encoder for method %s (0x%08x) is nil", info.Name, h.ID)
	}
	if h.HandleRaw != nil {
		return fmt.Errorf("plug: method %s (0x%08x) has a raw handler", info.Name, h.ID)
	}
	return nil
}

func (s *Server) safeObserveCall(ctx context.Context, event CallEvent) {
	if s.observeCall == nil {
		return
	}
	ignorePanic(func() { s.observeCall(ctx, event) })
}

func (s *Server) safeReportError(ctx context.Context, event ErrorEvent) {
	if s.reportError == nil {
		return
	}
	ignorePanic(func() { s.reportError(ctx, event) })
}

func ignorePanic(run func()) {
	defer func() { recover() }()
	run()
}

// Serve serves accepted connections until ctx is canceled or listener fails.
// It takes ownership of listener and accepted connections.
func (s *Server) Serve(ctx context.Context, listener net.Listener) (err error) {
	if s == nil {
		return fmt.Errorf("plug: server is nil")
	}
	if listener == nil {
		return fmt.Errorf("plug: listener is nil")
	}
	if err := s.Seal(); err != nil {
		return errors.Join(err, listener.Close())
	}
	serveCtx, cancelServe := context.WithCancel(ctx)

	var (
		connections       sync.WaitGroup
		closeListenerOnce sync.Once
		closeListenerErr  error
	)

	closeListener := func() {
		closeListenerOnce.Do(func() { closeListenerErr = listener.Close() })
	}
	stop := context.AfterFunc(serveCtx, closeListener)
	defer func() {
		cancelServe()
		stop()
		closeListener()
		err = errors.Join(err, closeListenerErr)
		connections.Wait()
	}()

	for {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			if ctx.Err() != nil || errors.Is(acceptErr, net.ErrClosed) {
				return nil
			}
			return acceptErr
		}
		connections.Go(func() { s.serveConn(serveCtx, conn) })
	}
}

// ServeConn serves conn until it closes or ctx is canceled.
// It takes ownership of conn.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) error {
	if s == nil {
		return fmt.Errorf("plug: server is nil")
	}
	if conn == nil {
		return fmt.Errorf("plug: connection is nil")
	}
	if err := s.Seal(); err != nil {
		return errors.Join(err, conn.Close())
	}
	return s.serveConn(ctx, conn)
}

// Seal checks for missing handlers and authorizers, closing registration on success.
// Serving and [Server.Invoke] call it automatically.
// Calls after success do nothing.
func (s *Server) Seal() error {
	if s == nil {
		return fmt.Errorf("plug: server is nil")
	}
	if s.sealed.Load() {
		return nil
	}

	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()

	if s.sealed.Load() {
		return nil
	}

	var missing []string
	for _, method := range s.schema.Methods {
		if _, ok := s.handlers[method.ID]; !ok {
			missing = append(missing, method.Name)
		}
	}
	slices.Sort(missing)
	if len(missing) > 0 {
		return fmt.Errorf("plug: missing handlers for %s", strings.Join(missing, ", "))
	}

	for _, method := range s.schema.Methods {
		if !method.Public && s.security.Authorize == nil {
			return fmt.Errorf("plug: method %s requires permission %q but no authorizer is configured", method.Name, method.Permission)
		}
	}

	s.sealed.Store(true)
	return nil
}

type acceptedConn struct {
	ctx         context.Context
	principal   Principal
	compression bool
	pipelines   bool
	serve       bool
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn) (err error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		stop()
		if ctx.Err() != nil {
			err = nil
		}
	}()

	accepted, err := s.acceptClient(ctx, conn)
	if err != nil || !accepted.serve {
		return errors.Join(err, conn.Close())
	}

	return s.serveFrames(accepted.ctx, conn, accepted.principal, accepted.compression, accepted.pipelines)
}

func (s *Server) rejectHandshake(ctx context.Context, conn net.Conn, status handshakeStatus, err error) (acceptedConn, error) {
	s.safeReportError(ctx, ErrorEvent{
		Stage: StageHandshake,
		Err:   err,
	})
	return acceptedConn{}, writeServerHello(conn, status, s.schema, true)
}

func (s *Server) acceptClient(ctx context.Context, conn net.Conn) (acceptedConn, error) {
	principal, _ := PrincipalFromContext(ctx)
	if s.security.Authenticate != nil {
		var err error
		principal, err = s.security.Authenticate(ctx, conn)
		if err != nil {
			s.safeReportError(ctx, ErrorEvent{
				Stage: StageAuthenticate,
				Err:   err,
			})
			return acceptedConn{}, err
		}
		ctx = WithPrincipal(ctx, principal)
	}

	hello, err := readClientHello(conn)
	if err != nil {
		if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
			s.safeReportError(ctx, ErrorEvent{
				Stage: StageHandshake,
				Err:   err,
			})
		}
		return acceptedConn{}, err
	}
	if hello.version != wireVersion {
		return s.rejectHandshake(ctx, conn, statusBadVersion, fmt.Errorf("unsupported client wire version %d", hello.version))
	}
	if hello.inspect {
		return acceptedConn{}, writeServerHello(conn, statusOK, s.schema, true)
	}
	if hello.family != [hashPrefixSize]byte(s.schema.Family[:hashPrefixSize]) {
		return s.rejectHandshake(ctx, conn, statusSchemaMismatch, fmt.Errorf("schema family mismatch"))
	}
	if (hello.strict || s.strictSchema) && hello.fingerprint != [hashPrefixSize]byte(s.schema.Fingerprint[:hashPrefixSize]) {
		return s.rejectHandshake(ctx, conn, statusSchemaMismatch, fmt.Errorf("strict schema fingerprint mismatch"))
	}
	if hello.compression && !s.compression {
		return s.rejectHandshake(ctx, conn, statusNoZstd, fmt.Errorf("zstd compression is unsupported"))
	}
	if err := writeServerHello(conn, statusOK, s.schema, false); err != nil {
		s.safeReportError(ctx, ErrorEvent{
			Stage: StageHandshake,
			Err:   err,
		})
		return acceptedConn{}, err
	}
	return acceptedConn{
		ctx:         ctx,
		principal:   principal,
		compression: hello.compression,
		pipelines:   hello.pipelines,
		serve:       true,
	}, nil
}

func (s *Server) serveFrames(ctx context.Context, conn net.Conn, principal Principal, compression, pipelines bool) error {
	callCtx, cancelCalls := context.WithCancel(ctx)
	stopShutdown := context.AfterFunc(s.serverCtx, cancelCalls)
	defer func() {
		stopShutdown()
		cancelCalls()
	}()

	r := bufio.NewReaderSize(conn, 32*1024)
	f := newFramer(conn, r, s.limits, compression)
	f.compression.pool = &s.compressionPool
	defer f.close()
	calls := newConnCalls(s.limits.MaxConcurrentCalls, s.limits.MaxConcurrentPipelines)

	var (
		serveErr error
		requests uint64
		rawDone  bool
	)

	for {
		fr, err := f.readFrame()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				s.safeReportError(ctx, ErrorEvent{
					Stage: StageReadFrame,
					Err:   err,
				})
			}
			serveErr = err
			break
		}
		if fr.requestID == 0 {
			serveErr = s.rejectFrame(ctx, f, fr.requestID, Method{}, principal, "request uses reserved ID zero")
			break
		}

		if fr.kind == frameCancel {
			if len(fr.payload) != 0 {
				serveErr = s.rejectFrame(ctx, f, fr.requestID, Method{}, principal, "cancel frame has a payload")
				break
			}
			calls.cancel(fr.requestID)
			continue
		}
		if fr.kind == framePipeline {
			if !pipelines {
				serveErr = s.rejectFrame(ctx, f, fr.requestID, Method{}, principal, "pipeline frame was not negotiated")
				break
			}
			requests++
			serveErr = s.handlePipelineFrame(ctx, callCtx, conn, f, calls, fr, requests, principal)
			if serveErr != nil {
				break
			}
			continue
		}
		if fr.kind != frameRequest {
			serveErr = s.rejectFrame(ctx, f, fr.requestID, Method{}, principal, fmt.Sprintf("client sent invalid frame kind %d", fr.kind))
			break
		}
		requests++

		entry, ok := s.handlers[fr.code]
		if ok && entry.reg.Raw {
			if requests != 1 || calls.activeCount() != 0 {
				serveErr = s.rejectFrame(ctx, f, fr.requestID, *entry.info, principal, "raw method must be the first request on a dedicated connection")
				break
			}
			serveErr = s.serveRawCall(callCtx, conn, r, f, fr, entry)
			rawDone = serveErr == nil
			break
		}

		if !calls.tryAcquireSlot() {
			if err := f.writeProtocolError(fr.requestID, ErrorInternal, "maximum concurrent calls reached"); err != nil {
				serveErr = err
				break
			}
			continue
		}

		if !ok {
			calls.releaseSlot()
			_, msg := s.reportUnknownMethod(ctx, fr.code, principal)
			if err := f.writeProtocolError(fr.requestID, ErrorUnimplemented, msg); err != nil {
				serveErr = err
				break
			}
			continue
		}

		requestCtx, cancel, trackErr := s.trackConnectionCall(callCtx)
		if trackErr != nil {
			calls.releaseSlot()
			if err := f.writeProtocolError(fr.requestID, ErrorInternal, "server is shutting down"); err != nil {
				serveErr = err
				break
			}
			continue
		}

		call := activeCall{
			sequence: requests,
			cancel:   cancel,
		}
		if !calls.add(fr.requestID, call) {
			calls.releaseSlot()
			s.finishConnectionCall(cancel)
			serveErr = s.rejectFrame(ctx, f, fr.requestID, Method{}, principal, "duplicate active request ID")
			break
		}

		go s.serveCall(requestCtx, conn, f, calls, call, fr.requestID, fr.payload, entry)
	}

	calls.cancelAll()
	closeErr := conn.Close()
	if rawDone {
		return nil
	}
	if ctx.Err() != nil || errors.Is(serveErr, io.EOF) || errors.Is(serveErr, net.ErrClosed) {
		return nil
	}
	return errors.Join(serveErr, closeErr)
}

func (s *Server) reportUnknownMethod(ctx context.Context, id uint32, principal Principal) (Method, string) {
	info, _ := plugimpl.LookupMethod(s.schema, id)
	msg := fmt.Sprintf("unknown method 0x%08x", id)
	s.safeReportError(ctx, ErrorEvent{
		Stage:     StageUnknownMethod,
		Method:    info,
		Principal: principal,
		Err:       errors.New(msg),
	})
	return info, msg
}

func (s *Server) serveCall(
	ctx context.Context,
	conn net.Conn,
	f *framer,
	calls *connCalls,
	call activeCall,
	id uint64,
	payload []byte,
	entry *handlerEntry,
) {
	defer s.activeCalls.Done()
	defer calls.releaseSlot()
	result := invokeSafely(func() callResult {
		return s.invokeFramed(ctx, id, entry, payload, false)
	})
	defer result.release()

	if !calls.finish(id, call) {
		result.observe(s, payloadStats{
			size: len(result.payload),
		})
		return
	}
	if err := s.writeCallResult(ctx, f, id, entry.info, &result); err != nil || result.fatal {
		conn.Close()
	}
}

func (s *Server) writeCallResult(ctx context.Context, f *framer, id uint64, method *Method, result *callResult) error {
	stats, err := f.writeResult(id, result.kind, result.code, result.payload)
	result.observe(s, stats)
	if err != nil {
		s.reportWriteError(ctx, *method, err)
	}
	return err
}

func (s *Server) reportWriteError(ctx context.Context, method Method, err error) {
	s.safeReportError(ctx, ErrorEvent{
		Stage:  StageWriteFrame,
		Method: method,
		Err:    err,
	})
}

func (s *Server) rejectFrame(ctx context.Context, frames *framer, requestID uint64, method Method, principal Principal, message string) error {
	s.safeReportError(ctx, ErrorEvent{
		Stage:     StageValidateFrame,
		Method:    method,
		Principal: principal,
		Err:       errors.New(message),
	})
	if err := frames.writeProtocolError(requestID, ErrorBadRequest, message); err != nil {
		return errors.Join(fmt.Errorf("plug: %s", message), err)
	}
	return fmt.Errorf("plug: %s", message)
}

type connCalls struct {
	mu        sync.Mutex
	pending   map[uint64]activeCall
	slots     chan struct{}
	pipelines chan struct{}
}

type activeCall struct {
	// sequence identifies a request independently of its wire ID.
	sequence uint64
	cancel   context.CancelFunc
	// stepIDs lists step request IDs owned by a pipeline so cancel removes them atomically.
	stepIDs []uint64
}

func newConnCalls(maxConcurrent, maxPipelines uint32) *connCalls {
	return &connCalls{
		pending:   make(map[uint64]activeCall),
		slots:     make(chan struct{}, maxConcurrent),
		pipelines: make(chan struct{}, maxPipelines),
	}
}

func (a *connCalls) activeCount() int { return len(a.slots) + len(a.pipelines) }

func (a *connCalls) tryAcquireSlot() bool {
	select {
	case a.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (a *connCalls) acquireSlot(ctx context.Context) bool {
	select {
	case a.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (a *connCalls) releaseSlot() { <-a.slots }

func (a *connCalls) tryAcquirePipeline() bool {
	select {
	case a.pipelines <- struct{}{}:
		return true
	default:
		return false
	}
}

func (a *connCalls) releasePipeline() { <-a.pipelines }

func (a *connCalls) add(id uint64, call activeCall) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.pending[id]; ok {
		return false
	}
	a.pending[id] = call
	return true
}

func (a *connCalls) addPipeline(pipelineID uint64, stepIDs []uint64, call activeCall, stepCancels []context.CancelFunc) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.pending[pipelineID]; ok {
		return false
	}
	for _, id := range stepIDs {
		if _, ok := a.pending[id]; ok {
			return false
		}
	}
	call.stepIDs = stepIDs
	a.pending[pipelineID] = call
	for i, id := range stepIDs {
		a.pending[id] = activeCall{
			sequence: call.sequence,
			cancel:   stepCancels[i],
		}
	}
	return true
}

// cancel suppresses the response.
// Capacity remains reserved until the handler finishes.
func (a *connCalls) cancel(id uint64) {
	a.mu.Lock()
	call, ok := a.pending[id]
	if ok {
		a.removeLocked(id, call)
	}
	a.mu.Unlock()
	if ok {
		call.cancel()
	}
}

func (a *connCalls) removeLocked(id uint64, call activeCall) {
	delete(a.pending, id)
	for _, stepID := range call.stepIDs {
		if step, exists := a.pending[stepID]; exists && step.sequence == call.sequence {
			delete(a.pending, stepID)
		}
	}
}

func (a *connCalls) finish(id uint64, call activeCall) bool {
	current := a.remove(id, call.sequence)
	call.cancel()
	return current
}

// remove leaves a newer request alone if the peer has reused id after cancellation.
func (a *connCalls) remove(id uint64, sequence uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	call, ok := a.pending[id]
	if !ok || call.sequence != sequence {
		return false
	}
	a.removeLocked(id, call)
	return true
}

func (a *connCalls) cancelAll() {
	a.mu.Lock()
	calls := a.pending
	a.pending = nil
	a.mu.Unlock()

	for _, call := range calls {
		call.cancel()
	}
}
