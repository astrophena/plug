// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import {
  equal,
  hex,
  type Limits,
  normalizeLimits,
  type ResolvedLimits,
  utf8,
  Writer,
} from "./binary.ts"
import { decode, encode } from "./codec.ts"
import {
  JSONNumber,
  objectValue,
  parseJSON,
  readBody,
  stringifyJSON,
} from "./json.ts"
import { assemblePipelineRequest, decodePipeline } from "./pipeline.ts"
import {
  ApplicationError,
  ByteBuffer,
  type Compression,
  ErrorCode,
  errorMessage,
  type Frame,
  frameBytes,
  type InputField,
  type Method,
  plugMagic,
  protocolFailure,
  RemoteError,
  readFrame,
  type Service,
  UnknownApplicationError,
} from "./protocol.ts"
import {
  type ByteSink,
  type Connection,
  RawConnection,
  RawStream,
} from "./raw.ts"
import {
  attachSocket,
  type Socket,
  type SocketAttachment,
  socketSink,
} from "./websocket.ts"

/** CallContext carries caller identity and cancellation. */
export interface CallContext {
  signal: AbortSignal
  principal: unknown
  method: Method
}

/** Handler is the runtime signature behind generated handlers. */
export type Handler = (
  ctx: CallContext,
  req: unknown,
  stream?: RawStream,
) => unknown | Promise<unknown>

/** ServerOptions sets limits and authorization policy. */
export interface ServerOptions {
  limits?: Partial<Limits>
  strictSchema?: boolean
  compression?: Compression
  /** authorize must throw to deny a restricted call. */
  authorize?: (
    ctx: CallContext,
    permission: string,
    req: unknown,
  ) => void | Promise<void>
  /** reportError observes unexpected failures; thrown errors are ignored. */
  reportError?: (err: unknown, method?: Method) => void
}

/** SessionOptions supplies caller identity for a native session. */
export interface SessionOptions {
  principal?: unknown
}

interface ServerMetadata {
  family: Uint8Array
  fingerprint: Uint8Array
  source: Uint8Array
  methods: ReadonlyMap<number, Method>
}

/** Server serves registered handlers over native RPC and HTTP. */
export class Server {
  readonly service: Service
  readonly options: ServerOptions
  readonly limits: ResolvedLimits
  private metadata: ServerMetadata
  private handlers: Readonly<Record<string, Handler>>
  private sessions = new Set<ServerSession>()
  private running = new Set<Promise<unknown>>()
  private abort = new AbortController()

  constructor(
    service: Service,
    handlers: Readonly<Record<string, Handler>>,
    options: ServerOptions = {},
  ) {
    this.service = service
    this.options = options
    this.limits = normalizeLimits(options.limits)

    if (!service.source?.length || !service.source.isWellFormed()) {
      throw new Error("server requires canonical schema text of at most 16 MiB")
    }
    const source = utf8.encode(service.source)
    if (source.length > 16 * 1024 * 1024) {
      throw new Error("server requires canonical schema text of at most 16 MiB")
    }

    const names = new Set<string>()
    const methods = new Map<number, Method>()
    for (const method of service.methods) {
      if (names.has(method.name) || methods.has(method.id)) {
        throw new Error("duplicate service methods")
      }
      names.add(method.name)
      methods.set(method.id, method)
      if (typeof handlers[method.name] !== "function") {
        throw new Error(`missing handler for ${method.name}`)
      }
      if (!method.public && !options.authorize) {
        throw new Error("restricted methods require an authorizer")
      }
    }
    for (const name of Object.keys(handlers)) {
      if (!names.has(name)) throw new Error(`unknown handler ${name}`)
    }

    this.metadata = {
      family: hex(service.family),
      fingerprint: hex(service.fingerprint),
      source,
      methods,
    }
    this.handlers = Object.freeze({ ...handlers })
  }

  /**
   * session takes ownership of a transport sink.
   * feed calls may overlap.
   */
  session(sink: ByteSink, opts: SessionOptions = {}): ServerSession {
    if (this.abort.signal.aborted) throw new Error("server shut down")
    const session = new ServerSession(
      this,
      sink,
      opts,
      () => this.sessions.delete(session),
      this.metadata,
    )
    this.sessions.add(session)
    return session
  }

