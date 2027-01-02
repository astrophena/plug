// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import {
  type Limits,
  normalizeLimits,
  Reader,
  type ResolvedLimits,
  text,
  toHex,
  utf8,
} from "./binary.ts"
import { decode, encode } from "./codec.ts"
import { objectValue, parseJSON, readBody, stringifyJSON } from "./json.ts"
import { encodePipeline, type PipelineOp } from "./pipeline.ts"
import {
  ByteBuffer,
  type Compression,
  callHello,
  type ErrorCode,
  type Frame,
  frameBytes,
  type HTTPBinding,
  type Method,
  plugMagic,
  RemoteError,
  readFrame,
  type Service,
  UnknownApplicationError,
} from "./protocol.ts"
import { type Connection, RawConnection } from "./raw.ts"
import { webSocketConnection } from "./websocket.ts"

export type { PathSegment, PipelineOp } from "./pipeline.ts"

/** ClientOptions configures connection setup and resource limits. */
export interface ClientOptions {
  /** limits overrides per-connection bounds in defaultLimits. */
  limits?: Partial<Limits>
  /**
   * strictSchema requires an exact schema fingerprint.
   * Defaults to compatible matching.
   */
  strictSchema?: boolean
  /** compression enables compression negotiation (omitted by default). */
  compression?: Compression
  /** pipelines requests native Pipelines during the handshake. */
  pipelines?: boolean
  /** signal cancels setup; later calls use their own signals. */
  signal?: AbortSignal
}

/** CallOptions cancels a call without closing the connection. */
export interface CallOptions {
  signal?: AbortSignal
}

/** WebSocketOptions configures WebSocket connection setup and buffering. */
export interface WebSocketOptions {
  protocols?: string | string[]
  signal?: AbortSignal
  limits?: Partial<Limits>
}

/** connectWebSocket opens an owned connection using the standard WebSocket API. */
export async function connectWebSocket(
  url: string | URL,
  opts: WebSocketOptions = {},
): Promise<Connection> {
  opts.signal?.throwIfAborted()
  const socket = new WebSocket(String(url), opts.protocols)
  socket.binaryType = "arraybuffer"
  await new Promise<void>((resolve, reject) => {
    const cleanup = () => {
      socket.removeEventListener("open", open)
      socket.removeEventListener("error", err)
      socket.removeEventListener("close", err)
      opts.signal?.removeEventListener("abort", abort)
    }
    const open = () => {
      cleanup()
      resolve()
    }
    const err = () => {
      cleanup()
      reject(new Error("WebSocket connection failed"))
    }
    const abort = () => {
      cleanup()
      socket.close()
      reject(opts.signal!.reason)
    }
    socket.addEventListener("open", open, { once: true })
    socket.addEventListener("error", err, { once: true })
    socket.addEventListener("close", err, { once: true })
    opts.signal?.addEventListener("abort", abort, { once: true })
  })
  return webSocketConnection(socket, opts.limits)
}

/** RemoteSchema is a native peer's inspection or rejection description. */
export interface RemoteSchema {
  protocolVersion: number
  family: string
  fingerprint: string
  source: string
}

/** HandshakeError includes the peer's canonical schema when a call is rejected. */
export class HandshakeError extends Error {
  override readonly name = "HandshakeError"
  readonly status: number
  readonly remote: RemoteSchema

  constructor(status: number, remote: RemoteSchema) {
    super(
      [
        "",
        "unsupported protocol version",
        "schema mismatch",
        "unsupported compression",
      ][status] ?? "invalid handshake status",
    )
    this.status = status
    this.remote = remote
  }
}

