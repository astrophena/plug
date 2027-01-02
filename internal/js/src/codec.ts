// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { defaultLimits, type Limits, Reader, text, Writer } from "./binary.ts"
import { JSONNumber, objectValue } from "./json.ts"

export { Reader, Writer } from "./binary.ts"

/** CodecMeta describes a codec's schema structure for pipeline splices. */
export type CodecMeta =
  | { kind: "primitive"; name: string }
  | { kind: "newtype"; name: string; underlying: string }
  | { kind: "optional"; inner: Codec }
  | { kind: "list"; element: Codec }
  | { kind: "map"; key: Codec; value: Codec }
  | {
      kind: "record"
      name: string
      typeArgs?: readonly Codec[]
      fields: readonly Field[]
    }
  | {
      kind: "sum"
      name: string
      typeArgs?: readonly Codec[]
      constructors: readonly SumConstructor[]
    }

/** Codec validates values and converts binary and JSON representations. */
export interface Codec<T = unknown> {
  readonly optional?: boolean
  readonly meta?: CodecMeta
  encode(writer: Writer, value: unknown, depth: number): void
  decode(reader: Reader, depth: number): T
  json(value: unknown, limits: Readonly<Limits>, depth: number): T
}

/** Field pairs a generated field name with its codec, in wire order. */
export interface Field {
  name: string
  codec: Codec
}

/** SumConstructor describes a generated sum variant for sum(). */
export interface SumConstructor {
  name: string
  id: number
  fields: readonly Field[]
}

/** UnknownSum preserves an unrecognized native constructor for forwarding. */
export class UnknownSum {
  readonly type = "$unknown"
  readonly constructorID: number
  readonly payload: Uint8Array

  constructor(constructorID: number, payload: Uint8Array) {
    this.constructorID = constructorID
    this.payload = payload
  }
}

const alphabet =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
const digits = Uint8Array.from({ length: 128 }, (_, code) => {
  const digit = alphabet.indexOf(String.fromCharCode(code))
  return digit < 0 ? 255 : digit
})
const validBase64 = /^[A-Za-z0-9+/]*(?:==|=)?$/

interface NodeBuffer extends Uint8Array {
  toString(encoding?: "base64"): string
}

interface NodeBufferStatic {
  from(buf: ArrayBufferLike, byteOffset: number, length: number): NodeBuffer
  from(value: string, encoding: "base64"): NodeBuffer
}

const nativeToBase64 = (
  Uint8Array.prototype as Uint8Array & { toBase64?(): string }
).toBase64
const nativeFromBase64 = (
  Uint8Array as typeof Uint8Array & { fromBase64?(v: string): Uint8Array }
).fromBase64
const nodeBuffer = (globalThis as { Buffer?: NodeBufferStatic }).Buffer

/** base64 encodes bytes as standard padded base64. */
export function base64(value: Uint8Array): string {
  if (typeof nativeToBase64 === "function") return nativeToBase64.call(value)
  if (nodeBuffer) {
    return nodeBuffer
      .from(value.buffer, value.byteOffset, value.byteLength)
      .toString("base64")
  }
  const chunk = new Uint8Array(
    Math.min(16 * 1024, Math.ceil(value.length / 3) * 4),
  )
  let result = ""
  for (let start = 0; start < value.length; ) {
    let size = 0
    while (start < value.length && size < chunk.length) {
      const left = value.length - start
      const a = value[start++]!
      const b = left > 1 ? value[start++]! : 0
      const c = left > 2 ? value[start++]! : 0
      chunk[size++] = alphabet.charCodeAt(a >> 2)
      chunk[size++] = alphabet.charCodeAt(((a & 3) << 4) | (b >> 4))
      chunk[size++] =
        left > 1 ? alphabet.charCodeAt(((b & 15) << 2) | (c >> 6)) : 61
      chunk[size++] = left > 2 ? alphabet.charCodeAt(c & 63) : 61
    }
    result += text.decode(chunk.subarray(0, size))
  }
  return result
}