  /** invoke authorizes and dispatches a decoded request. */
  invoke(
    method: Method,
    req: unknown,
    principal?: unknown,
    signal?: AbortSignal,
    stream?: RawStream,
  ): Promise<unknown> {
    if (this.abort.signal.aborted) {
      return Promise.reject(
        new RemoteError(ErrorCode.Internal, "server shut down"),
      )
    }
    if (!this.service.methods.includes(method)) {
      return Promise.reject(
        new RemoteError(ErrorCode.Unimplemented, "unknown method"),
      )
    }

    const callSignal = signal
      ? AbortSignal.any([signal, this.abort.signal])
      : this.abort.signal
    const ctx: CallContext = { signal: callSignal, principal, method }

    const result = (async () => {
      if (!method.public) {
        callSignal.throwIfAborted()
        if (principal == null) {
          throw new RemoteError(
            ErrorCode.Unauthenticated,
            "authentication required",
          )
        }
        try {
          await this.options.authorize!(ctx, method.permission, req)
        } catch (err) {
          if (err instanceof RemoteError) throw err
          throw new RemoteError(ErrorCode.PermissionDenied, "permission denied")
        }
      }
      callSignal.throwIfAborted()
      return this.handlers[method.name]!(ctx, req, stream)
    })()

    this.running.add(result)
    const done = () => this.running.delete(result)
    result.then(done, done)
    return result
  }

  /** shutdown closes sessions, aborts calls, and waits for running handlers. */
  async shutdown(signal?: AbortSignal): Promise<void> {
    this.abort.abort(new Error("server shut down"))
    for (const session of this.sessions) {
      session.close(new Error("server shut down"))
    }
    const done = Promise.allSettled([...this.running]).then(() => {})
    if (!signal) return await done
    signal.throwIfAborted()
    await new Promise<void>((resolve, reject) => {
      const abort = () => reject(signal.reason)
      signal.addEventListener("abort", abort, { once: true })
      done.then(() => {
        signal.removeEventListener("abort", abort)
        resolve()
      })
    })
  }

  /** report invokes reportError without interrupting cleanup. */
  report(err: unknown, method?: Method): void {
    try {
      this.options.reportError?.(err, method)
    } catch {
      // Ignore errors from the diagnostic hook.
    }
  }
}

interface ActiveCall {
  abort: AbortController
  eligible: boolean
}

type SessionPhase = "hello" | "frames" | "openingRaw" | "raw" | "closed"

/** ServerSession handles transport events for a native connection. */
export class ServerSession {
  private server: Server
  private sink: ByteSink
  private opts: SessionOptions
  private removed: () => void
  private metadata: ServerMetadata
  private buf: ByteBuffer
  private currentPhase: SessionPhase = "hello"
  private compressed = false
  private pipelines = false
  private seenRequest = false
  private active = new Map<bigint, ActiveCall>()
  private stepAborts = new Map<bigint, AbortController>()
  private activePipelines = 0
  private raw?: RawConnection

  constructor(
    server: Server,
    sink: ByteSink,
    opts: SessionOptions,
    removed: () => void,
    metadata: ServerMetadata,
  ) {
    this.server = server
    this.sink = sink
    this.opts = opts
    this.removed = removed
    this.metadata = metadata
    this.buf = new ByteBuffer(server.limits)
  }

  get phase(): SessionPhase {
    return this.currentPhase
  }

  /** feed parses synchronously, then waits for calls started by this event. */
  async feed(bytes: Uint8Array): Promise<void> {
    if (this.currentPhase === "closed") return

    let first: Promise<void> | undefined
    let work: Promise<void>[] | undefined
    try {
      if (this.currentPhase === "raw") {
        this.raw!.push(bytes)
        return
      }

      let input: Uint8Array | undefined = bytes
      if (this.currentPhase !== "frames") {
        this.buf.push(bytes)
        input = undefined
        if (this.currentPhase === "hello" && !this.handshake()) return
      }

      while (this.currentPhase === "frames") {
        const body = this.buf.frame(input)
        if (!body) break
        input = undefined
        const frame = readFrame(body, this.server.limits, this.compression())
        if (frame.kind === 5) {
          const reason = new DOMException("call canceled", "AbortError")
          const call = this.active.get(frame.id)
          if (call) {
            call.eligible = false
            call.abort.abort(reason)
          } else {
            this.stepAborts.get(frame.id)?.abort(reason)
          }
        } else if (frame.kind === 1 || frame.kind === 6) {
          const call =
            frame.kind === 1 ? this.request(frame) : this.pipeline(frame)
          if (work) work.push(call)
          else if (first) work = [first, call]
          else first = call
        } else throw new Error("invalid client frame direction")
      }

      if (work) await Promise.all(work)
      else if (first) await first
    } catch (err) {
      this.server.report(err)
      this.close(err)
    }
  }