function description(
  buf: ByteBuffer,
): { status: number; remote: RemoteSchema } | undefined {
  if (buf.length < 67) return undefined
  const r = new Reader(buf.snapshot())
  const status = r.byte()
  const protocolVersion = r.byte()
  const family = toHex(r.read(32))
  const fingerprint = toHex(r.read(32))
  let end = r.offset
  const limit = Math.min(r.bytes.length, r.offset + 10)
  while (end < limit && r.bytes[end]! >= 128) end++
  if (end === r.bytes.length && end < r.offset + 10) return undefined
  const size = r.size(16 * 1024 * 1024)
  if (r.remaining < size) return undefined
  const source = text.decode(r.read(size))
  buf.take(r.offset)
  return { status, remote: { protocolVersion, family, fingerprint, source } }
}

interface Pending {
  method: Method
  resolve(value: unknown): void
  reject(err: unknown): void
  cleanup?(): void
  pipeline?: boolean
  suppressResponse?: boolean
}

interface PipelineMethod {
  request: unknown
  response: unknown
}

type PipelineMethods = Record<string, PipelineMethod>

type Outcome<T> = { ok: true; value: T } | { ok: false; error: unknown }

interface Step {
  method: Method
  ops: readonly PipelineOp[]
  suppressResponse: boolean
  outcome?: Outcome<unknown>
}

/** PipelineStepOptions controls the success response for a queued call. */
export interface PipelineStepOptions {
  /** suppressResponse omits the response payload while allowing downstream splices. */
  suppressResponse?: boolean
}

/** PipelineResult gives the index and outcome of a queued call. */
export interface PipelineResult<T> {
  readonly step: number
  /** value returns the result after run, or throws the step's error. */
  value(): T | undefined
}

/** Pipeline queues calls with optional references to earlier responses. */
export interface Pipeline<Methods extends PipelineMethods = PipelineMethods> {
  call<Name extends keyof Methods & string>(
    operation: Name,
    request: Methods[Name]["request"],
    opts?: PipelineStepOptions,
  ): PipelineResult<Methods[Name]["response"]>
  callOps<Name extends keyof Methods & string>(
    operation: Name,
    ops: readonly PipelineOp[],
    opts?: PipelineStepOptions,
  ): PipelineResult<Methods[Name]["response"]>
  run(opts?: CallOptions): Promise<void>
}

class CallPipeline<Methods extends PipelineMethods>
  implements Pipeline<Methods>
{
  private service: Service
  private limits: Readonly<ResolvedLimits>
  private execute: (steps: readonly Step[], opts: CallOptions) => Promise<void>
  private steps: Step[] = []
  private started = false

  constructor(
    service: Service,
    limits: Readonly<ResolvedLimits>,
    execute: (steps: readonly Step[], opts: CallOptions) => Promise<void>,
  ) {
    this.service = service
    this.limits = limits
    this.execute = execute
  }

  call<Name extends keyof Methods & string>(
    operation: Name,
    request: Methods[Name]["request"],
    opts: PipelineStepOptions = {},
  ): PipelineResult<Methods[Name]["response"]> {
    const method = this.method(operation)
    const bytes = encode(method.request, request, this.limits)
    return this.append(method, [{ kind: "literal", bytes }], opts)
  }

  callOps<Name extends keyof Methods & string>(
    operation: Name,
    ops: readonly PipelineOp[],
    opts: PipelineStepOptions = {},
  ): PipelineResult<Methods[Name]["response"]> {
    return this.append(this.method(operation), structuredClone(ops), opts)
  }

  private method(operation: string): Method {
    if (this.started) throw new Error("pipeline has already run")
    if (this.steps.length >= this.limits.maxPipelineSteps) {
      throw new RangeError("pipeline step limit exceeded")
    }
    const qualified = `${this.service.package}.${operation}`
    const method = this.service.methods.find(
      (m) =>
        m.operation === operation ||
        m.name === qualified ||
        m.name === operation ||
        m.name.slice(m.name.indexOf(".") + 1) === operation,
    )
    if (!method || method.raw) {
      throw new Error(`invalid pipeline method ${operation}`)
    }
    return method
  }

  private append<T>(
    method: Method,
    ops: readonly PipelineOp[],
    opts: PipelineStepOptions,
  ): PipelineResult<T> {
    const step: Step = {
      method,
      ops,
      suppressResponse: Boolean(opts.suppressResponse),
    }
    return {
      step: this.steps.push(step) - 1,
      value() {
        const outcome = step.outcome
        if (!outcome) throw new Error("pipeline step has not completed")
        if (!outcome.ok) throw outcome.error
        return step.suppressResponse ? undefined : (outcome.value as T)
      },
    }
  }

  async run(opts: CallOptions = {}): Promise<void> {
    if (this.started) throw new Error("pipeline has already run")
    opts.signal?.throwIfAborted()
    this.started = true
    const steps = this.steps
    this.steps = []
    try {
      await this.execute(steps, opts)
    } finally {
      for (const step of steps) step.ops = []
    }
  }
}