/** unbase64 decodes standard padded base64, allowing CR/LF as Go does. */
export function unbase64(value: string): Uint8Array {
  const clean =
    value.includes("\r") || value.includes("\n")
      ? value.replace(/[\r\n]/g, "")
      : value
  if (clean.length % 4) throw new TypeError("invalid base64")
  const padding = clean.endsWith("==") ? 2 : clean.endsWith("=") ? 1 : 0
  const length = (clean.length / 4) * 3 - padding

  if (typeof nativeFromBase64 === "function") {
    try {
      const decoded = nativeFromBase64.call(Uint8Array, clean)
      if (decoded.length !== length) throw new TypeError("invalid base64")
      return decoded
    } catch (err) {
      if (err instanceof SyntaxError) throw new TypeError("invalid base64")
      throw err
    }
  }

  if (nodeBuffer) {
    const buf = nodeBuffer.from(clean, "base64")
    if (
      buf.byteLength !== length ||
      (buf.toString("base64") !== clean && !validBase64.test(clean))
    ) {
      throw new TypeError("invalid base64")
    }
    return new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength)
  }

  const end = clean.length - padding
  const result = new Uint8Array(length)
  let offset = 0
  for (let i = 0; i < clean.length; i += 4) {
    const a = digits[clean.charCodeAt(i)] ?? 255
    const b = digits[clean.charCodeAt(i + 1)] ?? 255
    const c = i + 2 < end ? (digits[clean.charCodeAt(i + 2)] ?? 255) : 0
    const d = i + 3 < end ? (digits[clean.charCodeAt(i + 3)] ?? 255) : 0
    if ((a | b | c | d) === 255) throw new TypeError("invalid base64")
    result[offset++] = (a << 2) | (b >> 4)
    if (offset < result.length) result[offset++] = (b << 4) | (c >> 2)
    if (offset < result.length) result[offset++] = (c << 6) | d
  }
  return result
}

function nesting(limits: Readonly<Limits>, depth: number): void {
  if (depth > limits.maxDepth) throw new RangeError("nesting exceeds limit")
}

function integer(value: unknown, min: number, max: number): number {
  if (value instanceof JSONNumber) value = integerToken(value.token)
  if (typeof value !== "number" || !Number.isSafeInteger(value)) {
    throw new RangeError("expected a safe integer")
  }
  if (value < min || value > max) {
    throw new RangeError("integer outside schema range")
  }
  return value
}

function integerToken(token: string): number | bigint {
  if (/^-?\d+$/.test(token)) {
    const value = Number(token)
    if (Number.isSafeInteger(value)) return value || 0
  }
  const [, sign, whole, fraction = "", exponent = "0"] =
    /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(token)!
  let digits = (whole! + fraction).replace(/^0+/, "")
  let scale = Number(exponent) - fraction.length
  if (!digits) return 0
  if (scale < 0) {
    const end = digits.length + scale
    if (end < 1 || /[^0]/.test(digits.slice(end))) {
      throw new RangeError("expected an integer")
    }
    digits = digits.slice(0, end)
    scale = 0
  }
  if (digits.length + scale > 20) {
    throw new RangeError("integer outside schema range")
  }
  return narrowInteger(BigInt(sign! + digits + "0".repeat(scale)))
}

/** Integer64 is a 64-bit schema integer, using bigint beyond the safe number range. */
export type Integer64 = number | bigint

function narrowInteger(value: bigint): Integer64 {
  const n = Number(value)
  return Number.isSafeInteger(n) ? n : value
}

