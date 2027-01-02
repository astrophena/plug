// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import {
  defaultLimits,
  type Limits,
  Reader,
  type ResolvedLimits,
  Writer,
} from "./binary.ts"
import { type Codec, decode, UnknownSum } from "./codec.ts"

/** PathSegment selects a field, list element, or canonically encoded map key. */
export type PathSegment =
  | { kind: "field"; name: string }
  | { kind: "index"; index: number }
  | { kind: "mapKey"; key: Uint8Array }

/** PipelineOp adds wire bytes or a previous result to a request template. */
export type PipelineOp =
  | { kind: "literal"; bytes: Uint8Array }
  | {
      kind: "splice"
      step: number
      path: readonly PathSegment[]
      /** expect is the canonical destination schema type, such as list<User> or string?. */
      expect: string
    }
  | { kind: "beginLength" }
  | { kind: "endLength" }

export interface PipelineStep {
  id: bigint
  methodID: number
  suppressResponse: boolean
  ops: readonly PipelineOp[]
}

export function encodePipeline(
  steps: readonly PipelineStep[],
  limits: Readonly<ResolvedLimits>,
): Uint8Array {
  if (!steps.length) throw new RangeError("pipeline has no steps")
  if (steps.length > limits.maxPipelineSteps) {
    throw new RangeError("pipeline step count exceeds limit")
  }
  const w = new Writer(limits)
  const ids = new Set<bigint>()
  let remainingOps = limits.maxPipelineOps
  w.uint(steps.length)
  for (const [index, step] of steps.entries()) {
    if (!step.id || ids.has(step.id)) {
      throw new Error("invalid pipeline step ID")
    }
    ids.add(step.id)
    if (step.ops.length > remainingOps) {
      throw new RangeError("pipeline operation count exceeds limit")
    }
    remainingOps -= step.ops.length
    w.uint(step.id)
    w.id(step.methodID)
    w.byte(Number(step.suppressResponse))
    w.uint(step.ops.length)
    encodeOps(step.ops, index, w)
  }
  return w.finish()
}

function encodeOps(ops: readonly PipelineOp[], index: number, w: Writer): void {
  let depth = 0
  for (const op of ops) {
    switch (op.kind) {
      case "literal":
        w.byte(1)
        w.uint(op.bytes.length)
        w.write(op.bytes)
        break
      case "splice":
        if (!Number.isInteger(op.step) || op.step < 0 || op.step >= index) {
          throw new RangeError("splice must reference an earlier step")
        }
        if (op.path.length > defaultLimits.maxDepth) {
          throw new RangeError("pipeline path depth exceeds limit")
        }
        parseType(op.expect)
        w.byte(2)
        w.uint(op.step)
        w.uint(op.path.length)
        for (const segment of op.path) {
          switch (segment.kind) {
            case "field":
              if (segment.name.length === 0 || !segment.name.isWellFormed()) {
                throw new Error("invalid pipeline field name")
              }
              w.byte(1)
              w.string(segment.name)
              break
            case "index":
              if (
                !Number.isInteger(segment.index) ||
                segment.index < 0 ||
                segment.index > 0xffff_ffff
              )
                throw new RangeError("invalid pipeline list index")
              w.byte(2)
              w.uint(segment.index)
              break
            case "mapKey":
              w.byte(3)
              w.uint(segment.key.length)
              w.write(segment.key)
              break
            default:
              throw new Error("unknown pipeline path segment")
          }
        }
        w.string(op.expect)
        break
      case "beginLength":
        if (++depth > defaultLimits.maxDepth) {
          throw new RangeError("pipeline length nesting exceeds limit")
        }
        w.byte(3)
        break
      case "endLength":
        if (--depth < 0) throw new Error("unmatched pipeline end-length")
        w.byte(4)
        break
      default:
        throw new Error("unknown pipeline operation")
    }
  }
  if (depth) throw new Error("unclosed pipeline length")
}

