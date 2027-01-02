// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import test from "node:test"
import {
  Client,
  type ClientOptions,
  HandshakeError,
  inspect,
} from "@astrophena/plug/client"
import {
  type Connection,
  ErrorCode,
  RemoteError,
  UnknownApplicationError,
  zstd,
} from "@astrophena/plug/runtime"
import { concat, hex, utf8, Writer } from "../src/binary.ts"
import { callHello, frameBytes } from "../src/protocol.ts"
import { RawConnection } from "../src/raw.ts"
import { NotFound, service, Client as TypedClient } from "./fixture/service.ts"
import { item, makeServer, native } from "./helpers.ts"

test("fragmented native handshakes, concurrent calls, and declared failures", async () => {
  const ready = Promise.withResolvers<void>()
  const release = Promise.withResolvers<string>()
  const h = await native(
    {
      wait: () => {
        ready.resolve()
        return release.promise
      },
    },
    {},
    {},
    {},
    1,
  )
  const client = new TypedClient(h.client)
  try {
    const slow = client.wait({ token: "slow" })
    await ready.promise
    assert.deepEqual(await client.echo({ item }), item)
    await client.ping()
    assert.equal(await client.maybe({ present: false }), null)
    await assert.rejects(
      () => client.get({ id: 999 }),
      (err: unknown) => err instanceof NotFound && err.details.id === 999,
    )
    release.resolve("done")
    assert.equal(await slow, "done")
    // Raw calls require a fresh connection.
    await assert.rejects(() =>
      h.client.call(service.methods.find((m) => m.raw)!),
    )
  } finally {
    release.resolve("")
    await h.close()
  }
})

test("canceled handlers retain capacity until they exit", async () => {
  const started = Promise.withResolvers<void>()
  const canceled = Promise.withResolvers<void>()
  const finish = Promise.withResolvers<string>()
  const h = await native(
    {
      wait: (ctx) => {
        started.resolve()
        ctx.signal.addEventListener("abort", () => canceled.resolve(), {
          once: true,
        })
        return finish.promise
      },
    },
    { limits: { maxConcurrentCalls: 1 } },
  )
  const client = new TypedClient(h.client)
  try {
    const abort = new AbortController()
    const waiting = client.wait({ token: "slow" }, { signal: abort.signal })
    const rejection = assert.rejects(() => waiting, DOMException)
    await started.promise
    abort.abort()
    await rejection
    await canceled.promise
    await assert.rejects(
      () => client.ping(),
      (err: unknown) =>
        err instanceof RemoteError && err.code === ErrorCode.Internal,
    )
    finish.resolve("ignored")
  } finally {
    finish.resolve("")
    await h.close()
  }
})

test("unknown method is recoverable and invalid framing closes a session", async () => {
  const server = makeServer()
  const session = server.session({ send() {}, close() {} })
  try {
    await session.feed(callHello(service))
    await session.feed(
      frameBytes(
        { kind: 1, id: 1n, code: 0, payload: new Uint8Array() },
        server.limits,
      ),
    )
    assert.equal(session.phase, "frames")
    await session.feed(Uint8Array.of(2, 2, 1))
    assert.equal(session.phase, "closed")
  } finally {
    await server.shutdown()
  }
})

test("negotiated compression round-trips compressible payloads", async () => {
  const h = await native({}, { compression: zstd }, { compression: zstd })
  try {
    const client = new TypedClient(h.client)
    const value = { ...item, labels: ["compressible".repeat(1000)] }
    assert.deepEqual(await client.echo({ item: value }), value)
  } finally {
    await h.close()
  }
})

