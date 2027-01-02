// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import { mkdtemp, rm } from "node:fs/promises"
import net from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import test from "node:test"
import { createHandler } from "@astrophena/plug/cloudflare"
import { connection } from "@astrophena/plug/node"
import {
  type Connection,
  defaultLimits,
  encode,
} from "@astrophena/plug/runtime"
import { serveConnection, serveWebSocket } from "@astrophena/plug/server"
import { concat } from "../src/binary.ts"
import { callHello, frameBytes, readFrame } from "../src/protocol.ts"
import { attachSocket, webSocketConnection } from "../src/websocket.ts"
import { service, Client as TypedClient } from "./fixture/service.ts"
import { item, makeServer, TestSocket } from "./helpers.ts"

class DeferredBlob extends Blob {
  readonly reading = Promise.withResolvers<void>()
  readonly release = Promise.withResolvers<void>()

  override async arrayBuffer(): Promise<ArrayBuffer> {
    this.reading.resolve()
    await this.release.promise
    return super.arrayBuffer()
  }
}

const ping = service.methods.find((m) => m.name === "interop.ping")!
const wait = service.methods.find((m) => m.name === "interop.wait")!
const raw = service.methods.find((m) => m.raw)!
const req = (
  id: bigint,
  code: number,
  payload: Uint8Array = new Uint8Array(),
) => frameBytes({ kind: 1, id, code, payload }, defaultLimits)

test("attachSocket delivers ArrayBuffer synchronously and orders Blob conversions", async () => {
  const fast = new TestSocket()
  const received: Uint8Array[] = []
  let closed = false
  const attachment = attachSocket(fast, defaultLimits, {
    onBytes: (bytes) => received.push(bytes.slice()),
    onClose: () => {
      closed = true
    },
    onError: (err) => {
      throw err
    },
  })
  try {
    fast.message(Uint8Array.of(1, 2).buffer)
    assert.deepEqual(received, [Uint8Array.of(1, 2)])
    fast.message(new DataView(Uint8Array.of(9, 3, 4, 9).buffer, 1, 2))
    assert.deepEqual(received, [Uint8Array.of(1, 2), Uint8Array.of(3, 4)])
    fast.close()
    assert.equal(closed, true)
  } finally {
    attachment.detach()
  }

  // Pending Blob limits and draining before EOF.
  const socket = new TestSocket()
  const conn = webSocketConnection(socket, { maxQueuedBytes: 4 })
  const reader = conn.readable.getReader()
  const blob = new DeferredBlob([Uint8Array.of(1, 2)])
  try {
    socket.message(blob)
    await blob.reading.promise
    socket.message(new DataView(Uint8Array.of(99, 3, 4, 99).buffer, 1, 2))
    socket.close()
    blob.release.resolve()
    const output: Uint8Array[] = []
    while (true) {
      const { value, done } = await reader.read()
      if (done) break
      output.push(value)
    }
    assert.deepEqual(concat(output), Uint8Array.of(1, 2, 3, 4))
  } finally {
    blob.release.resolve()
    conn.close()
    reader.releaseLock()
  }

  // Oversized message while Blob is pending triggers queue limit and detaches listeners.
  const over = new TestSocket()
  const overConn = webSocketConnection(over, { maxQueuedBytes: 8 })
  const overReader = overConn.readable.getReader()
  const overBlob = new DeferredBlob([new Uint8Array(4)])
  try {
    over.message(overBlob)
    await overBlob.reading.promise
    const failure = assert.rejects(() => overReader.read(), {
      name: "RangeError",
      message: /queued bytes exceed limit/,
    })
    over.message(new Uint8Array(5))
    await failure
    assert.equal(over.readyState, 3)
    overBlob.release.resolve()
    over.message("text after close")
    over.dispatchEvent(new Event("error"))
  } finally {
    overBlob.release.resolve()
    overConn.close()
    overReader.releaseLock()
  }
})