  private compression(): Compression | undefined {
    return this.compressed ? this.server.options.compression : undefined
  }

  private handshake(): boolean {
    if (this.buf.length < 6) return false
    const header = this.buf.peek(6)
    if (!equal(header.subarray(0, 4), plugMagic)) {
      throw new Error("invalid Plug magic")
    }
    const flags = header[5]!
    if (flags & ~15 || (flags & 1 && flags !== 1)) {
      throw new Error("invalid hello flags")
    }

    const inspection = Boolean(flags & 1)
    if (!inspection && this.buf.length < 38) return false
    const hello = this.buf.take(inspection ? 6 : 38)
    let status = header[4] !== 1 ? 1 : 0
    const strict =
      Boolean(flags & 2) || Boolean(this.server.options.strictSchema)
    if (
      !status &&
      !inspection &&
      (!equal(hello.subarray(6, 22), this.metadata.family.subarray(0, 16)) ||
        (strict &&
          !equal(
            hello.subarray(22, 38),
            this.metadata.fingerprint.subarray(0, 16),
          )))
    )
      status = 2
    if (!status && flags & 4 && !this.server.options.compression) status = 3

    if (inspection || status) {
      const source = this.metadata.source
      const w = new Writer({
        ...this.server.limits,
        maxFrameSize: 16 * 1024 * 1024 + 80,
      })
      w.write(Uint8Array.of(status, 1))
      w.write(this.metadata.family)
      w.write(this.metadata.fingerprint)
      w.uint(source.length)
      w.write(source)
      this.sink.send(w.finish())
      this.close()
      return false
    }

    this.compressed = Boolean(flags & 4)
    this.pipelines = Boolean(flags & 8)
    this.currentPhase = "frames"
    this.sink.send(Uint8Array.of(0))
    return true
  }

  private send(frame: Frame): void {
    this.sink.send(frameBytes(frame, this.server.limits, this.compression()))
  }

  private sendError(id: bigint, code: ErrorCode, message: string): void {
    this.send({ kind: 4, id, code, payload: utf8.encode(message) })
  }

  private badRequest(id: bigint, err: unknown): void {
    this.sendError(id, ErrorCode.BadRequest, errorMessage(err))
    this.close(err)
  }

  private requestIDActive(id: bigint): boolean {
    return this.active.has(id) || this.stepAborts.has(id)
  }

  private pipeline(frame: Frame): Promise<void> {
    let steps: {
      spec: ReturnType<typeof decodePipeline>[number]
      method?: Method
      abort: AbortController
    }[]
    try {
      if (!this.pipelines) throw new Error("pipeline frame was not negotiated")
      if (this.requestIDActive(frame.id)) {
        throw new Error("duplicate active request ID")
      }
      steps = decodePipeline(frame.payload, this.server.limits).map((spec) => {
        if (spec.id === frame.id || this.requestIDActive(spec.id)) {
          throw new Error("duplicate active request ID")
        }
        const method = this.metadata.methods.get(spec.methodID)
        if (method?.raw) {
          throw new Error("raw method cannot be called in a pipeline")
        }
        return { spec, method, abort: new AbortController() }
      })
    } catch (err) {
      this.server.report(err)
      this.badRequest(frame.id, err)
      return Promise.resolve()
    }

    this.seenRequest = true
    if (
      this.activePipelines >= this.server.limits.maxConcurrentPipelines ||
      this.active.size >= this.server.limits.maxConcurrentCalls
    ) {
      for (const step of steps) {
        this.sendError(
          step.spec.id,
          ErrorCode.Internal,
          "concurrent pipeline limit exceeded",
        )
      }
      return Promise.resolve()
    }

    return this.servePipeline(frame.id, steps)
  }