test("fragmented descriptions drain before EOF and strict matching rejects additive generations", async () => {
  const server = makeServer()
  const connect = () => {
    const conn = new RawConnection(
      {
        send: (bytes) => {
          session.feed(bytes).catch((e) => session.close(e))
        },
        close: (err) => session.close(err),
      },
      server.limits.maxQueuedBytes,
    )
    const session = server.session({
      send: (bytes) => {
        for (const byte of bytes) conn.push(Uint8Array.of(byte))
      },
      close: (err) => conn.close(err),
    })
    return conn
  }
  try {
    assert.equal((await inspect(connect())).source, service.source)
    const future = { ...service, fingerprint: "0".repeat(64) }
    const loose = await Client.connect(future, connect())
    await loose.call(future.methods.find((m) => m.void)!)
    await loose.close()
    for (const [remote, strictSchema] of [
      [future, true],
      [{ ...service, family: "0".repeat(64) }, false],
    ] as const) {
      await assert.rejects(
        () => Client.connect(remote, connect(), { strictSchema }),
        (err: unknown) =>
          err instanceof HandshakeError && err.remote.source === service.source,
      )
    }
  } finally {
    await server.shutdown()
  }
})

test("unknown application constructors remain forwardable without closing the client", async () => {
  const future = new UnknownApplicationError(12345, Uint8Array.of(8, 9))
  const h = await native({
    get() {
      throw future
    },
  })
  try {
    const client = new TypedClient(h.client)
    await assert.rejects(
      () => client.get({ id: 1 }),
      (err: unknown) =>
        err instanceof UnknownApplicationError && err.constructorID === 12345,
    )
    await client.ping()
  } finally {
    await h.close()
  }
})

test("raw takeover preserves bytes coalesced with the acceptance frame", async () => {
  const method = service.methods.find((m) => m.raw)!
  let hello = true
  const conn = new RawConnection(
    {
      send() {
        if (hello) {
          hello = false
          conn.push(Uint8Array.of(0))
        } else conn.push(Uint8Array.of(2, 2, 1, 7, 8, 9))
      },
      close() {},
    },
    1024,
  )
  const client = await Client.connect(service, conn)
  try {
    const raw = (await client.call(method)) as RawConnection
    const reader = raw.readable.getReader()
    assert.deepEqual((await reader.read()).value, Uint8Array.of(7, 8, 9))
    reader.releaseLock()
  } finally {
    await client.close()
  }
})

test("invalid setup options, truncation, and abort release owned transports", async () => {
  const cases: ClientOptions[] = [
    { limits: { maxFrameSize: 1 } },
    { signal: AbortSignal.abort() },
  ]
  for (const opts of cases) {
    for (const op of [
      (conn: Connection) => Client.connect(service, conn, opts),
      (conn: Connection) => inspect(conn, opts),
    ]) {
      let closed = false
      const conn: Connection = {
        readable: new ReadableStream(),
        writable: new WritableStream(),
        close() {
          closed = true
        },
      }
      await assert.rejects(() => op(conn))
      assert.equal(closed, true)
      assert.equal(conn.readable.locked, false)
      assert.equal(conn.writable.locked, false)
    }
  }

  const source = utf8.encode(service.source!)
  const len = new Writer()
  len.uint(source.length)
  const desc = concat([
    Uint8Array.of(0, 1),
    hex(service.family),
    hex(service.fingerprint),
    len.finish(),
    source,
  ])
  const truncated: Connection = {
    readable: new ReadableStream({
      start(ctrl) {
        ctrl.enqueue(desc.subarray(0, -1))
        ctrl.close()
      },
    }),
    writable: new WritableStream(),
    close() {},
  }
  await assert.rejects(() => inspect(truncated), /truncated schema description/)
  assert.equal(truncated.readable.locked, false)
  assert.equal(truncated.writable.locked, false)

  const written = Promise.withResolvers<void>()
  const stalled: Connection = {
    readable: new ReadableStream(),
    writable: new WritableStream({
      write() {
        written.resolve()
      },
    }),
    close() {},
  }
  const abort = new AbortController()
  const inspecting = inspect(stalled, { signal: abort.signal })
  const rejected = assert.rejects(
    () => inspecting,
    (err: unknown) =>
      err instanceof DOMException && /aborted/i.test(err.message),
  )
  await written.promise
  abort.abort()
  await rejected
  assert.equal(stalled.readable.locked, false)
  assert.equal(stalled.writable.locked, false)
})
