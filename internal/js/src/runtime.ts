// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

/** Shared codecs, errors, limits, transport types, and Zstandard support. */
export {
  defaultLimits,
  type Limits,
  normalizeLimits,
  Reader,
  type ResolvedLimits,
  Writer,
} from "./binary.ts"
export {
  base64,
  bool,
  bytes,
  type Codec,
  type CodecMeta,
  decode,
  encode,
  type Field,
  f64,
  fields,
  type Integer64,
  i32,
  i64,
  list,
  type MapValue,
  map,
  newtype,
  optional,
  record,
  type SumConstructor,
  string,
  sum,
  type Timestamp,
  time,
  UnknownSum,
  u32,
  u64,
  unbase64,
  voidCodec,
} from "./codec.ts"
export type { PathSegment, PipelineOp } from "./pipeline.ts"
export {
  ApplicationError,
  type Compression,
  ErrorCode,
  type ErrorSpec,
  type HTTPBinding,
  type InputField,
  type Method,
  RemoteError,
  type Service,
  UnknownApplicationError,
} from "./protocol.ts"
export { type ByteSink, type Connection, RawStream } from "./raw.ts"
export { zstd } from "./zstd.ts"