  private async servePipeline(
    id: bigint,
    steps: {
      spec: ReturnType<typeof decodePipeline>[number]
      method?: Method
      abort: AbortController
    }[],
  ): Promise<void> {
    const group: ActiveCall = { abort: new AbortController(), eligible: true }
    this.active.set(id, group)
    this.activePipelines++
    for (const step of steps) this.stepAborts.set(step.spec.id, step.abort)

    const lastUse = new Int32Array(steps.length).fill(-1)
    for (let i = 0; i < steps.length; i++) {
      for (const dep of steps[i]!.spec.dependencies) lastUse[dep] = i
    }

    const results: {
      value?: unknown
      size: number
      failure?: typeof ErrorCode.Pipeline | typeof ErrorCode.DependencyFailed
    }[] = Array.from({ length: steps.length }, () => ({
      size: 0,
      failure: ErrorCode.DependencyFailed,
    }))
    let retained = 0
    const newtypes = this.server.service.newtypes ?? {}

    try {
      for (let i = 0; i < steps.length; i++) {
        if (group.abort.signal.aborted || this.currentPhase === "closed") break
        const { spec, method, abort } = steps[i]!
        const signal = AbortSignal.any([group.abort.signal, abort.signal])
        let payload: Uint8Array
        try {
          if (abort.signal.aborted) continue
          let depFailure:
            | {
                dep: number
                code:
                  | typeof ErrorCode.Pipeline
                  | typeof ErrorCode.DependencyFailed
              }
            | undefined
          for (const dep of spec.dependencies) {
            const failure = results[dep]!.failure
            if (failure !== undefined) {
              depFailure = { dep, code: failure }
              break
            }
          }
          if (depFailure) {
            const message =
              depFailure.code === ErrorCode.Pipeline
                ? "pipeline retained response bytes exceed limit"
                : `dependency step ${depFailure.dep} failed`
            this.sendError(spec.id, depFailure.code, message)
            continue
          }
          try {
            payload = assemblePipelineRequest(
              spec.ops,
              (dep) => {
                const m = steps[dep]!.method
                const r = results[dep]!
                return m && r.failure === undefined
                  ? { codec: m.response, value: r.value }
                  : undefined
              },
              newtypes,
              this.server.limits,
            )
          } catch (err) {
            this.sendError(spec.id, ErrorCode.Pipeline, errorMessage(err))
            continue
          }
        } finally {
          for (const dep of spec.dependencies) {
            if (lastUse[dep] === i && results[dep]!.size) {
              retained -= results[dep]!.size
              results[dep]!.size = 0
              results[dep]!.value = undefined
            }
          }
        }

        if (!method) {
          this.sendError(spec.id, ErrorCode.Unimplemented, "unknown method")
          continue
        }
        let request: unknown
        try {
          request = decode(method.request, payload, this.server.limits)
        } catch (err) {
          this.badRequest(spec.id, err)
          return
        }

        let value: unknown
        let response: Uint8Array
        try {
          value = await this.server.invoke(
            method,
            request,
            this.opts.principal,
            signal,
          )
          if (group.abort.signal.aborted || this.phase === "closed") {
            break
          }
          if (abort.signal.aborted) continue
          response = encode(method.response, value, this.server.limits)
        } catch (err) {
          if (group.abort.signal.aborted || this.phase === "closed") {
            break
          }
          if (!abort.signal.aborted) {
            this.send(this.callFailure(spec.id, method, err))
          }
          continue
        }

        const slot = results[i]!
        slot.failure = undefined
        if (lastUse[i]! > i) {
          if (
            response.length <=
            this.server.limits.maxPipelineRetainedBytes - retained
          ) {
            retained += response.length
            slot.size = response.length
            slot.value = value
          } else {
            slot.failure = ErrorCode.Pipeline
          }
        }
        this.send({
          kind: 2,
          id: spec.id,
          code: 0,
          payload: spec.suppressResponse ? new Uint8Array() : response,
        })
      }
    } catch (err) {
      this.server.report(err)
      this.close(err)
    } finally {
      this.active.delete(id)
      this.activePipelines--
      for (const step of steps) this.stepAborts.delete(step.spec.id)
    }
  }