async function closeOnError(
  conn: Pick<Connection, "close">,
  err: unknown,
): Promise<never> {
  try {
    await conn.close(err)
  } catch {
    // Keep the failure that caused shutdown.
  }
  throw err
}

/**
 * Client owns a connection.
 * Use a generated Client for typed calls.
 */
export class Client {
  readonly service: Service
  readonly options: ClientOptions
  readonly limits: ResolvedLimits
  private conn: Connection
  private reader: ReadableStreamDefaultReader<Uint8Array>
  private writer: WritableStreamDefaultWriter<Uint8Array>
  private writes: Promise<void> = Promise.resolve()
  private queued = 0
  private buf: ByteBuffer
  private pending = new Map<bigint, Pending>()
  private pipelinesInFlight = new Map<bigint, (err: unknown) => void>()
  private activeCalls = 0
  private pipelines = false
  private nextID = 1n
  private requests = 0
  private phase: "hello" | "frames" | "raw" | "closed" = "hello"
  private raw?: RawConnection
  private rawSignal?: { signal: AbortSignal; abort: () => void }
  private ready = Promise.withResolvers<void>()
  private finished: Promise<void>
  private closing?: Promise<void>

  private constructor(
    service: Service,
    conn: Connection,
    options: ClientOptions,
  ) {
    this.service = service
    this.conn = conn
    this.options = options
    this.limits = normalizeLimits(options.limits)
    this.buf = new ByteBuffer(this.limits)
    this.reader = conn.readable.getReader()
    try {
      this.writer = conn.writable.getWriter()
    } catch (err) {
      this.reader.releaseLock()
      throw err
    }
    this.ready.promise.catch(() => {})
    this.finished = this.read()
  }

  /** connect takes ownership of a connection or factory and waits for the handshake. */
  static async connect(
    service: Service,
    target: Connection | ((opts: ClientOptions) => Promise<Connection>),
    opts: ClientOptions = {},
  ): Promise<Client> {
    if (typeof target === "function") opts.signal?.throwIfAborted()
    const conn = typeof target === "function" ? await target(opts) : target
    const pipelines = Boolean(opts.pipelines)
    let client: Client | undefined
    const abort = () => client?.fail(opts.signal!.reason)
    opts.signal?.addEventListener("abort", abort, { once: true })
    try {
      opts.signal?.throwIfAborted()
      client = new Client(service, conn, opts)
      client.send(
        callHello(
          service,
          opts.strictSchema,
          Boolean(opts.compression),
          pipelines,
        ),
      )
      await client.ready.promise
      client.pipelines = pipelines
      return client
    } catch (err) {
      return closeOnError(client ?? conn, err)
    } finally {
      opts.signal?.removeEventListener("abort", abort)
    }
  }

  /** supportsPipelines reports whether native Pipelines were negotiated. */
  supportsPipelines(): boolean {
    return this.pipelines
  }

  /** pipeline starts a batch of calls on this connection. */
  pipeline<
    Methods extends PipelineMethods = PipelineMethods,
  >(): Pipeline<Methods> {
    return new CallPipeline<Methods>(this.service, this.limits, (steps, opts) =>
      this.runPipeline(steps, opts),
    )
  }

