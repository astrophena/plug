// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

/** Limits bound memory and work for a connection or decoded value. */
export interface Limits {
  /** maxFrameSize bounds encoded or decompressed frame bytes (default 16 MiB). */
  maxFrameSize: number
  /** maxListElements bounds elements per list or entries per map (default 1,048,576). */
  maxListElements: number
  /** maxConcurrentCalls bounds unfinished calls per connection (default 100). */
  maxConcurrentCalls: number
  /** maxDepth bounds nested values (default 64). */
  maxDepth: number
  /** maxQueuedBytes bounds buffered input or queued output bytes (default 32 MiB). */
  maxQueuedBytes: number
  /** maxConcurrentPipelines bounds active pipelines per connection (default 16). */
  maxConcurrentPipelines?: number
  /** maxPipelineSteps bounds calls per pipeline (default 64). */
  maxPipelineSteps?: number
  /** maxPipelineOps bounds total template operations per pipeline (default 1024). */
  maxPipelineOps?: number
  /** maxPipelineRetainedBytes bounds intermediate response bytes per pipeline (default 64 MiB). */
  maxPipelineRetainedBytes?: number
}

/** ResolvedLimits holds every limit with defaults filled in. */
export type ResolvedLimits = Required<Limits>

/** defaultLimits holds the default connection and decoder limits. */
export const defaultLimits: Readonly<ResolvedLimits> = Object.freeze({
  maxFrameSize: 16 * 1024 * 1024,
  maxListElements: 1_048_576,
  maxConcurrentCalls: 100,
  maxDepth: 64,
  maxQueuedBytes: 32 * 1024 * 1024,
  maxConcurrentPipelines: 16,
  maxPipelineSteps: 64,
  maxPipelineOps: 1024,
  maxPipelineRetainedBytes: 64 * 1024 * 1024,
})

/** normalizeLimits validates overrides and fills omitted defaults. */
export function normalizeLimits(opts: Partial<Limits> = {}): ResolvedLimits {
  const limits = { ...defaultLimits, ...opts }
  for (const [name, value] of Object.entries(limits)) {
    if (!Number.isSafeInteger(value) || value <= 0) {
      throw new RangeError(`${name} must be a positive safe integer`)
    }
  }
  if (limits.maxFrameSize < 6 || limits.maxFrameSize > 0xffff_ffff) {
    throw new RangeError("maxFrameSize must be between 6 and 4294967295")
  }
  return limits
}

export const utf8: TextEncoder = new TextEncoder()

export const text: TextDecoder = new TextDecoder("utf-8", {
  fatal: true,
  ignoreBOM: true,
})

const empty = new Uint8Array()

export function uint32Size(value: number): number {
  if (value < 0x80) return 1
  if (value < 0x4000) return 2
  if (value < 0x20_0000) return 3
  return value < 0x1000_0000 ? 4 : 5
}

export function putUint32(
  bytes: Uint8Array,
  offset: number,
  value: number,
): number {
  while (value >= 128) {
    bytes[offset++] = (value & 127) | 128
    value >>>= 7
  }
  bytes[offset++] = value
  return offset
}

/**
 * Writer encodes bounded binary values.
 * Discard a Writer after an encoding error.
 */
export class Writer {
  readonly limits: Readonly<Limits>
  private buf = empty
  private size = 0
  private view?: DataView

  constructor(limits: Readonly<Limits> = defaultLimits) {
    this.limits = limits
  }

  private reserve(size: number): void {
    if (size > this.limits.maxFrameSize) {
      throw new RangeError("frame too large")
    }
    if (size > this.buf.length) this.grow(size)
  }

  private grow(size: number): void {
    const next = new Uint8Array(
      Math.min(
        this.limits.maxFrameSize,
        Math.max(size, this.buf.length * 2, 128),
      ),
    )
    next.set(this.buf.subarray(0, this.size))
    this.buf = next
    this.view = undefined
  }

  write(value: Uint8Array): void {
    this.reserve(this.size + value.length)
    this.buf.set(value, this.size)
    this.size += value.length
  }

  byte(value: number): void {
    this.reserve(this.size + 1)
    this.buf[this.size++] = value
  }

  uint(value: bigint | number): void {
    if (typeof value === "number" && value >>> 0 === value) {
      if (value < 128) this.byte(value)
      else {
        this.reserve(this.size + uint32Size(value))
        this.size = putUint32(this.buf, this.size, value)
      }
      return
    }
    this.uintBig(BigInt(value))
  }

  private uintBig(n: bigint): void {
    if (n < 0n || n > 0xffff_ffff_ffff_ffffn) {
      throw new RangeError("unsigned integer overflow")
    }
    while (n >= 128n) {
      this.byte(Number(n & 127n) | 128)
      n >>= 7n
    }
    this.byte(Number(n))
  }

  id(value: number): void {
    this.reserve(this.size + 4)
    this.buf[this.size++] = value
    this.buf[this.size++] = value >>> 8
    this.buf[this.size++] = value >>> 16
    this.buf[this.size++] = value >>> 24
  }

  float(value: number): void {
    this.reserve(this.size + 8)
    this.view ??= new DataView(this.buf.buffer)
    this.view.setFloat64(this.size, value, true)
    this.size += 8
  }

  string(value: string): void {
    const len = value.length
    if (len <= 24 && this.size + 1 + len <= this.limits.maxFrameSize) {
      if (this.size + 1 + len > this.buf.length) this.grow(this.size + 1 + len)
      const start = this.size
      this.buf[start] = len
      let i = 0
      for (; i < len; i++) {
        const code = value.charCodeAt(i)
        if (code >= 128) break
        this.buf[start + 1 + i] = code
      }
      if (i === len) {
        this.size = start + 1 + len
        return
      }
    }
    if (!value.isWellFormed()) {
      throw new TypeError("expected valid Unicode string")
    }
    const bytes = utf8.encode(value)
    this.uint(bytes.length)
    this.write(bytes)
  }

