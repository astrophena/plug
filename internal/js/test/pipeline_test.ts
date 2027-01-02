// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import test from "node:test"
import { Client as RawClient } from "@astrophena/plug/client"
import * as c from "@astrophena/plug/runtime"
import { defaultLimits, ErrorCode, RemoteError } from "@astrophena/plug/runtime"
import { Server } from "@astrophena/plug/server"
import { utf8 } from "../src/binary.ts"
import {
  assemblePipelineRequest,
  decodePipeline,
  encodePipeline,
  type PipelineOp,
  type PipelineStep,
} from "../src/pipeline.ts"
import { ByteBuffer, frameBytes, readFrame } from "../src/protocol.ts"
import { RawConnection } from "../src/raw.ts"
import { Client, NotFound, service } from "./fixture/service.ts"
import { fromHex, item, native } from "./helpers.ts"

test("pipelines splice suppressed responses and preserve step-local failures", async () => {
  const peer = await native({}, {}, { pipelines: true }, {}, 1)
  const client = new Client(peer.client)
  try {
    assert.equal(peer.client.supportsPipelines(), true)
    const p = client.pipeline()
    const first = p.call("echo", { item }, { suppressResponse: true })
    const next = p.callOps("get", [
      {
        kind: "splice",
        step: first.step,
        path: [{ kind: "field", name: "id" }],
        expect: "ItemID",
      },
    ])
    const failed = p.call("get", { id: 999 })
    const dependent = p.callOps("echo", [
      { kind: "splice", step: failed.step, path: [], expect: "Item" },
    ])
    const badSplice = p.callOps("echo", [
      { kind: "splice", step: first.step, path: [], expect: "string" },
    ])
    assert.throws(() => next.value(), /has not completed/)
    await p.run()
    assert.equal(first.value(), undefined)
    assert.deepEqual(next.value(), item)
    assert.throws(() => failed.value(), NotFound)
    assert.throws(
      () => dependent.value(),
      (err: unknown) =>
        err instanceof RemoteError && err.code === ErrorCode.DependencyFailed,
    )
    assert.throws(
      () => badSplice.value(),
      (err: unknown) =>
        err instanceof RemoteError && err.code === ErrorCode.Pipeline,
    )
    await assert.rejects(() => p.run(), /has already run/)
    await client.ping()
  } finally {
    await peer.close()
  }
})

test("pipeline requires negotiated support and cancellation leaves connection usable", async () => {
  const plain = await native()
  try {
    const p = new Client(plain.client).pipeline()
    p.call("ping", {})
    await assert.rejects(() => p.run(), /pipelines were not negotiated/)
  } finally {
    await plain.close()
  }

  const started = Promise.withResolvers<void>()
  const canceled = Promise.withResolvers<void>()
  let echoCalls = 0
  const peer = await native(
    {
      echo: (_ctx, req) => {
        echoCalls++
        return req.item
      },
      wait: (ctx) => {
        started.resolve()
        return new Promise((_resolve, reject) => {
          ctx.signal.addEventListener(
            "abort",
            () => {
              canceled.resolve()
              reject(ctx.signal.reason)
            },
            { once: true },
          )
        })
      },
    },
    { limits: { maxConcurrentCalls: 1 } },
    { pipelines: true },
  )
  const client = new Client(peer.client)
  const abort = new AbortController()
  try {
    const p = client.pipeline()
    p.call("wait", { token: "wait" })
    p.call("echo", { item })
    const rejection = assert.rejects(
      () => p.run({ signal: abort.signal }),
      DOMException,
    )
    await started.promise
    abort.abort()
    await rejection
    await canceled.promise

    const next = client.pipeline()
    const echo = next.call("echo", { item })
    next.call("ping", {})
    await next.run()
    assert.deepEqual(echo.value(), item)
    assert.equal(echoCalls, 1)
  } finally {
    abort.abort()
    await peer.close()
  }
})

test("pipeline rejection on pipeline ID delivers the server RemoteError", async () => {
  let hello = true
  const buf = new ByteBuffer(defaultLimits)
  const conn = new RawConnection(
    {
      send(bytes) {
        if (hello) {
          hello = false
          conn.push(Uint8Array.of(0))
          return
        }
        const body = buf.frame(bytes)
        if (!body) return
        const frame = readFrame(body, defaultLimits)
        assert.equal(frame.kind, 6)
        conn.push(
          frameBytes(
            {
              kind: 4,
              id: frame.id,
              code: ErrorCode.BadRequest,
              payload: utf8.encode("rejected pipeline"),
            },
            defaultLimits,
          ),
        )
        conn.close()
      },
      close() {},
    },
    defaultLimits.maxQueuedBytes,
  )
  const raw = await RawClient.connect(service, conn, { pipelines: true })
  try {
    const p = new Client(raw).pipeline()
    p.call("ping", {})
    await assert.rejects(
      () => p.run(),
      (err: unknown) =>
        err instanceof RemoteError &&
        err.code === ErrorCode.BadRequest &&
        err.message === "rejected pipeline",
    )
  } finally {
    await raw.close()
  }
})

test("pipeline retention limits fail the splice and preserve the source result", async () => {
  const peer = await native(
    {},
    {
      limits: { maxPipelineRetainedBytes: 1 },
    },
    { pipelines: true },
  )
  try {
    const p = new Client(peer.client).pipeline()
    const first = p.call("echo", { item })
    const next = p.callOps("echo", [
      { kind: "splice", step: first.step, path: [], expect: "Item" },
    ])
    await p.run()
    assert.deepEqual(first.value(), item)
    assert.throws(
      () => next.value(),
      (err: unknown) =>
        err instanceof RemoteError && err.code === ErrorCode.Pipeline,
    )
  } finally {
    await peer.close()
  }
})

