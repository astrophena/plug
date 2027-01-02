// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import type { Socket } from "node:net"
import { Duplex } from "node:stream"
import type { Connection } from "./raw.ts"

/** connection takes ownership of a Node.js TCP or Unix socket. */
export function connection(socket: Socket | Duplex): Connection {
  if ("setNoDelay" in socket && typeof socket.setNoDelay === "function") {
    try {
      socket.setNoDelay(true)
    } catch (err) {
      socket.destroy()
      throw err
    }
  }
  const { readable, writable } = Duplex.toWeb(socket) as {
    readable: ReadableStream<Uint8Array>
    writable: WritableStream<Uint8Array>
  }
  socket.on("error", () => {})
  let closed = false
  return {
    readable,
    writable,
    close(err?: unknown): void {
      if (closed) return
      closed = true
      if (err !== undefined) {
        socket.destroy(err instanceof Error ? err : new Error(String(err)))
      } else {
        socket.destroy()
      }
    },
  }
}