export function decodePipeline(
  payload: Uint8Array,
  limits: Readonly<ResolvedLimits>,
): (PipelineStep & { dependencies: readonly number[] })[] {
  if (payload.length > limits.maxFrameSize) {
    throw new RangeError("pipeline payload exceeds frame limit")
  }
  const r = new Reader(payload, limits)
  const count = r.size(limits.maxPipelineSteps)
  if (!count) throw new Error("pipeline has no steps")
  const steps: ReturnType<typeof decodePipeline> = []
  const ids = new Set<bigint>()
  let remainingOps = limits.maxPipelineOps
  for (let i = 0; i < count; i++) {
    const id = r.uint()
    if (!id || ids.has(id)) throw new Error("invalid pipeline step ID")
    ids.add(id)
    const methodID = r.id()
    const flags = r.byte()
    if (flags & ~1) throw new Error("unknown pipeline step flags")
    const opCount = r.size(Math.min(remainingOps, r.remaining))
    remainingOps -= opCount
    const ops: PipelineOp[] = []
    const deps = new Set<number>()
    let depth = 0
    for (let j = 0; j < opCount; j++) {
      switch (r.byte()) {
        case 1:
          ops.push({ kind: "literal", bytes: r.read(r.uint32()) })
          break
        case 2: {
          const op = readSplice(r, i)
          deps.add(op.step)
          ops.push(op)
          break
        }
        case 3:
          if (++depth > defaultLimits.maxDepth) {
            throw new RangeError("pipeline length nesting exceeds limit")
          }
          ops.push({ kind: "beginLength" })
          break
        case 4:
          if (--depth < 0) throw new Error("unmatched pipeline end-length")
          ops.push({ kind: "endLength" })
          break
        default:
          throw new Error("unknown pipeline operation")
      }
    }
    if (depth) throw new Error("unclosed pipeline length")
    steps.push({
      id,
      methodID,
      suppressResponse: Boolean(flags),
      ops,
      dependencies: [...deps],
    })
  }
  if (r.remaining) throw new Error("trailing bytes in pipeline")
  return steps
}

function readSplice(
  r: Reader,
  index: number,
): Extract<PipelineOp, { kind: "splice" }> {
  if (!index) throw new RangeError("splice must reference an earlier step")
  const step = r.size(index - 1)
  const count = r.size(defaultLimits.maxDepth)
  const path: PathSegment[] = []
  for (let i = 0; i < count; i++) {
    switch (r.byte()) {
      case 1: {
        const name = r.string()
        if (!name) throw new Error("empty pipeline field name")
        path.push({ kind: "field", name })
        break
      }
      case 2:
        path.push({ kind: "index", index: r.uint32() })
        break
      case 3:
        path.push({ kind: "mapKey", key: r.read(r.uint32()) })
        break
      default:
        throw new Error("unknown pipeline path segment")
    }
  }
  const expect = r.string()
  parseType(expect)
  return { kind: "splice", step, path, expect }
}

export function assemblePipelineRequest(
  ops: readonly PipelineOp[],
  response: (step: number) => { codec: Codec; value: unknown } | undefined,
  newtypes: Readonly<Record<string, string>>,
  limits: Readonly<Limits>,
): Uint8Array {
  const w = new Writer(limits)
  const lengths: number[] = []
  for (const op of ops) {
    switch (op.kind) {
      case "literal":
        w.write(op.bytes)
        break
      case "beginLength":
        lengths.push(w.begin())
        break
      case "endLength": {
        const start = lengths.pop()
        if (start === undefined) {
          throw new Error("unmatched pipeline end-length")
        }
        w.end(start)
        break
      }
      case "splice": {
        const src = response(op.step)
        if (!src) throw new Error("missing pipeline source response")
        let { codec, value } = src
        for (const segment of op.path) {
          if (codec.meta?.kind === "optional") {
            if (value == null) throw new Error("pipeline value is nil")
            codec = codec.meta.inner
          }
          const meta = codec.meta
          if (segment.kind === "field") {
            let fields: readonly { name: string; codec: Codec }[] | undefined
            if (meta?.kind === "record") {
              fields = meta.fields
            } else if (meta?.kind === "sum") {
              if (value instanceof UnknownSum) {
                throw new Error(`unknown ${meta.name} constructor`)
              }
              const tag = (value as { type: string }).type
              fields = meta.constructors.find((c) => c.name === tag)?.fields
            }
            const field = fields?.find((f) => f.name === segment.name)
            if (!field) {
              throw new Error(
                `${showType(codecType(codec))} has no field ${segment.name}`,
              )
            }
            const obj = value as Record<string, unknown>
            value = Object.hasOwn(obj, field.name) ? obj[field.name] : undefined
            codec = field.codec
          } else if (segment.kind === "index") {
            if (meta?.kind !== "list") {
              throw new Error(
                `cannot index ${showType(codecType(codec))} as a list`,
              )
            }
            const arr = value as unknown[]
            if (segment.index >= arr.length) {
              throw new RangeError("pipeline list index out of range")
            }
            value = arr[segment.index]
            codec = meta.element
          } else {
            if (meta?.kind !== "map") {
              throw new Error(
                `cannot index ${showType(codecType(codec))} as a map`,
              )
            }
            const key = String(decode(meta.key, segment.key, limits))
            const obj = value as Record<string, unknown>
            if (!Object.hasOwn(obj, key)) {
              throw new Error("pipeline map key not found")
            }
            value = obj[key]
            codec = meta.value
          }
        }

        const actual = codecType(codec)
        const expect = parseType(op.expect)
        if (!compatible(newtypes, actual, expect)) {
          throw new Error(`expected ${op.expect}, got ${showType(actual)}`)
        }
        if (actual.optional && !expect.optional) {
          if (value == null) throw new Error("pipeline value is nil")
          ;(codec.meta as { inner: Codec }).inner.encode(w, value, 0)
        } else if (!actual.optional && expect.optional) {
          w.byte(1)
          codec.encode(w, value, 0)
        } else {
          codec.encode(w, value, 0)
        }
        break
      }
    }
  }
  if (lengths.length) throw new Error("unclosed pipeline length")
  return w.finish()
}