  private async request(frame: Frame): Promise<void> {
    const method = this.metadata.methods.get(frame.code)
    const first = !this.seenRequest
    this.seenRequest = true
    if (this.requestIDActive(frame.id)) {
      throw new Error("duplicate active request ID")
    }
    if (!method) {
      this.sendError(frame.id, ErrorCode.Unimplemented, "unknown method")
      return
    }
    if (this.active.size >= this.server.limits.maxConcurrentCalls) {
      this.sendError(
        frame.id,
        ErrorCode.Internal,
        "concurrent call limit exceeded",
      )
      return
    }

    let req: unknown
    try {
      req = decode(method.request, frame.payload, this.server.limits)
      if (method.raw && (!first || this.active.size)) {
        throw new Error("raw call requires a fresh connection")
      }
    } catch (err) {
      this.badRequest(frame.id, err)
      return
    }

    const call: ActiveCall = { abort: new AbortController(), eligible: true }
    this.active.set(frame.id, call)
    let stream: RawStream | undefined
    if (method.raw) {
      this.currentPhase = "openingRaw"
      stream = new RawStream(() => {
        call.abort.signal.throwIfAborted()
        if (this.currentPhase !== "openingRaw") {
          throw new Error("raw session closed")
        }
        this.send({
          kind: 2,
          id: frame.id,
          code: 0,
          payload: new Uint8Array(),
        })
        this.currentPhase = "raw"
        this.raw = new RawConnection(
          this.sink,
          this.server.limits.maxQueuedBytes,
        )
        this.raw.push(this.buf.take(this.buf.length))
        return this.raw
      })
    }

    try {
      const value = await this.server.invoke(
        method,
        req,
        this.opts.principal,
        call.abort.signal,
        stream,
      )
      if (!call.eligible || this.currentPhase === "closed") return
      if (stream) {
        if (!stream.accepted) {
          throw new Error("raw handler returned without accepting")
        }
      } else {
        this.send({
          kind: 2,
          id: frame.id,
          code: 0,
          payload: encode(method.response, value, this.server.limits),
        })
      }
    } catch (err) {
      if (!call.eligible || this.currentPhase === "closed") return
      if (stream?.accepted) {
        this.close(err)
        return
      }
      try {
        this.send(this.callFailure(frame.id, method, err))
      } catch (sendErr) {
        this.close(sendErr)
      }
    } finally {
      this.active.delete(frame.id)
      if (stream) this.close()
    }
  }

  private callFailure(id: bigint, method: Method, err: unknown): Frame {
    if (err instanceof ApplicationError) {
      const spec = method.errors.find(
        (e) => e.id === err.constructorID && e.name === err.code,
      )
      if (spec) {
        return {
          kind: 3,
          id,
          code: spec.id,
          payload: encode(spec.codec, err.details, this.server.limits),
        }
      }
      if (
        err instanceof UnknownApplicationError &&
        method.errors.length &&
        !method.errors.some((e) => e.id === err.constructorID)
      ) {
        return { kind: 3, id, code: err.constructorID, payload: err.details }
      }
    }
    if (err instanceof RemoteError) return protocolFailure(id, err)
    this.server.report(err, method)
    return {
      kind: 4,
      id,
      code: ErrorCode.Internal,
      payload: utf8.encode("internal server error"),
    }
  }

  /** close aborts calls and closes the owned transport. */
  close(err?: unknown): void {
    if (this.currentPhase === "closed") return
    this.currentPhase = "closed"
    const reason = err ?? new Error("connection closed")
    for (const call of this.active.values()) {
      call.eligible = false
      call.abort.abort(reason)
    }
    for (const abort of this.stepAborts.values()) abort.abort(reason)
    this.raw?.close(err)
    this.buf.clear()
    this.removed()
    try {
      this.sink.close(err)
    } catch (closeErr) {
      this.server.report(closeErr)
    }
  }
}

/** HTTPOptions configures authentication and request body limits. */
export interface HTTPOptions {
  authenticate?: (req: Request) => unknown | Promise<unknown>
  maxBodyBytes?: number
}

/** UpgradeOptions authenticates requests and allows extra WebSocket origins. */
export interface UpgradeOptions {
  authenticate?: (req: Request) => unknown | Promise<unknown>
  allowedOrigins?: readonly string[]
}

/** HandlerOptions shares authentication across WebSocket and HTTP calls. */
export interface HandlerOptions extends UpgradeOptions, HTTPOptions {
  /** path is the WebSocket endpoint (default /plug). */
  path?: string
}

type Part = { kind: "literal" | "one" | "many"; value: string }
interface Route {
  method: Method
  verb: string
  path: string
  parts: Part[]
}

function compileRoute(method: Method, verb: string, path: string): Route {
  const segments = path.slice(1).split("/")
  const names = new Set<string>()
  const parts: Part[] = segments.map((segment, i) => {
    if (segment === "{$}" && i === segments.length - 1) {
      return { kind: "literal", value: "" }
    }
    if (segment === "" && i === segments.length - 1) {
      return { kind: "many", value: "" }
    }
    const capture = /^\{([\p{L}_][\p{L}\p{N}_]*)(\.\.\.)?\}$/u.exec(segment)
    if (capture) {
      const name = capture[1]!
      const field = method.fields.find((f) => f.name === name)
      if (
        !field?.scalar ||
        field.list ||
        names.has(name) ||
        (capture[2] && (i !== segments.length - 1 || field.scalar !== "string"))
      )
        throw new Error(`invalid path capture ${name}`)
      names.add(name)
      return { kind: capture[2] ? "many" : "one", value: name }
    }
    if (/[{}]/.test(segment)) throw new Error("invalid HTTP path pattern")
    return { kind: "literal", value: decodeURIComponent(segment) }
  })
  return { method, verb, path, parts }
}