test("serveWebSocket preserves order, handles cancellation, raw takeover, and rejects text", async () => {
  const started = Promise.withResolvers<void>()
  const canceled = Promise.withResolvers<void>()
  const pong = Promise.withResolvers<void>()
  const server = makeServer({
    wait: (ctx) => {
      started.resolve()
      return new Promise<string>((resolve) => {
        ctx.signal.addEventListener(
          "abort",
          () => {
            canceled.resolve()
            resolve("canceled")
          },
          { once: true },
        )
      })
    },
  })
  const socket = new TestSocket()
  const output: Uint8Array[] = []
  socket.onSend = (bytes) => {
    output.push(bytes)
    if (output.length === 2) pong.resolve()
  }
  const serving = serveWebSocket(server, socket, {
    principal: { subject: "test" },
  })
  const hello = callHello(service)
  const blob = new DeferredBlob([hello.slice(0, 4)])
  try {
    socket.message(blob)
    const rest = concat([
      Uint8Array.of(99),
      hello.subarray(4),
      req(1n, wait.id, encode(wait.request, { token: "hold" })),
      Uint8Array.of(99),
    ]).slice()
    socket.message(new DataView(rest.buffer, 1, rest.length - 2))
    await blob.reading.promise
    assert.equal(output.length, 0)
    blob.release.resolve()
    await started.promise
    socket.message(
      concat([
        frameBytes(
          { kind: 5, id: 1n, code: 0, payload: new Uint8Array() },
          defaultLimits,
        ),
        req(2n, ping.id),
      ]),
    )
    await canceled.promise
    await pong.promise
    socket.close()
    await serving
    assert.deepEqual(output[0], Uint8Array.of(0))
    assert.equal(output.length, 2)
    const frame = readFrame(output[1]!.subarray(1), defaultLimits)
    assert.equal(frame.kind, 2)
    assert.equal(frame.id, 2n)
  } finally {
    blob.release.resolve()
    socket.close()
    await server.shutdown()
    await serving
  }

  // Raw takeover with coalesced bytes.
  const rawStarted = Promise.withResolvers<void>()
  const accept = Promise.withResolvers<void>()
  const echoed = Promise.withResolvers<void>()
  const rawServer = makeServer({
    raw: async (_ctx, stream) => {
      rawStarted.resolve()
      await accept.promise
      const conn = stream.accept()
      await conn.readable.pipeTo(conn.writable)
    },
  })
  const rawSocket = new TestSocket()
  const rawOut: Uint8Array[] = []
  const rawPayload: Uint8Array[] = []
  rawSocket.onSend = (bytes) => {
    rawOut.push(bytes)
    if (rawOut.length > 2) {
      rawPayload.push(bytes)
      if (rawPayload.reduce((n, b) => n + b.length, 0) === 6) echoed.resolve()
    }
  }
  const rawServing = serveWebSocket(rawServer, rawSocket)
  try {
    rawSocket.message(
      concat([callHello(service), req(1n, raw.id), Uint8Array.of(1, 2, 3)]),
    )
    await rawStarted.promise
    rawSocket.message(Uint8Array.of(4, 5, 6))
    accept.resolve()
    await echoed.promise
    rawSocket.close()
    await rawServing
    assert.deepEqual(rawOut[0], Uint8Array.of(0))
    assert.equal(readFrame(rawOut[1]!.subarray(1), defaultLimits).kind, 2)
    assert.deepEqual(concat(rawPayload), Uint8Array.of(1, 2, 3, 4, 5, 6))
  } finally {
    accept.resolve()
    rawSocket.close()
    await rawServer.shutdown()
    await rawServing
  }

  // Rejects text messages and detaches listeners.
  const errors: unknown[] = []
  const textServer = makeServer({}, { reportError: (err) => errors.push(err) })
  const textSocket = new TestSocket()
  const textServing = serveWebSocket(textServer, textSocket)
  try {
    textSocket.message("text is not Plug")
    await textServing
    assert.equal(errors.length, 1)
    textSocket.message("after close")
    textSocket.dispatchEvent(new Event("error"))
    assert.equal(errors.length, 1)
  } finally {
    await textServer.shutdown()
  }
})