  /**
   * call invokes a generated method.
   * Calls may overlap.
   */
  call(
    method: Method,
    req: unknown = {},
    opts: CallOptions = {},
  ): Promise<unknown> {
    return new Promise((resolve, reject) => {
      if (this.phase !== "frames") {
        throw new Error("connection cannot accept calls")
      }
      if (!this.service.methods.includes(method)) {
        throw new Error("method belongs to a different service")
      }
      if (method.raw && this.requests) {
        throw new Error("raw call requires a fresh connection")
      }
      if (this.activeCalls >= this.limits.maxConcurrentCalls) {
        throw new Error("concurrent call limit exceeded")
      }
      const signal = opts.signal
      signal?.throwIfAborted()
      const request = encode(method.request, req, this.limits)
      const id = this.requestID()
      const bytes = frameBytes(
        { kind: 1, id, code: method.id, payload: request },
        this.limits,
        this.options.compression,
      )
      this.send(bytes)
      this.requests++
      this.activeCalls++

      const cleanup = () => {
        if (!this.raw) {
          signal?.removeEventListener("abort", abort)
          if (this.rawSignal?.abort === abort) this.rawSignal = undefined
        }
        this.activeCalls--
      }
      const abort = () => {
        if (this.pending.delete(id)) {
          cleanup()
          reject(signal!.reason)
          if (method.raw) this.fail(signal!.reason)
          else this.cancel(id)
        } else if (this.raw) {
          this.fail(signal!.reason)
        }
      }
      this.pending.set(id, { method, resolve, reject, cleanup })
      signal?.addEventListener("abort", abort, { once: true })
      if (method.raw && signal) this.rawSignal = { signal, abort }
    })
  }

  private requestID(): bigint {
    const id = this.nextID++
    if (this.nextID > 0xffff_ffff_ffff_ffffn) this.nextID = 1n
    if (this.pending.has(id) || this.pipelinesInFlight.has(id)) {
      throw new Error("request ID exhausted")
    }
    return id
  }

  private cancel(id: bigint): void {
    try {
      this.send(
        frameBytes(
          { kind: 5, id, code: 0, payload: new Uint8Array() },
          this.limits,
        ),
      )
    } catch (err) {
      this.fail(err)
    }
  }

  private async runPipeline(
    steps: readonly Step[],
    opts: CallOptions,
  ): Promise<void> {
    if (this.phase !== "frames") {
      throw new Error("connection cannot accept calls")
    }
    if (!this.pipelines) {
      throw new Error("pipelines were not negotiated")
    }
    if (this.pipelinesInFlight.size >= this.limits.maxConcurrentPipelines) {
      throw new RangeError("concurrent pipeline limit exceeded")
    }
    const specs = steps.map((step) => ({
      id: this.requestID(),
      methodID: step.method.id,
      suppressResponse: step.suppressResponse,
      ops: step.ops,
    }))
    const payload = encodePipeline(specs, this.limits)
    const id = this.requestID()
    const bytes = frameBytes(
      { kind: 6, id, code: 0, payload },
      this.limits,
      this.options.compression,
    )
    opts.signal?.throwIfAborted()

    const done = Promise.withResolvers<void>()
    let remaining = steps.length
    for (const [i, spec] of specs.entries()) {
      const step = steps[i]!
      this.pending.set(spec.id, {
        method: step.method,
        pipeline: true,
        suppressResponse: step.suppressResponse,
        resolve(value) {
          step.outcome = value as Outcome<unknown>
          if (--remaining === 0) done.resolve()
        },
        reject: done.reject,
      })
    }
    const abort = () => {
      for (const spec of specs) this.pending.delete(spec.id)
      this.pipelinesInFlight.delete(id)
      done.reject(opts.signal!.reason)
      this.cancel(id)
    }
    this.requests++
    this.pipelinesInFlight.set(id, (err) => {
      for (const spec of specs) this.pending.delete(spec.id)
      done.reject(err)
    })
    opts.signal?.addEventListener("abort", abort, { once: true })
    try {
      this.send(bytes)
      await done.promise
    } finally {
      opts.signal?.removeEventListener("abort", abort)
      this.pipelinesInFlight.delete(id)
      for (const spec of specs) this.pending.delete(spec.id)
    }
  }