  /**
   * begin reserves a length prefix and returns the start of its body.
   * Nested bodies must be ended in reverse order.
   */
  begin(): number {
    this.byte(0)
    return this.size
  }

  /** end fills the length prefix for a body started by begin. */
  end(start: number): void {
    if (!Number.isSafeInteger(start) || start < 1 || start > this.size) {
      throw new RangeError("invalid body marker")
    }
    const length = this.size - start
    if (length < 128) {
      this.buf[start - 1] = length
      return
    }
    const extra = uint32Size(length) - 1
    const end = this.size + extra
    this.reserve(end)
    this.buf.copyWithin(start + extra, start, this.size)
    putUint32(this.buf, start - 1, length)
    this.size = end
  }

  /** finish returns an owned copy of the encoded bytes. */
  finish(): Uint8Array {
    return this.buf.slice(0, this.size)
  }
}

/** Reader decodes bounded binary values within its enclosing slice. */
export class Reader {
  readonly bytes: Uint8Array
  readonly limits: Readonly<Limits>
  offset = 0
  private view?: DataView

  constructor(bytes: Uint8Array, limits: Readonly<Limits> = defaultLimits) {
    this.bytes = bytes
    this.limits = limits
  }

  get remaining(): number {
    return this.bytes.length - this.offset
  }

  /** read consumes size bytes and returns a borrowed view. */
  read(size: number): Uint8Array {
    if (!Number.isSafeInteger(size) || size < 0 || size > this.remaining) {
      throw new RangeError("truncated value")
    }
    const value = this.bytes.subarray(this.offset, this.offset + size)
    this.offset += size
    return value
  }

  byte(): number {
    if (this.remaining < 1) throw new RangeError("truncated value")
    return this.bytes[this.offset++]!
  }

  uint(): bigint {
    let low = 0
    for (let shift = 0; shift < 28; shift += 7) {
      const b = this.byte()
      low |= (b & 127) << shift
      if (b < 128) return BigInt(low)
    }
    let n = BigInt(low)
    for (let i = 4; i < 10; i++) {
      const b = this.byte()
      if (i === 9 && b > 1) throw new RangeError("varint overflow")
      n |= BigInt(b & 127) << BigInt(i * 7)
      if (b < 128) return n
    }
    throw new RangeError("varint overflow")
  }

  uint32(): number {
    const bytes = this.bytes
    let offset = this.offset
    let value = 0
    for (let shift = 0; shift < 28; shift += 7) {
      if (offset >= bytes.length) {
        this.offset = offset
        throw new RangeError("truncated value")
      }
      const b = bytes[offset++]!
      value |= (b & 127) << shift
      if (b < 128) {
        this.offset = offset
        return value
      }
    }
    this.offset = offset
    return this.varint(value, 0x1000_0000, 0xffff_ffff, 4)
  }

  size(max: number = this.limits.maxFrameSize): number {
    const b = this.byte()
    const n = b & 127
    if (n > max) throw new RangeError("value exceeds limit")
    return b < 128 ? n : this.varint(n, 128, max)
  }

  private varint(n: number, scale: number, max: number, i = 1): number {
    const bytes = this.bytes
    let offset = this.offset
    for (; i < 10 && offset < bytes.length; i++, scale *= 128) {
      const b = bytes[offset++]!
      if (i === 9 && b > 1) {
        this.offset = offset
        throw new RangeError("varint overflow")
      }
      n += (b & 127) * scale
      if (n > max) {
        this.offset = offset
        throw new RangeError("value exceeds limit")
      }
      if (b < 128) {
        this.offset = offset
        return n
      }
    }
    this.offset = offset
    throw new RangeError("truncated value")
  }

  id(): number {
    if (this.remaining < 4) throw new RangeError("truncated value")
    const { bytes, offset } = this
    this.offset += 4
    return (
      (bytes[offset]! |
        (bytes[offset + 1]! << 8) |
        (bytes[offset + 2]! << 16) |
        (bytes[offset + 3]! << 24)) >>>
      0
    )
  }

  float(): number {
    if (this.remaining < 8) throw new RangeError("truncated value")
    this.view ??= new DataView(this.bytes.buffer, this.bytes.byteOffset)
    const value = this.view.getFloat64(this.offset, true)
    this.offset += 8
    return value
  }

  string(): string {
    const size = this.size()
    if (size > this.remaining) throw new RangeError("truncated value")
    if (size > 24) return text.decode(this.read(size))
    let value = ""
    const end = this.offset + size
    for (let i = this.offset; i < end; i++) {
      const b = this.bytes[i]!
      if (b >= 128) return text.decode(this.read(size))
      value += String.fromCharCode(b)
    }
    this.offset = end
    return value
  }

  body(): Reader {
    return new Reader(this.read(this.size()), this.limits)
  }
}

export function concat(chunks: readonly Uint8Array[]): Uint8Array {
  const result = new Uint8Array(chunks.reduce((n, v) => n + v.length, 0))
  let offset = 0
  for (const chunk of chunks) {
    result.set(chunk, offset)
    offset += chunk.length
  }
  return result
}

export function hex(value: string): Uint8Array {
  if (!/^[a-f0-9]{64}$/.test(value)) throw new Error("invalid schema hash")
  return Uint8Array.from(value.match(/../g)!, (v) => parseInt(v, 16))
}

export function toHex(value: Uint8Array): string {
  return Array.from(value, (b) => b.toString(16).padStart(2, "0")).join("")
}

export function equal(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((v, i) => v === b[i])
}