function routeRelation(
  a: Route,
  b: Route,
): { overlap: boolean; subset: boolean } {
  let subset = true
  for (let i = 0; ; i++) {
    const x = a.parts[i]
    const y = b.parts[i]
    if (!x || !y) return { overlap: !x && !y, subset }
    if (y.kind === "many") return { overlap: true, subset }
    if (x.kind === "many") return { overlap: true, subset: false }
    if (x.kind === "literal" && y.kind === "literal" && x.value !== y.value) {
      return { overlap: false, subset: false }
    }
    if (
      (x.kind === "one" && y.kind === "literal" && y.value === "") ||
      (y.kind === "one" && x.kind === "literal" && x.value === "")
    )
      return { overlap: false, subset: false }
    if (x.kind === "one" && y.kind === "literal") subset = false
  }
}

function matchRoute(
  route: Route,
  segments: readonly string[],
): Record<string, string> | undefined {
  const values: Record<string, string> = Object.create(null)
  let i = 0
  for (const part of route.parts) {
    if (i >= segments.length) return undefined
    if (part.kind === "many") {
      if (part.value) values[part.value] = segments.slice(i).join("/")
      return values
    }
    const segment = segments[i++]!
    if (part.kind === "literal" ? segment !== part.value : segment === "") {
      return undefined
    }
    if (part.kind === "one") values[part.value] = segment
  }
  return i === segments.length ? values : undefined
}

function parseScalar(field: InputField, value: string): unknown {
  if (field.scalar === "bool") {
    if (["1", "t", "T", "TRUE", "true", "True"].includes(value)) return true
    if (["0", "f", "F", "FALSE", "false", "False"].includes(value)) return false
    throw new Error("invalid boolean parameter")
  }
  if (["i32", "i64", "u32", "u64"].includes(field.scalar)) {
    if (!/^[+-]?\d+$/.test(value)) throw new Error("invalid integer parameter")
    return new JSONNumber(value.startsWith("+") ? value.slice(1) : value)
  }
  if (field.scalar === "f64") {
    if (!value.trim() || !Number.isFinite(Number(value))) {
      throw new Error("invalid float parameter")
    }
    return Number(value)
  }
  return value
}

const errorNames: Record<number, [number, string]> = {
  [ErrorCode.BadRequest]: [400, "bad_request"],
  [ErrorCode.Internal]: [500, "internal"],
  [ErrorCode.Unauthenticated]: [401, "unauthenticated"],
  [ErrorCode.PermissionDenied]: [403, "permission_denied"],
  [ErrorCode.Unimplemented]: [501, "unimplemented"],
}

function jsonResponse(value: unknown, status: number): Response {
  return new Response(stringifyJSON(value), {
    status,
    headers: { "content-type": "application/json" },
  })
}

function errorResponse(
  err: unknown,
  method?: Method,
  limits?: Limits,
): Response {
  if (err instanceof ApplicationError) {
    const spec = method?.errors.find(
      (e) => e.id === err.constructorID && e.name === err.code,
    )
    if (spec) {
      const details = spec.codec.json(err.details, limits!, 0)
      return jsonResponse(
        {
          code: spec.name,
          message: spec.status === 500 ? "internal server error" : err.message,
          details,
        },
        spec.status || 400,
      )
    }
  }
  const [status, code] =
    err instanceof RemoteError
      ? (errorNames[err.code] ?? [500, "internal"])
      : [500, "internal"]
  return Response.json(
    {
      code,
      message: status === 500 ? "internal server error" : errorMessage(err),
    },
    { status },
  )
}

