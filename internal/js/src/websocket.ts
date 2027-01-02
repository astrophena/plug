// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { type Limits, normalizeLimits } from "./binary.ts"
import { type ByteSink, type Connection, RawConnection } from "./raw.ts"

export interface Socket {
  binaryType: string
  readonly readyState: number
  readonly bufferedAmount?: number
  send(data: ArrayBuffer | ArrayBufferView<ArrayBuffer>): void
  close(code?: number, reason?: string): void
  addEventListener(
    type: string,
    listener: (event: { type: string; data?: unknown }) => void,
  ): void
  removeEventListener(
    type: string,
    listener: (event: { type: string; data?: unknown }) => void,
  ): void
}

export function socketSink(socket: Socket, limits: Readonly<Limits>): ByteSink {
  const native = typeof WebSocket !== "undefined" && socket instanceof WebSocket
  return {
    send(bytes: Uint8Array): void {
      if (socket.readyState !== 1) throw new Error("WebSocket is not open")
      if ((socket.bufferedAmount ?? 0) + bytes.length > limits.maxQueuedBytes) {
        throw new RangeError("WebSocket write queue exceeds limit")
      }
      // WebSocket.send snapshots the bytes; custom sinks may retain the view.
      socket.send(
        native && bytes.buffer instanceof ArrayBuffer
          ? (bytes as Uint8Array<ArrayBuffer>)
          : new Uint8Array(bytes),
      )
    },
    close(err?: unknown): void {
      if (socket.readyState < 2) {
        socket.close(
          err === undefined ? 1000 : 4000,
          err === undefined ? "" : "Plug connection closed",
        )
      }
    },
  }
}

export interface SocketHandlers {
  onBytes(bytes: Uint8Array): void
  onClose(): void
  onError(err: unknown): void
}

export interface SocketAttachment {
  detach(): void
  drain(): Promise<void>
}

export function attachSocket(
  socket: Socket,
  limits: Readonly<Limits>,
  handlers: SocketHandlers,
): SocketAttachment {
  socket.binaryType = "arraybuffer"
  let input = Promise.resolve()
  let pending = 0
  let queued = 0
  let stopped = false

  const message = (event: { data?: unknown }) => {
    const data = event.data
    const size =
      data instanceof ArrayBuffer
        ? data.byteLength
        : ArrayBuffer.isView(data)
          ? data.byteLength
          : data instanceof Blob
            ? data.size
            : 0
    if (queued + size > limits.maxQueuedBytes) {
      handlers.onError(new RangeError("queued bytes exceed limit"))
      return
    }
    if (pending === 0 && !(data instanceof Blob)) {
      if (stopped) return
      let bytes: Uint8Array
      if (data instanceof ArrayBuffer) bytes = new Uint8Array(data)
      else if (ArrayBuffer.isView(data)) {
        bytes = new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
      } else {
        handlers.onError(new Error("Plug requires binary WebSocket messages"))
        return
      }
      try {
        handlers.onBytes(bytes)
      } catch (err) {
        handlers.onError(err)
      }
      return
    }
    pending++
    queued += size
    // Preserve arrival order while Blob messages convert asynchronously.
    input = input
      .then(async () => {
        try {
          if (stopped) return
          let bytes: Uint8Array
          if (data instanceof ArrayBuffer) bytes = new Uint8Array(data)
          else if (ArrayBuffer.isView(data)) {
            bytes = new Uint8Array(
              data.buffer,
              data.byteOffset,
              data.byteLength,
            )
          } else if (data instanceof Blob) {
            bytes = new Uint8Array(await data.arrayBuffer())
          } else throw new Error("Plug requires binary WebSocket messages")
          handlers.onBytes(bytes)
        } finally {
          queued -= size
          pending--
        }
      })
      .catch(handlers.onError)
  }
  const close = () => {
    if (pending === 0) {
      try {
        handlers.onClose()
      } catch (err) {
        handlers.onError(err)
      }
      return
    }
    input.then(() => handlers.onClose()).catch(handlers.onError)
  }
  const error = () => handlers.onError(new Error("WebSocket transport error"))
  socket.addEventListener("message", message)
  socket.addEventListener("close", close)
  socket.addEventListener("error", error)

  return {
    detach() {
      if (stopped) return
      stopped = true
      socket.removeEventListener("message", message)
      socket.removeEventListener("close", close)
      socket.removeEventListener("error", error)
    },
    drain: () => input,
  }
}

export function webSocketConnection(
  socket: Socket,
  opts: Partial<Limits> = {},
): Connection {
  const limits = normalizeLimits(opts)
  const sink = socketSink(socket, limits)
  const conn = new RawConnection(
    {
      send: sink.send,
      close(err) {
        attachment.detach()
        sink.close(err)
      },
    },
    limits.maxQueuedBytes,
  )
  const attachment = attachSocket(socket, limits, {
    onBytes: (bytes) => conn.push(bytes),
    onClose: () => conn.close(),
    onError: (err) => {
      try {
        conn.close(err)
      } catch {
        // Readable stream already carries the failure; listeners are removed.
      }
    },
  })
  return conn
}
