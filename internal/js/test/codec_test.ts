// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import { readFile } from "node:fs/promises"
import test from "node:test"
import * as c from "@astrophena/plug/runtime"
import { JSONNumber, parseJSON } from "../src/json.ts"
import { service } from "./fixture/service.ts"
import { fromHex, item } from "./helpers.ts"

const vectors = JSON.parse(
  await readFile(new URL("./fixture/vectors.json", import.meta.url), "utf8"),
)

test("Go-produced reference records and scalar codecs match byte for byte", () => {
  for (const name of ["item", "numbers"]) {
    const method = service.methods.find(
      (m) => m.name === `interop.${name === "item" ? "echo" : "numbers"}`,
    )!
    const bytes = fromHex(vectors[name + "_wire"])
    assert.deepEqual(c.decode(method.response, bytes), vectors[name])
    assert.deepEqual(c.encode(method.response, vectors[name]), bytes)
  }
})

test("base64 preserves Go rules and chunked values", () => {
  for (const [source, bytes, canonical] of [
    ["", [], ""],
    ["Zg==", [102], "Zg=="],
    ["Zm8=", [102, 111], "Zm8="],
    ["Zm9v", [102, 111, 111], "Zm9v"],
    ["\rZ\ng=\r=\n", [102], "Zg=="],
    ["Zh==", [102], "Zg=="],
  ] as const) {
    assert.deepEqual(c.unbase64(source), Uint8Array.from(bytes))
    assert.equal(c.base64(c.unbase64(source)), canonical)
  }
  for (const source of [
    "A",
    "Zg",
    "Zg=",
    "Zg===",
    "Z=g=",
    "Zg==AAAA",
    "Zg== ",
    "Zg==\t",
    "Zg==    ",
    "Z g = = ",
    "====",
    "A===",
    "éAAA",
    "Zm_v",
    "Zm-v",
  ]) {
    assert.throws(() => c.unbase64(source), {
      name: "TypeError",
      message: /invalid base64/,
    })
  }
  for (const size of [0, 1, 2, 3, 12288, 16385]) {
    const backing = Uint8Array.from({ length: size + 2 }, (_, i) => i * 73 + 19)
    const value = backing.subarray(1, size + 1)
    const expected = btoa(
      Array.from(value, (b) => String.fromCharCode(b)).join(""),
    )
    assert.equal(c.base64(value), expected, `encode ${size} bytes`)
    assert.deepEqual(c.unbase64(expected), value, `decode ${size} bytes`)
    assert.equal(c.decode(c.bytes, c.encode(c.bytes, expected)), expected)
  }
})

test("optional trailing fields may be omitted without dropping earlier values", () => {
  const body = c.fields([
    { name: "first", codec: c.optional(c.string) },
    { name: "second", codec: c.optional(c.bool) },
  ])
  assert.deepEqual([...c.encode(body, { second: false })], [0, 1, 0])
  assert.deepEqual(c.decode(body, new Uint8Array()), {})
})

test("primitive boundaries and malformed payloads", () => {
  const cases = new Map<string, [c.Codec, unknown]>([
    ["i32 min", [c.i32, -2147483648]],
    ["i32 max", [c.i32, 2147483647]],
    ["u32 max", [c.u32, 4294967295]],
    ["i64 min safe", [c.i64, -Number.MAX_SAFE_INTEGER]],
    ["u64 max safe", [c.u64, Number.MAX_SAFE_INTEGER]],
    ["i64 min", [c.i64, -(1n << 63n)]],
    ["i64 max", [c.i64, (1n << 63n) - 1n]],
    ["u64 max", [c.u64, (1n << 64n) - 1n]],
    ["negative", [c.i64, -1]],
    ["empty bytes", [c.bytes, ""]],
    ["unicode", [c.string, "🦊λ"]],
    ["leading BOM", [c.string, "\ufeffpreserved"]],
  ])
  for (const [name, [codec, value]] of cases) {
    assert.deepEqual(c.decode(codec, c.encode(codec, value)), value, name)
  }
  for (const [codec, value] of [
    [c.i32, 2147483648],
    [c.u32, -1],
    [c.i64, 9007199254740992],
    [c.i64, 1n << 63n],
    [c.u64, -1n],
    [c.u64, 1n << 64n],
    [c.bool, 2],
    [c.string, "\ud800"],
    [c.bytes, "a"],
  ] as const)
    assert.throws(() => c.encode<unknown>(codec, value))
  for (const [codec, bytes] of [
    [c.bool, [2]],
    [c.string, [1, 255]],
    [c.u64, Array(10).fill(255)],
    [c.u64, [128]],
    [c.i32, [128, 128, 128, 128, 16]],
    [c.u32, [128, 128, 128, 128, 16]],
    [c.string, [3, 65]],
    [c.voidCodec, [0]],
  ] as const)
    assert.throws(() => c.decode<unknown>(codec, Uint8Array.from(bytes)))
  const overlong = Uint8Array.of(129, 128, 128, 128, 128, 128, 128, 128, 128, 0)
  assert.equal(c.decode(c.u32, overlong), 1)
})

