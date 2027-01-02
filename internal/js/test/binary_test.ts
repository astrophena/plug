// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import test from "node:test"
import { concat, normalizeLimits, Reader, Writer } from "../src/binary.ts"

test("unsigned varints match the wire format through 64 bits", async (t) => {
  const cases = {
    zero: { value: 0n, wire: [0] },
    "one byte": { value: 127n, wire: [127] },
    "two bytes": { value: 128n, wire: [128, 1] },
    "u32 maximum": { value: 0xffff_ffffn, wire: [255, 255, 255, 255, 15] },
    "safe integer maximum": {
      value: BigInt(Number.MAX_SAFE_INTEGER),
      wire: [255, 255, 255, 255, 255, 255, 255, 15],
    },
    "u64 maximum": {
      value: 0xffff_ffff_ffff_ffffn,
      wire: [255, 255, 255, 255, 255, 255, 255, 255, 255, 1],
    },
  }

  for (const [name, tc] of Object.entries(cases)) {
    await t.test(name, () => {
      const wire = Uint8Array.from(tc.wire)
      const writer = new Writer()
      writer.uint(tc.value)
      assert.deepEqual(writer.finish(), wire)

      const reader = new Reader(wire)
      assert.equal(reader.uint(), tc.value)
      assert.equal(reader.remaining, 0)

      if (tc.value <= BigInt(Number.MAX_SAFE_INTEGER)) {
        const numberWriter = new Writer()
        numberWriter.uint(Number(tc.value))
        assert.deepEqual(numberWriter.finish(), wire)
        assert.equal(
          new Reader(wire).size(Number.MAX_SAFE_INTEGER),
          Number(tc.value),
        )
      }
    })
  }

  for (const value of [-1n, 0x1_0000_0000_0000_0000n]) {
    assert.throws(() => new Writer().uint(value), RangeError)
  }
  for (const size of [0, 1, 9]) {
    const reader = new Reader(new Uint8Array(size).fill(128))
    assert.throws(() => reader.uint(), {
      name: "RangeError",
      message: /truncated value/,
    })
  }
  for (const last of [2, 128, 255]) {
    const wire = new Uint8Array(10).fill(255)
    wire[9] = last
    assert.throws(() => new Reader(wire).uint(), {
      name: "RangeError",
      message: /varint overflow/,
    })
  }
})

test("bounded lengths reject oversized and malformed varints", () => {
  for (const wire of [
    [128, 1],
    [128, 128, 128, 128, 128, 128, 128, 16],
    [128, 128, 128, 128, 128, 128, 128, 128, 128, 2],
    [128],
  ])
    assert.throws(() => new Reader(Uint8Array.from(wire)).size(127), RangeError)
  const zero = Uint8Array.from([128, 128, 128, 128, 128, 128, 128, 128, 128, 0])
  assert.equal(new Reader(zero).size(), 0)
})

test("writer bounds apply to bytes, IDs, and blocks without losing prior data", () => {
  const writer = new Writer(normalizeLimits({ maxFrameSize: 8 }))
  writer.write(Uint8Array.of(1, 2, 3, 4, 5))
  assert.throws(() => writer.id(0xffff_ffff), {
    name: "RangeError",
    message: /frame too large/,
  })
  assert.throws(() => writer.write(new Uint8Array(4)), {
    name: "RangeError",
    message: /frame too large/,
  })
  writer.byte(6)
  writer.write(Uint8Array.of(7, 8))
  assert.throws(() => writer.byte(9), {
    name: "RangeError",
    message: /frame too large/,
  })
  assert.deepEqual(writer.finish(), Uint8Array.of(1, 2, 3, 4, 5, 6, 7, 8))
})

test("string fast path handles ASCII, non-ASCII, and invalid surrogates", () => {
  for (const value of [
    "",
    "short ascii",
    "exactly 24 ascii chars!!",
    "25 ascii chars exceeds!!x",
    "short λ",
    "ascii prefix then 🦊",
  ]) {
    const w = new Writer()
    w.string(value)
    const r = new Reader(w.finish())
    assert.equal(r.string(), value)
    assert.equal(r.remaining, 0)
  }
  const small = new Writer(normalizeLimits({ maxFrameSize: 6 }))
  assert.throws(() => small.string("abc\ud800"), TypeError)
})

test("finished values own their bytes and floats survive growth", () => {
  const input = Uint8Array.of(1, 2, 3)
  const owned = new Writer()
  owned.write(input)
  input.fill(0)
  const first = owned.finish()
  assert.deepEqual(first, Uint8Array.of(1, 2, 3))
  first.fill(0)
  owned.byte(4)
  assert.deepEqual(owned.finish(), Uint8Array.of(1, 2, 3, 4))

  const writer = new Writer()
  writer.float(-0)
  writer.write(new Uint8Array(128))
  writer.float(Infinity)
  const bytes = writer.finish()

  const reader = new Reader(bytes)
  assert.equal(reader.float(), -0)
  reader.read(128)
  assert.equal(reader.float(), Infinity)
  assert.equal(new Reader(bytes.subarray(136)).float(), Infinity)
  assert.throws(() => new Reader(bytes.subarray(136, 143)).float(), {
    name: "RangeError",
    message: /truncated value/,
  })
})

test("body lengths cross varint boundaries and respect nested frame limits", async (t) => {
  const cases = {
    empty: { size: 0, prefix: [0] },
    "one-byte length": { size: 127, prefix: [127] },
    "two-byte length": { size: 128, prefix: [128, 1] },
    "maximum two-byte length": { size: 16383, prefix: [255, 127] },
    "three-byte length": { size: 16384, prefix: [128, 128, 1] },
  }
  for (const [name, tc] of Object.entries(cases)) {
    await t.test(name, () => {
      const body = new Uint8Array(tc.size).fill(9)
      const writer = new Writer()
      writer.byte(77)
      const start = writer.begin()
      writer.write(body)
      writer.end(start)
      writer.byte(88)
      assert.deepEqual(
        writer.finish(),
        concat([
          Uint8Array.of(77),
          Uint8Array.from(tc.prefix),
          body,
          Uint8Array.of(88),
        ]),
      )
    })
  }

  const writer = new Writer(normalizeLimits({ maxFrameSize: 132 }))
  const outer = writer.begin()
  const inner = writer.begin()
  writer.write(new Uint8Array(128))
  writer.end(inner)
  writer.end(outer)
  const reader = new Reader(writer.finish())
  assert.equal(reader.size(), 130)
  assert.equal(reader.size(), 128)
  assert.equal(reader.remaining, 128)

  const small = new Writer(normalizeLimits({ maxFrameSize: 129 }))
  const start = small.begin()
  small.write(new Uint8Array(128))
  assert.throws(() => small.end(start), {
    name: "RangeError",
    message: /frame too large/,
  })
  for (const marker of [0, -1, 0.5, 130, NaN]) {
    assert.throws(() => small.end(marker), {
      name: "RangeError",
      message: /invalid body marker/,
    })
  }
})
