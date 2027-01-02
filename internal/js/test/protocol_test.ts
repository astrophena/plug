// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import { readFile } from "node:fs/promises"
import test from "node:test"
import { unbase64, zstd } from "@astrophena/plug/runtime"
import {
  concat,
  defaultLimits,
  normalizeLimits,
  Reader,
  Writer,
} from "../src/binary.ts"
import {
  ByteBuffer,
  type Compression,
  type Frame,
  frameBytes,
  readFrame,
} from "../src/protocol.ts"

const vectors = JSON.parse(
  await readFile(new URL("./fixture/vectors.json", import.meta.url), "utf8"),
)

test("frames match Go Plug's wire format", async (t) => {
  const cases: Record<string, { frame: Frame; wire: number[] }> = {
    request: {
      frame: { kind: 1, id: 1n, code: 0xd28f_c86c, payload: new Uint8Array() },
      wire: [6, 1, 1, 0x6c, 0xc8, 0x8f, 0xd2],
    },
    response: {
      frame: { kind: 2, id: 128n, code: 0, payload: Uint8Array.of(9) },
      wire: [4, 2, 128, 1, 9],
    },
    "application error": {
      frame: { kind: 3, id: 1n, code: 0x1234_5678, payload: Uint8Array.of(9) },
      wire: [7, 3, 1, 0x78, 0x56, 0x34, 0x12, 9],
    },
    "protocol error": {
      frame: { kind: 4, id: 1n, code: 1, payload: Uint8Array.of(65) },
      wire: [4, 4, 1, 1, 65],
    },
    cancel: {
      frame: { kind: 5, id: 1n, code: 0, payload: new Uint8Array() },
      wire: [2, 5, 1],
    },
  }

  for (const [name, tc] of Object.entries(cases)) {
    await t.test(name, () => {
      const wire = Uint8Array.from(tc.wire)
      assert.deepEqual(frameBytes(tc.frame, defaultLimits), wire)
      assert.deepEqual(readFrame(wire.subarray(1), defaultLimits), tc.frame)
    })
  }
})

test("frame limits exclude the length prefix and include the full request ID", () => {
  const limits = normalizeLimits({ maxFrameSize: 16 })
  const frame: Frame = {
    kind: 1,
    id: 0xffff_ffff_ffff_ffffn,
    code: 1,
    payload: Uint8Array.of(9),
  }
  const wire = frameBytes(frame, limits)
  assert.equal(wire.length, 17)
  assert.deepEqual(readFrame(wire.subarray(1), limits), frame)
  assert.throws(
    () => frameBytes({ ...frame, payload: Uint8Array.of(9, 9) }, limits),
    { name: "RangeError", message: /frame too large/ },
  )
})

test("compression bounds both the decoded and transmitted frame", () => {
  const limits = normalizeLimits({ maxFrameSize: 16 })
  const payload = new Uint8Array(10).fill(9)
  const frame: Frame = { kind: 1, id: 1n, code: 1, payload }
  let compressions = 0
  const compression: Compression = {
    compress() {
      compressions++
      return Uint8Array.of(9)
    },
    decompress(_packed, max) {
      assert.equal(max, payload.length)
      return payload
    },
  }
  const wire = frameBytes(frame, limits, compression)
  assert.equal(wire[1], 129)
  assert.deepEqual(readFrame(wire.subarray(1), limits, compression), frame)
  assert.equal(compressions, 1)

  assert.throws(
    () =>
      frameBytes(
        { ...frame, payload: new Uint8Array(11) },
        limits,
        compression,
      ),
    { name: "RangeError", message: /frame too large/ },
  )
  assert.equal(compressions, 1)
  assert.throws(
    () =>
      frameBytes(frame, limits, {
        ...compression,
        compress: () => new Uint8Array(11),
      }),
    { name: "RangeError", message: /frame too large/ },
  )
  assert.throws(() => readFrame(wire.subarray(1), limits))
})