function int64(signed: boolean): Codec<Integer64> {
  const min = signed ? -(1n << 63n) : 0n
  const max = (1n << (signed ? 63n : 64n)) - 1n
  function validate(value: unknown): Integer64 {
    if (value instanceof JSONNumber) value = integerToken(value.token)
    if (typeof value === "number" && Number.isSafeInteger(value)) {
      if (signed || value >= 0) return value
    } else if (typeof value === "bigint" && value >= min && value <= max) {
      return narrowInteger(value)
    }
    throw new RangeError("integer outside schema range or precision")
  }
  return {
    meta: { kind: "primitive", name: signed ? "i64" : "u64" },
    encode(w, value) {
      const n = validate(value)
      if (!signed) w.uint(n)
      else if (typeof n === "number" && n >= -(2 ** 52) && n < 2 ** 52) {
        w.uint(n < 0 ? -(n + 1) * 2 + 1 : n * 2)
      } else {
        const wide = BigInt(n)
        w.uint((wide << 1n) ^ (wide >> 63n))
      }
    },
    decode(r) {
      const n = r.uint()
      return narrowInteger(signed ? (n >> 1n) ^ -(n & 1n) : n)
    },
    json: validate,
  }
}

export const i32: Codec<number> = {
  meta: { kind: "primitive", name: "i32" },
  encode(w, value) {
    const n = integer(value, -0x8000_0000, 0x7fff_ffff)
    w.uint(n < 0 ? -(n + 1) * 2 + 1 : n * 2)
  },
  decode(r) {
    const n = r.uint32()
    return (n >>> 1) ^ -(n & 1)
  },
  json: (value) => integer(value, -0x8000_0000, 0x7fff_ffff),
}

export const u32: Codec<number> = {
  meta: { kind: "primitive", name: "u32" },
  encode(w, value) {
    w.uint(integer(value, 0, 0xffff_ffff))
  },
  decode: (r) => r.uint32(),
  json: (value) => integer(value, 0, 0xffff_ffff),
}

/** i64 decodes safe integers as number and out-of-range values as bigint. */
export const i64: Codec<Integer64> = int64(true)

/** u64 decodes safe integers as number and out-of-range values as bigint. */
export const u64: Codec<Integer64> = int64(false)

export const bool: Codec<boolean> = {
  meta: { kind: "primitive", name: "bool" },
  encode(w, value) {
    if (typeof value !== "boolean") throw new TypeError("expected boolean")
    w.byte(Number(value))
  },
  decode(r) {
    const value = r.byte()
    if (value > 1) throw new TypeError("invalid boolean tag")
    return value === 1
  },
  json(value) {
    if (typeof value !== "boolean") throw new TypeError("expected boolean")
    return value
  },
}

/** f64 supports IEEE 754 binary values; its JSON representation must be finite. */
export const f64: Codec<number> = {
  meta: { kind: "primitive", name: "f64" },
  encode(w, value) {
    if (typeof value !== "number") throw new TypeError("expected number")
    w.float(value)
  },
  decode: (r) => r.float(),
  json(value) {
    if (value instanceof JSONNumber) value = Number(value.token)
    if (typeof value !== "number" || !Number.isFinite(value)) {
      throw new TypeError("expected finite number")
    }
    return value
  },
}

/** string validates Unicode and encodes UTF-8, preserving a leading BOM. */
export const string: Codec<string> = {
  meta: { kind: "primitive", name: "string" },
  encode(w, value) {
    if (typeof value !== "string") {
      throw new TypeError("expected valid Unicode string")
    }
    w.string(value)
  },
  decode: (r) => r.string(),
  json(value) {
    if (typeof value !== "string" || !value.isWellFormed()) {
      throw new TypeError("expected valid Unicode string")
    }
    return value
  },
}

/** bytes represents binary data as standard padded base64 strings. */
export const bytes: Codec<string> = {
  meta: { kind: "primitive", name: "bytes" },
  encode(w, value) {
    if (typeof value !== "string") {
      throw new TypeError("expected base64 string")
    }
    const decoded = unbase64(value)
    w.uint(decoded.length)
    w.write(decoded)
  },
  decode: (r) => base64(r.read(r.size())),
  json(value) {
    if (typeof value !== "string") {
      throw new TypeError("expected base64 string")
    }
    return base64(unbase64(value))
  },
}

