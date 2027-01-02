// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { defaultLimits } from "./binary.ts"
import { ByteBuffer } from "./protocol.ts"

/** ByteSink sends ordered bytes and closes the transport. */
export interface ByteSink {
  send(bytes: Uint8Array): void
  close(err?: unknown): void
}

/**
 * Connection owns an ordered duplex byte stream.
 * Closing either side closes both.
 */
export interface Connection {
  readable: ReadableStream<Uint8Array>
  writable: WritableStream<Uint8Array>
  close(err?: unknown): void | Promise<void>
}

export class RawConnection implements Connection {
  readonly readable: ReadableStream<Uint8Array>
  readonly writable: WritableStream<Uint8Array>
  private sink: ByteSink
  private ctrl!: ReadableStreamDefaultController<Uint8Array>
  private queue: ByteBuffer
  private waiting?: () => void
  private closed = false
  private readableDone = false
  private requested = false

  constructor(sink: ByteSink, max: number) {
    this.sink = sink
    this.queue = new ByteBuffer({ ...defaultLimits, maxQueuedBytes: max })
    this.readable = new ReadableStream(
      {
        start: (c) => {
          this.ctrl = c
        },
        pull: () => {
          this.requested = true
          return new Promise<void>((resolve) => {
            this.waiting = resolve
            this.drain()
          })
        },
        cancel: (reason) => {
          this.readableDone = true
          this.queue.clear()
          this.wake()
          this.close(reason)
        },
      },
      { highWaterMark: 0 },
    )
    this.writable = new WritableStream({
      write: (bytes) => {
        if (this.closed) throw new Error("connection closed")
        this.sink.send(bytes)
      },
      close: () => this.close(),
      abort: (reason) => this.close(reason),
    })
  }

  push(bytes: Uint8Array): void {
    if (this.closed || !bytes.length) return
    if (this.requested && !this.queue.length) {
      if (bytes.length > this.queue.limits.maxQueuedBytes) {
        throw new RangeError("queued bytes exceed limit")
      }
      this.enqueue(new Uint8Array(bytes))
      return
    }
    this.queue.push(bytes)
    this.drain()
  }

  private wake(): void {
    const waiting = this.waiting
    this.waiting = undefined
    waiting?.()
  }

  private enqueue(bytes: Uint8Array): void {
    this.requested = false
    this.ctrl.enqueue(bytes)
    this.wake()
  }

  private drain(): void {
    if (this.requested && this.queue.length) {
      this.enqueue(this.queue.take(this.queue.length))
    }
    if (this.closed && !this.queue.length && !this.readableDone) {
      this.queue.clear()
      this.readableDone = true
      this.ctrl.close()
      this.wake()
    }
  }

  close(err?: unknown): void {
    if (this.closed) return
    this.closed = true
    if (err !== undefined && !this.readableDone) {
      this.readableDone = true
      this.queue.clear()
      this.ctrl.error(err)
      this.wake()
    }
    this.drain()
    this.sink.close(err)
  }
}

/** RawStream lets a handler validate setup before accepting a byte stream. */
export class RawStream {
  private acceptConnection: () => Connection
  private conn?: Connection

  constructor(acceptConnection: () => Connection) {
    this.acceptConnection = acceptConnection
  }

  get accepted(): boolean {
    return this.conn !== undefined
  }

  /** accept starts streaming; throw setup errors before calling it. */
  accept(): Connection {
    if (this.conn) throw new Error("raw stream already accepted")
    this.conn = this.acceptConnection()
    return this.conn
  }
}
