// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import type { Limits } from "./binary.ts"
import type { Connection } from "./raw.ts"
import {
  createWebSocketHandler,
  type HandlerOptions,
  prepareUpgrade,
  type Server,
  serveWebSocket,
  type UpgradeOptions,
} from "./server.ts"
import { type Socket, webSocketConnection } from "./websocket.ts"

export type { HandlerOptions, UpgradeOptions } from "./server.ts"

type WorkerSocket = Socket & { accept(): void }
type UpgradeResponse = Response & { readonly webSocket: WorkerSocket | null }

const platform = globalThis as typeof globalThis & {
  WebSocketPair: new () => { 0: WorkerSocket; 1: WorkerSocket }
}

/** ConnectOptions configures outgoing Worker connections. */
export interface ConnectOptions {
  headers?: HeadersInit
  fetch?: typeof fetch
  signal?: AbortSignal
  limits?: Partial<Limits>
}

/** connect opens an owned Worker WebSocket connection. */
export async function connect(
  url: string | URL,
  opts: ConnectOptions = {},
): Promise<Connection> {
  opts.signal?.throwIfAborted()
  const target = new URL(url)
  if (target.protocol === "ws:") target.protocol = "http:"
  if (target.protocol === "wss:") target.protocol = "https:"

  const headers = new Headers(opts.headers)
  if (!opts.fetch && !headers.has("user-agent")) {
    headers.set("user-agent", "Plug")
  }
  headers.set("upgrade", "websocket")
  const reply = (await (opts.fetch ?? fetch)(target, {
    headers,
    signal: opts.signal,
    redirect: "manual",
  })) as UpgradeResponse
  const socket = reply.webSocket
  if (reply.status !== 101 || !socket) {
    await reply.body?.cancel()
    throw new Error(`WebSocket upgrade failed: HTTP ${reply.status}`)
  }

  const conn = webSocketConnection(socket, opts.limits)
  socket.binaryType = "arraybuffer"
  socket.accept()
  if (opts.signal?.aborted) {
    conn.close(opts.signal.reason)
    throw opts.signal.reason
  }
  return conn
}

/** upgrade authenticates and serves a WebSocket in a Cloudflare Worker. */
export async function upgrade(
  req: Request,
  server: Server,
  opts: UpgradeOptions = {},
): Promise<Response> {
  const identity = await prepareUpgrade(req, opts)
  if (identity instanceof Response) return identity

  const pair = new platform.WebSocketPair()
  pair[1].accept()
  serveWebSocket(server, pair[1], {
    principal: identity.value,
  }).catch((err) => server.report(err))
  const Constructor = Response as typeof Response & {
    new (
      body: null,
      init: Omit<ResponseInit, "webSocket"> & { webSocket: WorkerSocket },
    ): UpgradeResponse
  }
  return new Constructor(null, { status: 101, webSocket: pair[0] })
}

/** createHandler serves WebSockets at /plug and the service's HTTP routes. */
export function createHandler(
  server: Server,
  opts: HandlerOptions = {},
): (req: Request) => Promise<Response> {
  return createWebSocketHandler(server, upgrade, opts)
}