const NANOS_PER_SECOND = 1_000_000_000

function instant(value: unknown): [number, number] {
  if (typeof value !== "string") {
    throw new TypeError("expected RFC 3339 timestamp")
  }
  const match =
    /^(\d{4}-\d\d-\d\d)T(\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)$/.exec(
      value,
    )
  if (!match) throw new TypeError("invalid RFC 3339 timestamp")
  const [, date, clock, fraction = "", zone] = match
  const local = new Date(date + "T" + clock + "Z")
  if (
    !Number.isFinite(local.getTime()) ||
    !local.toISOString().startsWith(date + "T" + clock)
  ) {
    throw new TypeError("invalid calendar date or time")
  }
  const seconds = Date.parse(date + "T" + clock + zone) / 1000
  if (!Number.isFinite(seconds)) throw new TypeError("invalid timestamp offset")
  return [seconds, Number(fraction.slice(0, 9).padEnd(9, "0"))]
}

/** Timestamp is an RFC 3339 instant, or its wire components outside the RFC year range. */
export type Timestamp = string | { seconds: Integer64; nanos: number }

function utc(seconds: Integer64, nanos: number): Timestamp {
  if (seconds < -62167219200 || seconds > 253402300799) {
    return { seconds, nanos }
  }
  const date = new Date(Number(seconds) * 1000).toISOString().split(".")[0]
  return (
    date +
    (nanos ? "." + String(nanos).padStart(9, "0").replace(/0+$/, "") : "") +
    "Z"
  )
}

/** time preserves nanoseconds and returns RFC 3339 timestamps in UTC. */
export const time: Codec<Timestamp> = {
  meta: { kind: "primitive", name: "time" },
  encode(w, value, depth) {
    if (typeof value === "object" && value !== null) {
      const { seconds, nanos } = objectValue(value)
      i64.encode(w, seconds, depth)
      w.uint(integer(nanos, 0, NANOS_PER_SECOND - 1))
      return
    }
    const [seconds, nanos] = instant(value)
    i64.encode(w, seconds, depth)
    w.uint(nanos)
  },
  decode(r, depth) {
    const seconds = i64.decode(r, depth)
    const nanos = r.uint32()
    if (nanos >= NANOS_PER_SECOND) throw new RangeError("invalid nanoseconds")
    return utc(seconds, nanos)
  },
  json(value) {
    const result = utc(...instant(value))
    if (typeof result !== "string") {
      throw new RangeError("year outside RFC 3339 range")
    }
    return result
  },
}

export const voidCodec: Codec<void> = {
  meta: { kind: "primitive", name: "void" },
  encode(_w, value) {
    if (value !== undefined) throw new TypeError("expected void")
  },
  decode: () => undefined,
  json(value) {
    if (value !== undefined) throw new TypeError("expected void")
  },
}

export function newtype<T>(name: string, base: Codec<T>): Codec<T> {
  const underlying = base.meta?.kind === "primitive" ? base.meta.name : ""
  return {
    meta: { kind: "newtype", name, underlying },
    encode: base.encode,
    decode: base.decode,
    json: base.json,
  }
}

export function optional<T>(codec: Codec<T>): Codec<T | null> {
  return {
    optional: true,
    meta: { kind: "optional", inner: codec },
    encode(w, value, depth) {
      w.byte(Number(value != null))
      if (value != null) codec.encode(w, value, depth)
    },
    decode(r, depth) {
      return bool.decode(r, depth) ? codec.decode(r, depth) : null
    },
    json: (v, limits, depth) =>
      v == null ? null : codec.json(v, limits, depth),
  }
}