test("JSON tokens reject duplicates, collection limits, and precision loss", () => {
  assert.throws(() => parseJSON("[1,2,3]", 64, 2))
  assert.throws(() => parseJSON('{"a":1,"b":2,"c":3}', 64, 2))
  for (const value of [
    '{"a":1,"a":2}',
    '{"a":1,"\\u0061":2}',
    '{"a":{"x":1,"x":2}}',
    "[1,]",
    '"line\nbreak"',
    '"\ud800"',
    '{"a":1} false',
    "01",
  ])
    assert.throws(() => parseJSON(value))
  const escaped = 'a"b\\c\td'
  assert.equal(parseJSON(JSON.stringify(escaped)), escaped)
  for (const value of [
    "9007199254740991.1",
    "1e1000",
    "1.5",
    "18446744073709551616",
  ])
    assert.throws(() => c.u64.json(parseJSON(value), c.normalizeLimits(), 0))
  for (const [value, expected] of [
    ["1e3", 1000],
    ["1.00", 1],
    ["9007199254740991", Number.MAX_SAFE_INTEGER],
    ["18446744073709551615", 18446744073709551615n],
    ["900719925474099.3e1", 9007199254740993n],
    ["0e99999", 0],
  ] as const)
    assert.equal(c.u64.json(parseJSON(value), c.normalizeLimits(), 0), expected)
  assert.deepEqual(parseJSON("12"), new JSONNumber("12"))
  const codec = service.methods.find((m) => m.name === "interop.echo")!.request
  assert.throws(() =>
    codec.json({ item: { ...item, extra: true } }, c.normalizeLimits(), 0),
  )
  assert.throws(() =>
    codec.json(
      { item: { ...item, choice: { type: "future" } } },
      c.normalizeLimits(),
      0,
    ),
  )
})

test("unknown binary sums survive forwarding and limits bound nesting and lists", () => {
  const codec = c.sum("Choice", [{ id: 10, name: "known", fields: [] }])
  const value = new c.UnknownSum(123, Uint8Array.of(7, 8, 9))
  assert.deepEqual(c.decode(codec, c.encode(codec, value)), value)
  assert.throws(() =>
    c.encode(c.list(c.u32), [1, 2], c.normalizeLimits({ maxListElements: 1 })),
  )
  assert.throws(() =>
    c.decode(
      c.list(c.u32),
      Uint8Array.of(2),
      c.normalizeLimits({ maxListElements: 1 }),
    ),
  )
  const nested = c.list(c.list(c.list(c.u32)))
  assert.throws(() =>
    c.encode(nested, [[[1]]], c.normalizeLimits({ maxDepth: 1 })),
  )
  assert.throws(() =>
    c.decode(
      nested,
      Uint8Array.of(1, 1, 1, 1),
      c.normalizeLimits({ maxDepth: 1 }),
    ),
  )
  assert.deepEqual(
    c.decode(
      c.record("Box", [{ name: "value", codec: c.u32 }]),
      Uint8Array.of(2, 1, 99),
    ),
    { value: 1 },
  )
})

test("prototype-named fields and inherited setters are isolated from decoded objects", () => {
  const protoCodec = c.fields([
    { name: "__proto__", codec: c.optional(c.string) },
  ])
  assert.deepEqual(c.decode(protoCodec, c.encode(protoCodec, {})), {})
  const value = protoCodec.json(
    parseJSON('{"__proto__":"value"}'),
    c.normalizeLimits(),
    0,
  )
  assert.equal(Object.getPrototypeOf(value), Object.prototype)
  assert.deepEqual(c.decode(protoCodec, c.encode(protoCodec, value)), value)

  const key = "plugTestField"
  const setterCodec = c.fields([{ name: key, codec: c.u32 }])
  const expected = { [key]: 1 }
  Object.defineProperty(Object.prototype, key, {
    configurable: true,
    set() {
      throw new Error("unexpected inherited setter call")
    },
  })
  try {
    assert.deepEqual(c.decode(setterCodec, Uint8Array.of(1)), expected)
    assert.deepEqual(
      setterCodec.json(expected, c.normalizeLimits(), 0),
      expected,
    )
  } finally {
    Reflect.deleteProperty(Object.prototype, key)
  }
})

test("time and map codecs validate wire limits and JSON keys", () => {
  const extreme = { seconds: -(1n << 63n), nanos: 999999999 }
  assert.deepEqual(c.decode(c.time, c.encode(c.time, extreme)), extreme)
  const codec = c.map(c.i64, c.time)
  const limits = c.normalizeLimits()
  assert.throws(() => c.decode(codec, Uint8Array.of(2, 3, 1, 42, 3, 1, 42)))
  assert.throws(() =>
    c.decode(c.time, Uint8Array.of(1, 0x80, 0x94, 0xeb, 0xdc, 3)),
  )
  for (const invalid of [
    null,
    { "01": "2000-01-01T00:00:00Z" },
    { "-0": "2000-01-01T00:00:00Z" },
  ])
    assert.throws(() => codec.json(invalid, limits, 0))
})