/** createHTTPHandler validates routes once and returns a request handler. */
export function createHTTPHandler(
  server: Server,
  opts: HTTPOptions = {},
): (req: Request) => Promise<Response> {
  const max = opts.maxBodyBytes ?? server.limits.maxFrameSize
  if (!Number.isSafeInteger(max) || max < 0) {
    throw new RangeError("invalid HTTP body limit")
  }

  const routes = server.service.methods.flatMap((m) =>
    m.http.map((b) => compileRoute(m, b.verb, b.path)),
  )
  for (let i = 0; i < routes.length; i++) {
    for (let j = i + 1; j < routes.length; j++) {
      const a = routes[i]!
      const b = routes[j]!
      if (a.verb !== b.verb) continue
      const ab = routeRelation(a, b)
      const ba = routeRelation(b, a)
      if (ab.overlap && ab.subset === ba.subset) {
        throw new Error(`conflicting HTTP routes ${a.path} and ${b.path}`)
      }
    }
  }

  const find = (
    segments: readonly string[],
    verb: string,
  ): { route: Route; path: Record<string, string> } | undefined => {
    let found: { route: Route; path: Record<string, string> } | undefined
    for (const route of routes) {
      if (route.verb !== verb && !(verb === "HEAD" && route.verb === "GET")) {
        continue
      }
      const values = matchRoute(route, segments)
      if (values && (!found || routeRelation(route, found.route).subset)) {
        found = { route, path: values }
      }
    }
    return found
  }

  return async (req) => {
    let method: Method | undefined
    let res: Response
    try {
      let principal: unknown
      try {
        principal = await opts.authenticate?.(req)
      } catch (err) {
        throw new RemoteError(ErrorCode.Unauthenticated, errorMessage(err))
      }

      const url = new URL(req.url)
      const clean = url.pathname.replace(/\/{2,}/g, "/")
      if (clean !== url.pathname) {
        return new Response(null, {
          status: 301,
          headers: { location: clean + url.search },
        })
      }

      const segments = url.pathname.slice(1).split("/").map(decodeURIComponent)
      const found = find(segments, req.method)
      if (!found) {
        if (
          !url.pathname.endsWith("/") &&
          find([...segments, ""], req.method)
        ) {
          return new Response(null, {
            status: 301,
            headers: { location: url.pathname + "/" + url.search },
          })
        }
        const verbs = [
          ...new Set(
            routes
              .filter((r) => matchRoute(r, segments))
              .flatMap((r) => (r.verb === "GET" ? ["GET", "HEAD"] : [r.verb])),
          ),
        ].sort()
        return new Response(null, {
          status: verbs.length ? 405 : 404,
          headers: verbs.length ? { allow: verbs.join(", ") } : undefined,
        })
      }

      method = found.route.method
      let values: Record<string, unknown> = Object.create(null)
      try {
        if (found.route.verb !== "GET" && found.route.verb !== "DELETE") {
          const body = await readBody(req.body, max)
          if (body.trim()) {
            values = objectValue(
              parseJSON(
                body,
                server.limits.maxDepth,
                server.limits.maxListElements,
              ),
            )
          }
        }
        for (const key of url.searchParams.keys()) {
          if (!method.fields.some((f) => f.name === key)) {
            throw new Error(`unknown query parameter ${key}`)
          }
        }
        for (const field of method.fields) {
          let items = url.searchParams.getAll(field.name)
          if (Object.hasOwn(found.path, field.name)) {
            items = [found.path[field.name]!]
          }
          if (!items.length) continue
          if (!field.scalar) {
            throw new Error("field cannot be supplied as text")
          }
          if (!field.list && items.length !== 1) {
            throw new Error("duplicate parameter")
          }
          if (items.length > server.limits.maxListElements) {
            throw new Error("list exceeds limit")
          }
          values[field.name] = field.list
            ? items.map((v) => parseScalar(field, v))
            : parseScalar(field, items[0]!)
        }
        values = method.request.json(values, server.limits, 0) as Record<
          string,
          unknown
        >
      } catch (err) {
        throw new RemoteError(ErrorCode.BadRequest, errorMessage(err))
      }

      const value = await server.invoke(method, values, principal, req.signal)
      const status = method.status?.(value) ?? 200
      if (!Number.isInteger(status) || status < 200 || status > 599) {
        throw new Error("invalid projected response status")
      }
      res = method.void
        ? new Response(null, { status: 204 })
        : jsonResponse(method.response.json(value, server.limits, 0), status)
    } catch (err) {
      try {
        res = errorResponse(err, method, server.limits)
      } catch (encodeErr) {
        server.report(encodeErr, method)
        res = errorResponse(encodeErr)
      }
      if (!(err instanceof RemoteError) && !(err instanceof ApplicationError))
        server.report(err, method)
    }

    return req.method === "HEAD" ? new Response(null, res) : res
  }
}