export function list<T>(codec: Codec<T>): Codec<T[]> {
  return {
    meta: { kind: "list", element: codec },
    encode(w, value, depth) {
      nesting(w.limits, depth)
      if (!Array.isArray(value) || value.length > w.limits.maxListElements) {
        throw new TypeError("invalid list length")
      }
      w.uint(value.length)
      for (const item of value) codec.encode(w, item, depth + 1)
    },
    decode(r, depth) {
      nesting(r.limits, depth)
      const count = r.size(r.limits.maxListElements)
      const value: T[] = []
      for (let i = 0; i < count; i++) value.push(codec.decode(r, depth + 1))
      return value
    },
    json(value, limits, depth) {
      nesting(limits, depth)
      if (!Array.isArray(value) || value.length > limits.maxListElements) {
        throw new TypeError("invalid list length")
      }
      return value.map((v) => codec.json(v, limits, depth + 1))
    },
  }
}

/** MapValue keeps numeric and string key types and spells large integers as decimal strings. */
export type MapValue<K, V> = Record<
  K extends bigint ? `${bigint}` : Extract<K, string | number>,
  V
>

/** map uses stringified scalar keys in both application and JSON objects. */
export function map<K, V>(
  key: Codec<K>,
  item: Codec<V>,
): Codec<MapValue<K, V>> {
  const stringKey =
    key === string ||
    (key.meta?.kind === "newtype" && key.meta.underlying === "string")
  function entries(value: unknown, limits: Readonly<Limits>, depth: number) {
    nesting(limits, depth)
    const pairs = Object.entries(objectValue(value))
    if (pairs.length > limits.maxListElements) {
      throw new RangeError("map size exceeds limit")
    }
    return pairs.map(([name, v]) => {
      if (!stringKey && !/^(?:0|-?[1-9]\d*)$/.test(name)) {
        throw new TypeError("invalid integer map key")
      }
      const k = key.json(
        stringKey ? name : new JSONNumber(name),
        limits,
        depth + 1,
      )
      return [k, v] as const
    })
  }
  return {
    meta: { kind: "map", key, value: item },
    encode(w, value, depth) {
      const pairs = entries(value, w.limits, depth)
      w.uint(pairs.length)
      for (const [k, v] of pairs) {
        key.encode(w, k, depth + 1)
        item.encode(w, v, depth + 1)
      }
    },
    decode(r, depth) {
      nesting(r.limits, depth)
      const count = r.size(r.limits.maxListElements)
      const result: Record<string, V> = {}
      for (let i = 0; i < count; i++) {
        const k = String(key.decode(r, depth + 1))
        if (Object.hasOwn(result, k)) throw new TypeError("duplicate map key")
        setField(result, k, item.decode(r, depth + 1))
      }
      return result as MapValue<K, V>
    },
    json(value, limits, depth) {
      return Object.fromEntries(
        entries(value, limits, depth).map(([k, v]) => [
          String(k),
          item.json(v, limits, depth + 1),
        ]),
      ) as MapValue<K, V>
    },
  }
}

function setField(
  object: Record<string, unknown>,
  name: string,
  value: unknown,
): void {
  // Bypass inherited setters and keep __proto__ as an own data property.
  if (name in Object.prototype) {
    Object.defineProperty(object, name, {
      value,
      enumerable: true,
      writable: true,
      configurable: true,
    })
  } else object[name] = value
}