interface TypeExpr {
  name: string
  args: readonly TypeExpr[]
  optional: boolean
}

const primitives: ReadonlySet<string> = new Set([
  "bool",
  "bytes",
  "f64",
  "i32",
  "i64",
  "string",
  "time",
  "u32",
  "u64",
  "void",
])

function codecType(codec: Codec): TypeExpr {
  const meta = codec.meta
  if (!meta) throw new Error("pipeline splice requires typed codec metadata")
  switch (meta.kind) {
    case "primitive":
    case "newtype":
      return { name: meta.name, args: [], optional: false }
    case "optional":
      return { ...codecType(meta.inner), optional: true }
    case "list":
      return { name: "list", args: [codecType(meta.element)], optional: false }
    case "map":
      return {
        name: "map",
        args: [codecType(meta.key), codecType(meta.value)],
        optional: false,
      }
    case "record":
    case "sum":
      return {
        name: meta.name,
        args: (meta.typeArgs ?? []).map(codecType),
        optional: false,
      }
  }
}

function parseType(source: string, maxNodes = 256): TypeExpr {
  const word = /[A-Za-z0-9_]+/y
  let offset = 0
  let nodes = 0
  const parse = (depth: number): TypeExpr => {
    if (depth > defaultLimits.maxDepth) {
      throw new RangeError("pipeline type nesting exceeds limit")
    }
    if (++nodes > maxNodes) throw new Error("incompatible pipeline type")
    word.lastIndex = offset
    const name = word.exec(source)?.[0]
    if (!name) throw new Error("expected pipeline type name")
    offset = word.lastIndex
    const args: TypeExpr[] = []
    if (source[offset] === "<") {
      offset++
      while (true) {
        args.push(parse(depth + 1))
        if (source[offset] !== ",") break
        offset++
      }
      if (source[offset++] !== ">") throw new Error("expected pipeline type >")
    }
    const arity = name === "list" ? 1 : name === "map" ? 2 : 0
    if (
      (arity && args.length !== arity) ||
      (primitives.has(name) && args.length)
    )
      throw new Error("invalid pipeline type argument count")
    const optional = source[offset] === "?"
    if (optional) offset++
    return { name, args, optional }
  }
  const type = parse(0)
  if (offset !== source.length) {
    throw new Error("trailing text in pipeline type")
  }
  return type
}

function showType(type: TypeExpr): string {
  const args = type.args.length
    ? "<" + type.args.map(showType).join(",") + ">"
    : ""
  return type.name + args + (type.optional ? "?" : "")
}

function compatible(
  newtypes: Readonly<Record<string, string>>,
  a: TypeExpr,
  b: TypeExpr,
): boolean {
  if (a.name === b.name) {
    return (
      a.args.length === b.args.length &&
      a.args.every((arg, i) => {
        const expect = b.args[i]!
        return (
          arg.optional === expect.optional && compatible(newtypes, arg, expect)
        )
      })
    )
  }
  const named = primitives.has(a.name) ? b : a
  const primitive = named === a ? b : a
  if (named.args.length || !primitives.has(primitive.name)) return false
  return newtypes[named.name] === primitive.name
}
