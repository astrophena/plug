// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import http from "node:http"
import { Client, type ClientOptions } from "@astrophena/plug/client"
import {
  createHTTPHandler,
  type HTTPOptions,
  type Server,
  type ServerOptions,
  type SessionOptions,
} from "@astrophena/plug/server"
import { RawConnection } from "../src/raw.ts"
import type { Socket } from "../src/websocket.ts"
import {
  createServer,
  Denied,
  type Handlers,
  type Item,
  NotFound,
  service,
} from "./fixture/service.ts"

// item covers scalar, byte, list, and sum values shared by transport tests.
export const item: Item = {
  id: 42,
  data: "AAEC/w==",
  labels: ["one", "two"],
  choice: { type: "left", label: "λ" },
}

// fromHex decodes lowercase hexadecimal bytes for test fixtures.
export function fromHex(value: string): Uint8Array {
  return Uint8Array.from(value.match(/../g)!, (s) => parseInt(s, 16))
}

// TestSocket delivers transport events without a network or host write buffer.
export class TestSocket extends EventTarget implements Socket {
  binaryType = "arraybuffer"
  readyState = 1
  onSend: (bytes: Uint8Array) => void = () => {}

  send(data: ArrayBuffer | ArrayBufferView<ArrayBuffer>): void {
    const bytes =
      data instanceof ArrayBuffer
        ? new Uint8Array(data)
        : new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
    this.onSend(bytes.slice())
  }

  message(data: unknown): void {
    this.dispatchEvent(new MessageEvent("message", { data }))
  }

  close(): void {
    if (this.readyState === 3) return
    this.readyState = 3
    this.dispatchEvent(new Event("close"))
  }
}

// handlers supplies an echo implementation with optional per-test overrides.
export function handlers(overrides: Partial<Handlers> = {}): Handlers {
  return {
    echo: (_ctx, req) => req.item,
    get: (_ctx, req) => {
      if (req.id === 0) throw new Denied({ reason: "no" })
      if (req.id !== item.id) throw new NotFound({ id: req.id })
      return item
    },
    ping() {},
    wait: (_ctx, req) => req.token,
    files: (_ctx, req) => req.path ?? "",
    numbers: (_ctx, req) => req.value,
    maybe: (_ctx, req) => (req.present ? item : null),
    raw: async (_ctx, stream) => {
      const conn = stream.accept()
      await conn.readable.pipeTo(conn.writable)
    },
    ...overrides,
  }
}

// makeServer authorizes test identities and installs the shared handlers.
export function makeServer(
  overrides: Partial<Handlers> = {},
  opts: ServerOptions = {},
) {
  return createServer(handlers(overrides), { authorize() {}, ...opts })
}

// native connects an in-memory client and server, optionally fragmenting writes.
export async function native(
  overrides: Partial<Handlers> = {},
  opts: ServerOptions = {},
  clientOptions: ClientOptions = {},
  sessionOptions: SessionOptions = {},
  fragment = 0,
) {
  const server = makeServer(overrides, opts)
  const work = new Set<Promise<void>>()
  const chunks = (bytes: Uint8Array, receive: (bytes: Uint8Array) => void) => {
    const size = fragment || bytes.length
    for (let i = 0; i < bytes.length; i += size) {
      receive(bytes.subarray(i, i + size))
    }
  }
  const conn = new RawConnection(
    {
      send: (bytes) =>
        chunks(bytes, (part) => {
          const task = session.feed(part)
          work.add(task)
          task.finally(() => work.delete(task)).catch(() => {})
        }),
      close: (err) => session.close(err),
    },
    server.limits.maxQueuedBytes,
  )
  const session = server.session(
    {
      send: (bytes) => chunks(bytes, (part) => conn.push(part)),
      close: (err) => conn.close(err),
    },
    { principal: { subject: "test" }, ...sessionOptions },
  )
  const client = await Client.connect(service, conn, clientOptions)
  return {
    client,
    server,
    session,
    connection: conn,
    async close() {
      await client.close()
      await server.shutdown()
      await Promise.allSettled([...work])
    },
  }
}

// startHTTPServer serves Plug HTTP routes over node:http for real HTTP tests.
export async function startHTTPServer(
  server: Server,
  opts: HTTPOptions & { onRequest?: (req: Request) => void } = {},
): Promise<{ url: string; close(): Promise<void> }> {
  const handle = createHTTPHandler(server, opts)
  let baseURL = ""
  const srv = http.createServer(async (req, res) => {
    const headers = new Headers()
    for (const [k, v] of Object.entries(req.headers)) {
      if (Array.isArray(v)) {
        for (const x of v) headers.append(k, x)
      } else if (v !== undefined) headers.set(k, v)
    }
    const init: RequestInit & { duplex?: "half" } = {
      method: req.method,
      headers,
    }
    if (req.method !== "GET" && req.method !== "HEAD") {
      init.body = new ReadableStream<Uint8Array>({
        start(ctrl) {
          req.on("data", (chunk: Buffer) => ctrl.enqueue(new Uint8Array(chunk)))
          req.on("end", () => ctrl.close())
          req.on("error", (err) => ctrl.error(err))
        },
      })
      init.duplex = "half"
    }
    const webReq = new Request(baseURL + (req.url ?? "/"), init)
    opts.onRequest?.(webReq)
    const webRes = await handle(webReq)
    res.writeHead(webRes.status, Object.fromEntries(webRes.headers.entries()))
    if (webRes.body) {
      for await (const chunk of webRes.body) res.write(chunk)
    }
    res.end()
  })
  await new Promise<void>((resolve) => srv.listen(0, "127.0.0.1", resolve))
  const { port } = srv.address() as { port: number }
  baseURL = `http://127.0.0.1:${port}`
  return {
    url: baseURL,
    async close() {
      srv.closeAllConnections()
      await new Promise<void>((resolve) => srv.close(() => resolve()))
    },
  }
}