  private send(bytes: Uint8Array): void {
    if (this.phase === "closed") throw new Error("connection closed")
    if (this.queued + bytes.length > this.limits.maxQueuedBytes) {
      throw new RangeError("write queue exceeds limit")
    }
    this.queued += bytes.length
    this.writes = this.writes.then(async () => {
      await this.writer.write(bytes)
      this.queued -= bytes.length
    })
    this.writes.catch((err) => this.fail(err))
  }

  private async read(): Promise<void> {
    try {
      while (this.phase !== "closed") {
        const { value, done } = await this.reader.read()
        if (done) {
          if (this.phase === "raw") this.raw!.close()
          throw new Error("connection closed")
        }
        if (this.phase === "raw") {
          this.raw!.push(value)
          continue
        }

        let input: Uint8Array | undefined = value
        if (this.phase === "hello") {
          this.buf.push(value)
          input = undefined
          if (!this.buf.length) continue
          const status = this.buf.peek(1)[0]!
          if (status) {
            const reply = description(this.buf)
            if (!reply) continue
            throw new HandshakeError(reply.status, reply.remote)
          }
          this.buf.take(1)
          this.phase = "frames"
          this.ready.resolve()
        }

        while (this.phase === "frames") {
          const bytes = this.buf.frame(input)
          if (!bytes) break
          input = undefined
          this.response(readFrame(bytes, this.limits, this.options.compression))
        }
      }
    } catch (err) {
      this.fail(err)
    } finally {
      this.reader.releaseLock()
    }
  }

  private response(frame: Frame): void {
    if (frame.kind !== 2 && frame.kind !== 3 && frame.kind !== 4) {
      throw new Error("invalid server frame direction")
    }

    const pending = this.pending.get(frame.id)
    if (!pending) {
      const failPipeline = this.pipelinesInFlight.get(frame.id)
      if (!failPipeline) return
      if (frame.kind !== 4) throw new Error("invalid pipeline error frame")
      this.pipelinesInFlight.delete(frame.id)
      failPipeline(
        new RemoteError(frame.code as ErrorCode, text.decode(frame.payload)),
      )
      return
    }

    let value: unknown
    let failure: unknown
    if (frame.kind === 4) {
      failure = new RemoteError(
        frame.code as ErrorCode,
        text.decode(frame.payload),
      )
    } else if (frame.kind === 3) {
      const spec = pending.method.errors.find((e) => e.id === frame.code)
      if (!spec && !pending.method.errors.length) {
        throw new Error("undeclared application error constructor")
      }
      failure = spec
        ? spec.create(decode(spec.codec, frame.payload, this.limits))
        : new UnknownApplicationError(frame.code, frame.payload.slice())
    } else if (pending.suppressResponse) {
      if (frame.payload.length) {
        throw new Error("suppressed pipeline response must be empty")
      }
    } else if (pending.method.raw) {
      if (frame.payload.length) throw new Error("raw acceptance must be empty")
      this.phase = "raw"
      this.raw = new RawConnection(
        {
          send: (v) => this.send(v),
          close: (err) => this.fail(err ?? new Error("raw connection closed")),
        },
        this.limits.maxQueuedBytes,
      )
      this.raw.push(this.buf.take(this.buf.length))
      value = this.raw
    } else value = decode(pending.method.response, frame.payload, this.limits)

    this.pending.delete(frame.id)
    pending.cleanup?.()
    if (pending.pipeline) {
      pending.resolve(
        failure ? { ok: false, error: failure } : { ok: true, value },
      )
    } else if (failure) pending.reject(failure)
    else pending.resolve(value)
  }

