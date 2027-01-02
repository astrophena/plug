// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import {
  concat,
  hex,
  type Limits,
  putUint32,
  Reader,
  text,
  uint32Size,
  utf8,
} from "./binary.ts"
import type { Codec } from "./codec.ts"

const maxRetainedBufferSize = 64 * 1024

export const plugMagic: Uint8Array = Uint8Array.of(0x50, 0x4c, 0x55, 0x47)

/** HTTPBinding maps a method to an HTTP verb and path pattern. */
export interface HTTPBinding {
  verb: string
  path: string
}

/** ErrorSpec maps a declared error to its codec and class. */
export interface ErrorSpec {
  name: string
  id: number
  status: number
  codec: Codec
  create(details: unknown, message?: string): ApplicationError
}

/** InputField describes a field's HTTP text representation. */
export interface InputField {
  name: string
  scalar: string
  list: boolean
}

/** Method describes a generated method. */
export interface Method {
  name: string
  operation?: string
  id: number
  request: Codec
  response: Codec
  raw: boolean
  void: boolean
  public: boolean
  permission: string
  errors: readonly ErrorSpec[]
  http: readonly HTTPBinding[]
  fields: readonly InputField[]
  status?: (value: unknown) => number
}

/**
 * Service holds generated schema metadata.
 * Do not mutate it after construction.
 */
export interface Service {
  package: string
  major: number
  family: string
  fingerprint: string
  /**
   * source is the canonical schema text.
   * Required by servers for inspection and handshake rejections.
   */
  source?: string
  /** newtypes maps newtype names to their underlying primitive names. */
  newtypes?: Readonly<Record<string, string>>
  methods: readonly Method[]
}

/** Compression encodes independent Zstandard payloads with bounded output. */
export interface Compression {
  compress(payload: Uint8Array): Uint8Array | undefined
  decompress(payload: Uint8Array, max: number): Uint8Array
}

export interface Frame {
  kind: number
  id: bigint
  code: number
  payload: Uint8Array
}

export function frameBytes(
  frame: Frame,
  limits: Readonly<Limits>,
  compression?: Compression,
): Uint8Array {
  if (frame.id < 0n || frame.id > 0xffff_ffff_ffff_ffffn) {
    throw new RangeError("unsigned integer overflow")
  }
  const id32 = frame.id <= 0xffff_ffffn ? Number(frame.id) : undefined
  let idSize: number
  if (id32 === undefined) {
    idSize = 1
    for (let n = frame.id; n >= 128n; n >>= 7n) idSize++
  } else idSize = uint32Size(id32)
  const codeSize =
    frame.kind === 1 || frame.kind === 3 ? 4 : frame.kind === 4 ? 1 : 0
  const headerSize = 1 + idSize + codeSize

  // The decoded frame must fit even when compression makes it smaller.
  if (headerSize + frame.payload.length > limits.maxFrameSize) {
    throw new RangeError("frame too large")
  }

  let payload = frame.payload
  let kind = frame.kind
  if (compression && payload.length) {
    const compressed = compression.compress(payload)
    if (compressed) {
      payload = compressed
      kind |= 128
    }
  }
  const size = headerSize + payload.length
  if (size > limits.maxFrameSize) throw new RangeError("frame too large")

  const result = new Uint8Array(uint32Size(size) + size)
  let offset = putUint32(result, 0, size)
  result[offset++] = kind
  if (id32 === undefined) {
    let id = frame.id
    while (id >= 128n) {
      result[offset++] = Number(id & 127n) | 128
      id >>= 7n
    }
    result[offset++] = Number(id)
  } else offset = putUint32(result, offset, id32)
  if (codeSize === 4) {
    result[offset] = frame.code
    result[offset + 1] = frame.code >>> 8
    result[offset + 2] = frame.code >>> 16
    result[offset + 3] = frame.code >>> 24
  } else if (codeSize === 1) result[offset] = frame.code
  result.set(payload, offset + codeSize)
  return result
}

export function readFrame(
  bytes: Uint8Array,
  limits: Readonly<Limits>,
  compression?: Compression,
): Frame {
  const r = new Reader(bytes, limits)
  const tag = r.byte()
  const kind = tag & 127
  if (kind < 1 || kind > 6) throw new Error("invalid frame kind")
  const id = r.uint()
  if (id === 0n) throw new Error("zero request ID")
  const code = kind === 1 || kind === 3 ? r.id() : kind === 4 ? r.byte() : 0
  const headerSize = r.offset
  let payload = r.read(r.remaining)
  if (tag & 128) {
    if (!compression) throw new Error("compression was not negotiated")
    payload = compression.decompress(payload, limits.maxFrameSize - headerSize)
  }
  if (kind === 5 && payload.length) {
    throw new Error("cancel frame has a payload")
  }
  if (kind === 4) {
    if (code < ErrorCode.BadRequest || code > ErrorCode.DependencyFailed) {
      throw new Error(`unknown core error code ${code}`)
    }
    text.decode(payload)
  }
  return { kind, id, code, payload }
}