/** fields encodes a request or error body without a length prefix. */
export function fields<T>(members: readonly Field[], tag?: string): Codec<T> {
  const known = new Set(members.map((f) => f.name))
  if (tag !== undefined) known.add("type")

  return {
    encode(w, value, depth) {
      nesting(w.limits, depth)
      const object = objectValue(value)
      let end = members.length
      while (
        end &&
        members[end - 1]!.codec.optional &&
        (!Object.hasOwn(object, members[end - 1]!.name) ||
          object[members[end - 1]!.name] == null)
      )
        end--

      for (let i = 0; i < end; i++) {
        const field = members[i]!
        field.codec.encode(
          w,
          Object.hasOwn(object, field.name) ? object[field.name] : undefined,
          depth + 1,
        )
      }
    },
    decode(r, depth) {
      nesting(r.limits, depth)
      const object: Record<string, unknown> = {}
      if (tag !== undefined) setField(object, "type", tag)

      for (const field of members) {
        const codec = field.codec
        const optional = codec.optional
        if (optional && r.remaining === 0) continue
        const item = codec.decode(r, depth + 1)
        if (!optional || item != null) setField(object, field.name, item)
      }

      // Skip fields added by newer schemas.
      if (r.remaining !== 0) r.read(r.remaining)
      return object as T
    },
    json(input, limits, depth) {
      nesting(limits, depth)
      const value = objectValue(input)
      // HTTP error envelopes can carry the constructor name in code alone.
      if (
        tag !== undefined &&
        Object.hasOwn(value, "type") &&
        value.type !== tag
      ) {
        throw new TypeError("invalid constructor type")
      }
      for (const key of Object.keys(value)) {
        if (!known.has(key)) throw new TypeError(`unknown field ${key}`)
      }

      const object: Record<string, unknown> = {}
      if (tag !== undefined) setField(object, "type", tag)

      for (const field of members) {
        const item = field.codec.json(
          Object.hasOwn(value, field.name) ? value[field.name] : undefined,
          limits,
          depth + 1,
        )
        if (item != null || !field.codec.optional) {
          setField(object, field.name, item)
        }
      }
      return object as T
    },
  }
}

/** record adds the body length required for a named record. */
export function record<T>(
  name: string,
  members: readonly Field[],
  typeArgs?: readonly Codec[],
): Codec<T> {
  const body = fields<T>(members)
  return {
    meta: { kind: "record", name, typeArgs, fields: members },
    encode(w, value, depth) {
      const start = w.begin()
      body.encode(w, value, depth)
      w.end(start)
    },
    decode: (r, depth) => body.decode(r.body(), depth),
    json: body.json,
  }
}

/** sum retains unknown binary constructors and rejects unknown JSON variants. */
export function sum<T>(
  name: string,
  constructors: readonly SumConstructor[],
  typeArgs?: readonly Codec[],
): Codec<T | UnknownSum> {
  const compiled = constructors.map((c) => ({
    ...c,
    codec: fields(c.fields, c.name),
  }))
  return {
    meta: { kind: "sum", name, typeArgs, constructors },
    encode(w, value, depth) {
      if (value instanceof UnknownSum) {
        if (
          !Number.isInteger(value.constructorID) ||
          value.constructorID < 0 ||
          value.constructorID > 0xffff_ffff
        )
          throw new RangeError("invalid constructor ID")
        w.id(value.constructorID)
        w.uint(value.payload.length)
        w.write(value.payload)
        return
      }
      const type = objectValue(value).type
      const ctor = compiled.find((c) => c.name === type)
      if (!ctor) throw new TypeError("unknown constructor")
      w.id(ctor.id)
      const start = w.begin()
      ctor.codec.encode(w, value, depth)
      w.end(start)
    },
    decode(r, depth) {
      const id = r.id()
      const body = r.body()
      const ctor = compiled.find((c) => c.id === id)
      return ctor
        ? (ctor.codec.decode(body, depth) as T)
        : new UnknownSum(id, body.bytes.slice())
    },
    json(value, limits, depth) {
      const type = objectValue(value).type
      const ctor = compiled.find((c) => c.name === type)
      if (!ctor) throw new TypeError("unknown constructor")
      return ctor.codec.json(value, limits, depth) as T
    },
  }
}

/** encode returns a bounded native value. */
export function encode<T>(
  codec: Codec<T>,
  value: T,
  limits: Readonly<Limits> = defaultLimits,
): Uint8Array {
  const w = new Writer(limits)
  codec.encode(w, value, 0)
  return w.finish()
}

/** decode rejects extra bytes outside an extensible request or named body. */
export function decode<T>(
  codec: Codec<T>,
  bytes: Uint8Array,
  limits: Readonly<Limits> = defaultLimits,
): T {
  const r = new Reader(bytes, limits)
  const value = codec.decode(r, 0)
  if (r.remaining) throw new Error("trailing value bytes")
  return value
}