  private fail(err: unknown): void {
    if (this.phase === "closed") return
    this.phase = "closed"
    this.ready.reject(err)
    for (const failPipeline of this.pipelinesInFlight.values()) {
      failPipeline(err)
    }
    this.pipelinesInFlight.clear()
    for (const pending of this.pending.values()) {
      pending.cleanup?.()
      pending.reject(err)
    }
    this.pending.clear()
    this.buf.clear()
    this.raw?.close(err)
    if (this.rawSignal) {
      this.rawSignal.signal.removeEventListener("abort", this.rawSignal.abort)
    }

    this.closing = (async () => {
      try {
        await this.conn.close(err)
      } catch {
        // Release stream locks even when transport closure fails.
      }
      await this.reader.cancel(err).catch(() => {})
      await this.writes.catch(() => {})
      await this.writer.abort(err).catch(() => {})
      this.writer.releaseLock()
    })()
  }

  /**
   * close fails pending calls and waits for connection cleanup.
   * Safe to call more than once.
   */
  async close(err: unknown = new Error("client closed")): Promise<void> {
    this.fail(err)
    await this.closing
    await this.finished
  }
}

/** openRaw takes ownership of a fresh connection and accepts a raw method. */
export async function openRaw(
  service: Service,
  method: Method,
  conn: Connection,
  req: unknown = {},
  opts: ClientOptions = {},
): Promise<Connection> {
  if (!method.raw) return closeOnError(conn, new Error("method is not raw"))
  const client = await Client.connect(service, conn, opts)
  try {
    return (await client.call(method, req, opts)) as Connection
  } catch (err) {
    return closeOnError(client, err)
  }
}

/** inspect reads the schema from a fresh connection and closes it. */
export async function inspect(
  conn: Connection,
  opts: Pick<ClientOptions, "signal" | "limits"> = {},
): Promise<RemoteSchema> {
  let reader: ReadableStreamDefaultReader<Uint8Array> | undefined
  let writer: WritableStreamDefaultWriter<Uint8Array> | undefined
  const abort = () => {
    const reason = opts.signal!.reason
    reader?.cancel(reason).catch(() => {})
    closeOnError(conn, reason).catch(() => {})
  }
  opts.signal?.addEventListener("abort", abort, { once: true })
  let remote: RemoteSchema
  try {
    const buf = new ByteBuffer(normalizeLimits(opts.limits))
    opts.signal?.throwIfAborted()
    reader = conn.readable.getReader()
    writer = conn.writable.getWriter()
    await writer.write(new Uint8Array([...plugMagic, 1, 1]))
    while (true) {
      const reply = description(buf)
      if (reply) {
        if (reply.status) throw new HandshakeError(reply.status, reply.remote)
        remote = reply.remote
        break
      }
      const { value, done } = await reader.read()
      opts.signal?.throwIfAborted()
      if (done) throw new Error("truncated schema description")
      buf.push(value)
    }
  } catch (err) {
    opts.signal?.removeEventListener("abort", abort)
    reader?.releaseLock()
    writer?.releaseLock()
    return closeOnError(conn, err)
  }
  opts.signal?.removeEventListener("abort", abort)
  reader.releaseLock()
  writer.releaseLock()
  await conn.close()
  return remote
}

/** HTTPError reports HTTP failures that are not declared application errors. */
export class HTTPError extends Error {
  override readonly name = "HTTPError"
  readonly status: number
  readonly code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

/** HTTPClientOptions configures fetch calls and response limits. */
export interface HTTPClientOptions {
  fetch?: typeof fetch
  headers?: HeadersInit | (() => HeadersInit | Promise<HeadersInit>)
  limits?: Partial<Limits>
}

/** HTTPTransport makes fetch calls for generated HTTP clients. */
export class HTTPTransport {
  readonly service: Service
  readonly options: HTTPClientOptions
  private limits: Limits
  private baseURL: string
  private bindings = new Map<Method, HTTPBinding | undefined>()