export class ByteBuffer {
  readonly limits: Readonly<Limits>
  private buf: Uint8Array = new Uint8Array()
  private start = 0
  private end = 0

  constructor(limits: Readonly<Limits>) {
    this.limits = limits
  }

  get length(): number {
    return this.end - this.start
  }

  push(bytes: Uint8Array): void {
    if (this.length + bytes.length > this.limits.maxQueuedBytes) {
      throw new RangeError("queued bytes exceed limit")
    }
    const size = this.length + bytes.length
    if (this.end + bytes.length > this.buf.length) {
      if (size <= this.buf.length) {
        this.buf.copyWithin(0, this.start, this.end)
      } else {
        const next = new Uint8Array(
          Math.min(
            this.limits.maxQueuedBytes,
            Math.max(size, this.buf.length * 2, 128),
          ),
        )
        next.set(this.buf.subarray(this.start, this.end))
        this.buf = next
      }
      this.end = this.length
      this.start = 0
    }
    this.buf.set(bytes, this.end)
    this.end += bytes.length
  }

  take(size: number): Uint8Array {
    if (size < 0 || size > this.length) {
      throw new RangeError("buffer underflow")
    }
    const value = this.buf.slice(this.start, this.start + size)
    this.start += size
    if (this.start === this.end) {
      this.start = this.end = 0
      if (this.buf.length > maxRetainedBufferSize) this.clear()
    }
    return value
  }

  snapshot(): Uint8Array {
    return this.buf.slice(this.start, this.end)
  }

  clear(): void {
    this.buf = new Uint8Array()
    this.start = this.end = 0
  }

  peek(size: number): Uint8Array {
    return this.buf.subarray(this.start, this.start + size)
  }

  frame(input?: Uint8Array): Uint8Array | undefined {
    if (input && (this.length || !(input.buffer instanceof ArrayBuffer))) {
      this.push(input)
      input = undefined
    }
    if (input && input.length > this.limits.maxQueuedBytes) {
      throw new RangeError("queued bytes exceed limit")
    }

    const bytes = input ?? this.buf
    const start = input ? 0 : this.start
    const length = input?.length ?? this.length
    let size = 0
    const prefix = Math.min(length, 10)
    for (let i = 0, scale = 1; i < prefix; i++, scale *= 128) {
      const b = bytes[start + i]!
      if (i === 9 && b > 1) throw new Error("frame length overflow")
      size += (b & 127) * scale
      if (size > this.limits.maxFrameSize) {
        throw new RangeError("frame too large")
      }
      if (b < 128) {
        const offset = i + 1
        const total = offset + size
        if (length < total) break
        if (input) {
          if (total < length) this.push(input.subarray(total))
          return input.slice(offset, total)
        }
        this.start += offset
        return this.take(size)
      }
    }
    if (input) this.push(input)
    return undefined
  }
}

/** ErrorCode identifies a core Plug protocol failure. */
export const ErrorCode = {
  BadRequest: 1,
  Internal: 2,
  Unauthenticated: 3,
  PermissionDenied: 4,
  Unimplemented: 5,
  Pipeline: 6,
  DependencyFailed: 7,
} as const

export type ErrorCode = (typeof ErrorCode)[keyof typeof ErrorCode]

/** RemoteError reports a core Plug protocol failure. */
export class RemoteError extends Error {
  override readonly name = "RemoteError"
  readonly code: ErrorCode

  constructor(code: ErrorCode, message: string) {
    super(message)
    this.code = code
  }
}

/** ApplicationError is the base class for generated error types. */
export class ApplicationError<D = unknown> extends Error {
  override readonly name: string = "ApplicationError"
  readonly code: string
  readonly constructorID: number
  readonly details: D

  constructor(
    code: string,
    constructorID: number,
    details: D,
    message: string = code,
  ) {
    super(message)
    this.code = code
    this.constructorID = constructorID
    this.details = details
  }
}

/** UnknownApplicationError preserves an unrecognized error constructor for native forwarding. */
export class UnknownApplicationError extends ApplicationError<Uint8Array> {
  override readonly name = "UnknownApplicationError"

  constructor(id: number, payload: Uint8Array) {
    super("$unknown", id, payload, "unknown application error")
  }
}

export function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export function protocolFailure(id: bigint, err: RemoteError): Frame {
  return { kind: 4, id, code: err.code, payload: utf8.encode(err.message) }
}

export function callHello(
  service: Service,
  strict = false,
  compression = false,
  pipelines = false,
): Uint8Array {
  return concat([
    plugMagic,
    Uint8Array.of(
      1,
      (strict ? 2 : 0) | (compression ? 4 : 0) | (pipelines ? 8 : 0),
    ),
    hex(service.family).subarray(0, 16),
    hex(service.fingerprint).subarray(0, 16),
  ])
}