/** serveWebSocket owns a socket, dispatches binary events, and joins handlers on close. */
export async function serveWebSocket(
  server: Server,
  socket: Socket,
  opts: SessionOptions = {},
): Promise<void> {
  const sink = socketSink(socket, server.limits)
  const closed = Promise.withResolvers<void>()
  const work = new Set<Promise<void>>()
  let session: ServerSession | undefined
  let attachment: SocketAttachment | undefined
  let stopped = false

  const close = (err?: unknown) => {
    if (stopped) return
    stopped = true
    attachment?.detach()
    session?.close(err)
    try {
      sink.close(err)
    } catch (closeErr) {
      server.report(closeErr)
    } finally {
      closed.resolve()
    }
  }
  const fail = (err: unknown) => {
    server.report(err)
    close(err)
  }

  try {
    session = server.session({ send: sink.send, close }, opts)
    attachment = attachSocket(socket, server.limits, {
      onBytes(bytes) {
        const call = session!.feed(bytes)
        work.add(call)
        call.then(
          () => work.delete(call),
          (err) => {
            work.delete(call)
            fail(err)
          },
        )
      },
      onClose: () => close(),
      onError: fail,
    })
    await closed.promise
  } catch (err) {
    close(err)
    throw err
  } finally {
    close()
    await attachment?.drain()
    await Promise.allSettled([...work])
  }
}

/** serveConnection owns a connection and joins running calls on close. */
export async function serveConnection(
  server: Server,
  conn: Connection,
  opts: SessionOptions = {},
): Promise<void> {
  let reader: ReadableStreamDefaultReader<Uint8Array> | undefined
  let writer: WritableStreamDefaultWriter<Uint8Array> | undefined
  let writes = Promise.resolve()
  let queued = 0
  let closing: Promise<void> | undefined
  const work = new Set<Promise<void>>()
  let session: ServerSession | undefined

  const close = (err?: unknown) => {
    session?.close(err)
    closing ??= Promise.resolve()
      .then(async () => {
        if (err === undefined) await writes.catch(() => {})
        try {
          await conn.close(err)
        } finally {
          await reader?.cancel(err).catch(() => {})
        }
      })
      .catch((closeErr) => server.report(closeErr))
  }

  try {
    reader = conn.readable.getReader()
    writer = conn.writable.getWriter()
    session = server.session(
      {
        send(bytes) {
          if (queued + bytes.length > server.limits.maxQueuedBytes) {
            throw new RangeError("write queue exceeds limit")
          }
          queued += bytes.length
          writes = writes.then(async () => {
            await writer!.write(bytes)
            queued -= bytes.length
          })
          writes.catch((err) => {
            server.report(err)
            close(err)
          })
        },
        close,
      },
      opts,
    )
    while (true) {
      const { value, done } = await reader.read()
      if (done) break
      const call = session.feed(value)
      work.add(call)
      call.finally(() => work.delete(call)).catch(close)
    }
  } catch (err) {
    if (!closing) server.report(err)
    close(err)
  } finally {
    close()
    await closing
    await Promise.allSettled([...work])
    await writes.catch(() => {})
    reader?.releaseLock()
    writer?.releaseLock()
  }
}

/** checkOrigin implements the same-origin default used by Go Plug upgrades. */
export function checkOrigin(
  req: Request,
  allowedOrigins: readonly string[] = [],
): void {
  const origin = req.headers.get("origin")
  if (
    origin &&
    origin !== new URL(req.url).origin &&
    !allowedOrigins.includes(origin)
  )
    throw new Error("WebSocket origin not allowed")
}

/** prepareUpgrade checks WebSocket headers, origin, and authentication. */
export async function prepareUpgrade(
  req: Request,
  opts: UpgradeOptions = {},
): Promise<{ value: unknown } | Response> {
  if (
    req.method !== "GET" ||
    req.headers.get("upgrade")?.toLowerCase() !== "websocket"
  )
    return new Response(null, { status: 426 })
  try {
    checkOrigin(req, opts.allowedOrigins)
  } catch {
    return new Response(null, { status: 403 })
  }
  try {
    return { value: await opts.authenticate?.(req) }
  } catch {
    return new Response(null, { status: 401 })
  }
}

/** createWebSocketHandler routes the WebSocket path to upgrade and other paths to HTTP. */
export function createWebSocketHandler(
  server: Server,
  upgrade: (
    req: Request,
    server: Server,
    opts: UpgradeOptions,
  ) => Promise<Response>,
  opts: HandlerOptions = {},
): (req: Request) => Promise<Response> {
  const http = createHTTPHandler(server, opts)
  const path = opts.path ?? "/plug"
  return (req) =>
    new URL(req.url).pathname === path ? upgrade(req, server, opts) : http(req)
}
