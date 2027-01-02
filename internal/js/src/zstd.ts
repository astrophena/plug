// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { putUint32, Reader, uint32Size } from "./binary.ts"
import type { Compression } from "./protocol.ts"

const maxWindowLog = 20
const maxWindowSize = 1 << maxWindowLog

type ZstdSync = (
  bytes: Uint8Array,
  options: {
    info: true
    params: Record<number, number>
    chunkSize?: number
    pledgedSrcSize?: number
    maxOutputLength?: number
  },
) => { buffer: Uint8Array }

interface NativeZlib {
  constants: {
    ZSTD_c_checksumFlag: number
    ZSTD_c_compressionLevel: number
    ZSTD_c_windowLog: number
    ZSTD_d_windowLogMax: number
  }
  zstdCompressSync: ZstdSync
  zstdDecompressSync: ZstdSync
}

function loadZlib(): NativeZlib | undefined {
  try {
    const { process } = globalThis as {
      process?: { getBuiltinModule?(id: string): NativeZlib | undefined }
    }
    const zlib = process?.getBuiltinModule?.("node:zlib")
    if (!zlib?.zstdCompressSync || !zlib.zstdDecompressSync) return undefined
    const sample = Uint8Array.of(0)
    const decoded = decompressNative(zlib, compressNative(zlib, sample), 1)
    if (decoded.length === 1 && decoded[0] === 0) return zlib
  } catch {
    // Workers can expose zlib stubs when nodejs_compat is disabled.
  }
  return undefined
}

function compressNative(zlib: NativeZlib, bytes: Uint8Array): Uint8Array {
  const { constants } = zlib
  const size = bytes.length
  return zlib.zstdCompressSync(bytes, {
    info: true,
    // Exceed ZSTD_compressBound so older Workers finish in a single chunk.
    chunkSize: size + (size >>> 8) + 65,
    pledgedSrcSize: size,
    params: {
      [constants.ZSTD_c_compressionLevel]: 2,
      [constants.ZSTD_c_windowLog]: maxWindowLog,
      [constants.ZSTD_c_checksumFlag]: 1,
    },
  }).buffer
}

function decompressNative(
  zlib: NativeZlib,
  bytes: Uint8Array,
  max: number,
): Uint8Array {
  return zlib.zstdDecompressSync(bytes, {
    info: true,
    maxOutputLength: Math.max(1, max),
    params: { [zlib.constants.ZSTD_d_windowLogMax]: maxWindowLog },
  }).buffer
}

const zlib = loadZlib()

function requireZlib(): NativeZlib {
  if (!zlib) {
    throw new Error("native Zstandard support is unavailable in this runtime")
  }
  return zlib
}

/** zstd negotiates frame compression using Node's built-in node:zlib. */
export const zstd: Compression = {
  compress(payload) {
    if (payload.length < 1024 || payload.length > maxWindowSize) {
      return undefined
    }
    const bytes = compressNative(requireZlib(), payload)
    const prefixSize = uint32Size(payload.length)
    if (prefixSize + bytes.length >= payload.length) return undefined
    const result = new Uint8Array(prefixSize + bytes.length)
    putUint32(result, 0, payload.length)
    result.set(bytes, prefixSize)
    return result
  },
  decompress(payload, max) {
    const r = new Reader(payload)
    const size = r.size(max)
    if (!size) throw new Error("compressed payload cannot be empty")
    const decoded = decompressNative(requireZlib(), r.read(r.remaining), size)
    if (decoded.length !== size) {
      throw new Error("Zstandard decoded size mismatch")
    }
    return new Uint8Array(
      decoded.buffer,
      decoded.byteOffset,
      decoded.byteLength,
    )
  },
}
