// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { defaultLimits } from "./binary.ts"

export class JSONNumber {
  readonly token: string

  constructor(token: string) {
    this.token = token
  }
}

export function parseJSON(
  source: string,
  maxDepth = 64,
  maxItems: number = defaultLimits.maxListElements,
): unknown {
  let offset = 0
  // biome-ignore lint/suspicious/noControlCharactersInRegex: JSON forbids unescaped U+0000..U+001F
  const special = /["\\\x00-\x1f]/g
  const number = /-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/y
  const space = () => {
    while (true) {
      const ch = source.charCodeAt(offset)
      if (ch !== 32 && ch !== 9 && ch !== 13 && ch !== 10) return
      offset++
    }
  }

  const string = (): string => {
    const start = offset++
    special.lastIndex = offset
    let match = special.exec(source)
    const escaped = match?.[0] === "\\"
    while (match?.[0] === "\\") {
      special.lastIndex++
      match = special.exec(source)
    }
    if (!match) throw new Error("unterminated JSON string")
    if (match[0] !== '"') throw new Error("invalid JSON string")
    offset = match.index + 1
    const decoded: string = escaped
      ? JSON.parse(source.slice(start, offset))
      : source.slice(start + 1, match.index)
    if (!decoded.isWellFormed()) throw new Error("invalid Unicode string")
    return decoded
  }

  const value = (depth: number): unknown => {
    if (depth > maxDepth) throw new Error("JSON nesting exceeds limit")
    space()
    const ch = source[offset]
    if (ch === '"') return string()
    if (ch === "{" || ch === "[") {
      offset++
      const object = ch === "{"
      const result: Record<string, unknown> | undefined = object
        ? Object.create(null)
        : undefined
      const items: unknown[] | undefined = object ? undefined : []
      const end = object ? "}" : "]"
      let count = 0
      space()
      if (source[offset] !== end) {
        while (true) {
          if (count++ >= maxItems) {
            throw new Error("JSON collection exceeds limit")
          }
          if (result) {
            if (source[offset] !== '"') throw new Error("expected JSON key")
            const key = string()
            if (Object.hasOwn(result, key)) {
              throw new Error(`duplicate member ${key}`)
            }
            space()
            if (source[offset++] !== ":") throw new Error("expected colon")
            result[key] = value(depth + 1)
          } else items!.push(value(depth + 1))
          space()
          if (source[offset] !== ",") break
          offset++
          space()
        }
      }
      if (source[offset++] !== end) throw new Error("invalid JSON collection")
      return result ?? items
    }
    if (ch === "t" && source.startsWith("true", offset)) {
      offset += 4
      return true
    }
    if (ch === "f" && source.startsWith("false", offset)) {
      offset += 5
      return false
    }
    if (ch === "n" && source.startsWith("null", offset)) {
      offset += 4
      return null
    }
    number.lastIndex = offset
    const token = number.exec(source)
    if (!token) throw new Error("invalid JSON value")
    offset = number.lastIndex
    return new JSONNumber(token[0])
  }

  const result = value(0)
  space()
  if (offset !== source.length) throw new Error("trailing JSON data")
  return result
}

export function stringifyJSON(value: unknown): string {
  if (typeof value === "bigint") return value.toString()
  if (Array.isArray(value)) {
    return `[${Array.from(value, (item) => stringifyJSON(item ?? null)).join(
      ",",
    )}]`
  }
  if (value !== null && typeof value === "object") {
    const fields: string[] = []
    for (const [key, item] of Object.entries(value)) {
      if (item !== undefined) {
        fields.push(`${JSON.stringify(key)}:${stringifyJSON(item)}`)
      }
    }
    return `{${fields.join(",")}}`
  }
  const encoded = JSON.stringify(value)
  if (encoded === undefined) throw new TypeError("expected a JSON value")
  return encoded
}

export function objectValue(value: unknown): Record<string, unknown> {
  if (
    !value ||
    typeof value !== "object" ||
    Array.isArray(value) ||
    value instanceof JSONNumber
  ) {
    throw new TypeError("expected an object")
  }
  return value as Record<string, unknown>
}

export async function readBody(
  body: ReadableStream<Uint8Array> | null,
  max: number,
): Promise<string> {
  if (!body) return ""
  const reader = body.getReader()
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true })
  let source = ""
  let size = 0
  try {
    while (true) {
      const { value, done } = await reader.read()
      if (done) break
      size += value.length
      if (size > max) throw new RangeError("HTTP body exceeds limit")
      source += decoder.decode(value, { stream: true })
    }
    return source + decoder.decode()
  } catch (err) {
    await reader.cancel(err).catch(() => {})
    throw err
  } finally {
    reader.releaseLock()
  }
}