test("pipeline payload uses the reference wire layout", () => {
  const steps: [PipelineStep, PipelineStep] = [
    {
      id: 2n,
      methodID: 0x44332211,
      suppressResponse: true,
      ops: [{ kind: "literal", bytes: Uint8Array.of(0xff) }],
    },
    {
      id: 3n,
      methodID: 0x88776655,
      suppressResponse: false,
      ops: [
        { kind: "beginLength" },
        {
          kind: "splice",
          step: 0,
          path: [{ kind: "index", index: 128 }],
          expect: "i64?",
        },
        { kind: "endLength" },
      ],
    },
  ]
  const expected = fromHex(
    "02" +
      "02112233440101" +
      "0101ff" +
      "03556677880003" +
      "03" +
      "020001028001046936343f" +
      "04",
  )
  assert.deepEqual(encodePipeline(steps, defaultLimits), expected)
  assert.deepEqual(decodePipeline(expected, defaultLimits), [
    { ...steps[0], dependencies: [] },
    { ...steps[1], dependencies: [0] },
  ])
  assert.throws(
    () => decodePipeline(expected, { ...defaultLimits, maxPipelineOps: 3 }),
    RangeError,
  )
  assert.throws(
    () => decodePipeline(expected.subarray(0, -1), defaultLimits),
    Error,
  )
  const forwardReference = expected.slice()
  forwardReference[20] = 1
  assert.throws(
    () => decodePipeline(forwardReference, defaultLimits),
    RangeError,
  )
})

test("pipeline paths extract values via codec metadata for sums, lists, and generic maps", () => {
  const echo = service.methods.find((m) => m.name === "interop.echo")!
  const newtypes = service.newtypes ?? {}
  const ops: PipelineOp[] = [
    { kind: "beginLength" },
    {
      kind: "splice",
      step: 0,
      path: [
        { kind: "field", name: "choice" },
        {
          kind: "field",
          name: "label",
        },
      ],
      expect: "string",
    },
    {
      kind: "splice",
      step: 0,
      path: [{ kind: "field", name: "id" }],
      expect: "i64?",
    },
    {
      kind: "splice",
      step: 0,
      path: [{ kind: "field", name: "note" }],
      expect: "string?",
    },
    { kind: "endLength" },
  ]
  assert.deepEqual(
    assemblePipelineRequest(
      ops,
      () => ({ codec: echo.response, value: item }),
      newtypes,
      defaultLimits,
    ),
    Uint8Array.of(6, 2, 0xce, 0xbb, 1, 84, 0),
  )
  assert.throws(
    () =>
      assemblePipelineRequest(
        ops,
        () => ({
          codec: echo.response,
          value: { ...item, choice: { type: "right" } },
        }),
        newtypes,
        defaultLimits,
      ),
    /has no field label/,
  )

  const boxCodec = <T>(t: c.Codec<T>) =>
    c.record("Box", [{ name: "value", codec: c.optional(t) }], [t])
  const mapCodec = c.map(c.string, boxCodec(c.i64))
  const mapValue = { a: {}, b: { value: 42 } }
  const extract = (key: string) =>
    assemblePipelineRequest(
      [
        {
          kind: "splice",
          step: 0,
          path: [
            { kind: "mapKey", key: c.encode(c.string, key) },
            { kind: "field", name: "value" },
          ],
          expect: "i64",
        },
      ],
      () => ({ codec: mapCodec, value: mapValue }),
      newtypes,
      defaultLimits,
    )

  assert.deepEqual(extract("b"), Uint8Array.of(84))
  assert.throws(() => extract("a"), /value is nil/)
  assert.throws(() => extract("missing"), /key not found/)
  assert.throws(
    () =>
      assemblePipelineRequest(
        [
          {
            kind: "splice",
            step: 0,
            path: [],
            expect: "map<string,Box<i64?>>",
          },
        ],
        () => ({ codec: mapCodec, value: mapValue }),
        newtypes,
        defaultLimits,
      ),
    /expected map<string,Box<i64\?>>, got map<string,Box<i64>>/,
  )
})

test("pipelines resolve snake_case methods via Method.operation", async () => {
  const snakeService: c.Service = {
    ...service,
    methods: [
      {
        ...service.methods.find((m) => m.name === "interop.ping")!,
        name: "interop.get_ping",
        operation: "getPing",
      },
    ],
  }
  let called = false
  const server = new Server(snakeService, {
    "interop.get_ping": () => {
      called = true
    },
  })
  const conn = new RawConnection(
    {
      send: (bytes) => {
        void session.feed(bytes)
      },
      close: (err) => session.close(err),
    },
    server.limits.maxQueuedBytes,
  )
  const session = server.session({
    send: (bytes) => conn.push(bytes),
    close: (err) => conn.close(err),
  })
  const client = await RawClient.connect(snakeService, conn, {
    pipelines: true,
  })
  try {
    const p = client.pipeline<{
      getPing: { request: Record<string, never>; response: void }
    }>()
    const step = p.call("getPing", {})
    await p.run()
    assert.equal(step.value(), undefined)
    assert.equal(called, true)
  } finally {
    await client.close()
    await server.shutdown()
  }
})