  constructor(
    service: Service,
    baseURL: string,
    options: HTTPClientOptions = {},
  ) {
    this.service = service
    this.options = options
    this.baseURL = baseURL.replace(/\/+$/, "")
    this.limits = normalizeLimits(options.limits)
    for (const method of service.methods) {
      const binding = [...method.http].sort(
        (a, b) => a.verb.localeCompare(b.verb) || a.path.localeCompare(b.path),
      )[0]
      this.bindings.set(method, binding)
    }
  }

  async call(
    method: Method,
    req: unknown = {},
    opts: CallOptions = {},
  ): Promise<unknown> {
    if (!this.bindings.has(method)) {
      throw new Error("method belongs to a different service")
    }
    const binding = this.bindings.get(method)
    if (!binding) throw new Error("method has no HTTP binding")

    const params = {
      ...(method.request.json(req, this.limits, 0) as Record<string, unknown>),
    }
    const path =
      "/" +
      binding.path
        .slice(1)
        .split("/")
        .map((segment) => {
          if (segment === "{$}") return ""
          if (segment.startsWith("{") && segment.endsWith("}")) {
            const name = segment.slice(1, -1)
            const rest = name.endsWith("...")
            const key = rest ? name.slice(0, -3) : name
            const value = params[key]
            delete params[key]
            if (value == null && !rest) {
              throw new Error(`missing path parameter ${key}`)
            }
            return rest
              ? String(value ?? "")
                  .split("/")
                  .map(encodeURIComponent)
                  .join("/")
              : encodeURIComponent(String(value))
          }
          return segment
        })
        .join("/")

    const url = new URL(this.baseURL + path)
    const headers = new Headers(
      typeof this.options.headers === "function"
        ? await this.options.headers()
        : this.options.headers,
    )
    const serverFetch =
      "WebSocketPair" in globalThis ||
      ("process" in globalThis && !("window" in globalThis))
    if (serverFetch && !this.options.fetch && !headers.has("user-agent")) {
      headers.set("user-agent", "Plug")
    }
    let body: string | undefined
    if (binding.verb === "GET" || binding.verb === "DELETE") {
      for (const [name, value] of Object.entries(params)) {
        if (value == null) continue
        for (const item of Array.isArray(value) ? value : [value]) {
          url.searchParams.append(name, String(item))
        }
      }
    } else {
      body = stringifyJSON(params)
      if (utf8.encode(body).length > this.limits.maxFrameSize) {
        throw new RangeError("HTTP body exceeds limit")
      }
      headers.set("content-type", "application/json")
    }

    const res = await (this.options.fetch ?? fetch)(url, {
      method: binding.verb,
      headers,
      body,
      signal: opts.signal,
    })
    const source = await readBody(res.body, this.limits.maxFrameSize)
    if (!res.ok) {
      let envelope: Record<string, unknown> = {}
      try {
        envelope = objectValue(
          parseJSON(source, this.limits.maxDepth, this.limits.maxListElements),
        )
      } catch {
        // Non-Plug HTTP failures may have a plain text or HTML body.
      }
      const code = typeof envelope.code === "string" ? envelope.code : ""
      const message =
        typeof envelope.message === "string" ? envelope.message : res.statusText
      const spec = method.errors.find((e) => e.name === code)
      if (spec) {
        throw spec.create(
          spec.codec.json(envelope.details, this.limits, 0),
          message,
        )
      }
      throw new HTTPError(res.status, code, message)
    }

    if (method.void) {
      if (res.status !== 204 || source) {
        throw new Error("invalid void HTTP response")
      }
      return undefined
    }
    return method.response.json(
      parseJSON(source, this.limits.maxDepth, this.limits.maxListElements),
      this.limits,
      0,
    )
  }
}