test("stream transport failures abort handlers and release locks", async (t) => {
  for (const failure of ["read", "write"]) {
    await t.test(failure, async () => {
      const started = Promise.withResolvers<void>()
      const canceled = Promise.withResolvers<void>()
      const errors: unknown[] = []
      const transportError = new Error(`${failure} failed`)
      const server = makeServer(
        {
          wait: (ctx) => {
            started.resolve()
            return new Promise<string>((resolve) => {
              ctx.signal.addEventListener(
                "abort",
                () => {
                  canceled.resolve()
                  resolve("canceled")
                },
                { once: true },
              )
            })
          },
        },
        { reportError: (err) => errors.push(err) },
      )
      let input!: ReadableStreamDefaultController<Uint8Array>
      const conn: Connection = {
        readable: new ReadableStream({
          start(ctrl) {
            input = ctrl
          },
        }),
        writable: new WritableStream({
          write() {
            if (failure === "write") throw transportError
          },
        }),
        close() {},
      }
      const serving = serveConnection(server, conn, {
        principal: { subject: "test" },
      })
      try {
        input.enqueue(
          concat([
            callHello(service),
            req(1n, wait.id, encode(wait.request, { token: "hold" })),
          ]),
        )
        await started.promise
        if (failure === "read") input.error(transportError)
        await canceled.promise
        await serving
        assert.equal(conn.readable.locked, false)
        assert.equal(conn.writable.locked, false)
        assert.deepEqual(errors, [transportError])
      } finally {
        await server.shutdown()
        await serving
      }
    })
  }
})

test("Node TCP and Unix connections serve native calls end to end", async (t) => {
  let opened = false
  await assert.rejects(
    () =>
      TypedClient.connect(
        () => {
          opened = true
          throw new Error("unexpected connection")
        },
        { signal: AbortSignal.abort() },
      ),
    DOMException,
  )
  assert.equal(opened, false)

  const dir = await mkdtemp(join(tmpdir(), "plug-node-net-"))
  const sockPath = join(dir, "plug.sock")
  try {
    for (const [label, listen, connect] of [
      [
        "tcp",
        (srv: net.Server) =>
          new Promise<void>((resolve) => srv.listen(0, "127.0.0.1", resolve)),
        (srv: net.Server) => {
          const { port } = srv.address() as net.AddressInfo
          return new Promise<net.Socket>((resolve, reject) => {
            const s = net.connect(port, "127.0.0.1", () => resolve(s))
            s.once("error", reject)
          })
        },
      ],
      [
        "unix",
        (srv: net.Server) =>
          new Promise<void>((resolve) => srv.listen(sockPath, resolve)),
        () =>
          new Promise<net.Socket>((resolve, reject) => {
            const s = net.connect(sockPath, () => resolve(s))
            s.once("error", reject)
          }),
      ],
    ] as const) {
      await t.test(label, async () => {
        const server = makeServer()
        const serving: Promise<void>[] = []
        const listener = net.createServer((accepted) => {
          serving.push(serveConnection(server, connection(accepted)))
        })
        await listen(listener)
        try {
          const client = await TypedClient.connect(async () =>
            connection(await connect(listener)),
          )
          try {
            await client.ping()
            assert.deepEqual(await client.echo({ item }), item)
            const stream = await client.raw()
            const writer = stream.writable.getWriter()
            const reader = stream.readable.getReader()
            try {
              await writer.write(Uint8Array.of(0, 1, 255))
              assert.deepEqual(
                (await reader.read()).value,
                Uint8Array.of(0, 1, 255),
              )
            } finally {
              await stream.close()
              writer.releaseLock()
              reader.releaseLock()
            }
          } finally {
            await client.close()
          }
          await Promise.all(serving)
        } finally {
          await new Promise<void>((resolve) => listener.close(() => resolve()))
          await server.shutdown()
        }
      })
    }
  } finally {
    await rm(dir, { recursive: true, force: true })
  }
})

test("Cloudflare handler enforces upgrade checks and falls through to HTTP", async () => {
  const server = makeServer()
  const handle = createHandler(server)
  try {
    assert.equal(
      (await handle(new Request("https://example.test/plug"))).status,
      426,
    )
    assert.equal(
      (
        await handle(
          new Request("https://example.test/plug", {
            headers: { upgrade: "websocket", origin: "https://other.test" },
          }),
        )
      ).status,
      403,
    )
    assert.equal(
      (await handle(new Request("https://example.test/ping"))).status,
      204,
    )
  } finally {
    await server.shutdown()
  }
})