test("frame buffering handles boundary splits, input reuse, compaction, and growth", () => {
  const frame: Frame = {
    kind: 2,
    id: 128n,
    code: 0,
    payload: new Uint8Array(128).fill(9),
  }
  const wire = frameBytes(frame, defaultLimits)
  const tail = Uint8Array.of(7, 8, 9)
  for (const split of [0, 1, 2, 3, 4, 10, wire.length - 1]) {
    const buf = new ByteBuffer(defaultLimits)
    buf.push(wire.subarray(0, split))
    assert.equal(buf.frame(), undefined, `split at ${split}`)
    assert.deepEqual(buf.snapshot(), wire.subarray(0, split))
    buf.push(concat([wire.subarray(split), wire, tail]))
    assert.deepEqual(readFrame(buf.frame()!, defaultLimits), frame)
    assert.deepEqual(readFrame(buf.frame()!, defaultLimits), frame)
    assert.deepEqual(buf.take(buf.length), tail)
    assert.equal(buf.length, 0)
  }

  const buf = new ByteBuffer(defaultLimits)
  const small = Uint8Array.of(2, 2, 1)
  const input = concat([small, small])
  const first = buf.frame(input)!
  input.fill(0)
  buf.snapshot().fill(0)
  buf.push(new Uint8Array(125))
  assert.deepEqual(first, Uint8Array.of(2, 1))
  assert.deepEqual(buf.frame(), Uint8Array.of(2, 1))
  buf.push(new Uint8Array(256))
  assert.deepEqual(first, Uint8Array.of(2, 1))
})

test("frame output owns payload bytes across prefix and ID boundaries", () => {
  for (const [size, id] of [
    [0, 1n],
    [127, 127n],
    [128, 128n],
    [16384, 0xffff_ffff_ffff_ffffn],
  ] as const) {
    const payload = new Uint8Array(size).fill(9)
    const frame: Frame = { kind: 1, id, code: 42, payload }
    const wire = frameBytes(frame, defaultLimits)
    payload.fill(0)
    const reader = new Reader(wire)
    assert.equal(reader.size(), reader.remaining)
    assert.deepEqual(readFrame(reader.read(reader.remaining), defaultLimits), {
      ...frame,
      payload: new Uint8Array(size).fill(9),
    })
  }
  for (const id of [-1n, 0x1_0000_0000_0000_0000n]) {
    assert.throws(
      () =>
        frameBytes(
          { kind: 2, id, code: 0, payload: new Uint8Array() },
          defaultLimits,
        ),
      RangeError,
    )
  }
})

test("frame lengths reject overflow and retain incomplete prefixes", () => {
  const buf = new ByteBuffer(defaultLimits)
  buf.push(Uint8Array.of(128))
  assert.equal(buf.frame(), undefined)
  assert.deepEqual(buf.snapshot(), Uint8Array.of(128))
  buf.push(Uint8Array.of(128, 128, 128, 1))
  assert.throws(() => buf.frame(), {
    name: "RangeError",
    message: /frame too large/,
  })
  buf.clear()
  buf.push(Uint8Array.from([128, 128, 128, 128, 128, 128, 128, 128, 128, 2]))
  assert.throws(() => buf.frame(), /frame length overflow/)
})

test("Zstandard compresses 1 KiB–1 MiB payloads, bounds windows, and verifies Go vectors", () => {
  assert.equal(zstd.compress(new Uint8Array(1023)), undefined)
  assert.equal(zstd.compress(new Uint8Array((1 << 20) + 1)), undefined)
  for (const size of [1024, 1 << 20]) {
    const payload = new Uint8Array(size)
    assert.deepEqual(zstd.decompress(zstd.compress(payload)!, size), payload)
  }

  const pack = (size: number, frame: Uint8Array) => {
    const prefix = new Writer()
    prefix.uint(size)
    return concat([prefix.finish(), frame])
  }
  // A 1 KiB window and one final RLE block of 1,024 bytes.
  const frame = Uint8Array.of(0x28, 0xb5, 0x2f, 0xfd, 0, 0, 3, 0x20, 0, 42)
  assert.deepEqual(
    zstd.decompress(pack(1024, frame), 1024),
    new Uint8Array(1024).fill(42),
  )
  assert.throws(() => zstd.decompress(pack(1023, frame), 1024))
  assert.throws(() => zstd.decompress(pack(1025, frame), 1025))
  assert.throws(() => zstd.decompress(pack(1024, frame.subarray(0, -1)), 1024))
  frame[5] = 0x58 // 2 MiB window
  assert.throws(() => zstd.decompress(pack(1024, frame), 1024))

  // Go's multi-block compressed vector.
  const packed = pack(
    vectors.compressed_large_size,
    unbase64(vectors.compressed_large),
  )
  const decoded = zstd.decompress(packed, vectors.compressed_large_size)
  assert.equal(decoded.length, 2_100_000)
  for (let i = 0; i < decoded.length; i++) {
    if (decoded[i] !== [97, 98, 99][i % 3]) throw new Error(`mismatch at ${i}`)
  }
  const corrupt = packed.slice()
  corrupt[corrupt.length - 1]! ^= 1
  assert.throws(() => zstd.decompress(corrupt, vectors.compressed_large_size))
})
