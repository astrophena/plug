// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import { type ChildProcess, execFile, spawn } from "node:child_process"
import { copyFile, mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import net from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import test from "node:test"
import { fileURLToPath } from "node:url"
import { promisify } from "node:util"
import { connectWebSocket, inspect } from "@astrophena/plug/client"
import { connection } from "@astrophena/plug/node"
import { zstd } from "@astrophena/plug/runtime"
import { serveConnection } from "@astrophena/plug/server"
import {
  HTTPClient,
  NotFound,
  service,
  Client as TypedClient,
} from "./fixture/service.ts"
import { item, makeServer, startHTTPServer } from "./helpers.ts"

const execFileAsync = promisify(execFile)

async function run(
  command: string,
  args: string[],
  cwd: string,
): Promise<string> {
  const { stdout } = await execFileAsync(command, args, {
    cwd,
    maxBuffer: 16 * 1024 * 1024,
  })
  return stdout
}

test("JS runtime and Go Plug interoperate in both directions", async () => {
  const jsRoot = fileURLToPath(new URL("../", import.meta.url))
  const repoRoot = fileURLToPath(new URL("../../../", import.meta.url))
  const temporary = await mkdtemp(join(tmpdir(), "plug-js-interop-"))
  let child: ChildProcess | undefined

  try {
    const generated = join(temporary, "service.go")
    await run(
      "go",
      [
        "run",
        "./cmd/plug",
        "generate",
        "-o",
        generated,
        join(jsRoot, "test/fixture/service.plug"),
      ],
      repoRoot,
    )
    const generatedGo = await readFile(generated, "utf8")
    await writeFile(
      generated,
      generatedGo.replace("package interop", "package main"),
    )
    await copyFile(
      join(jsRoot, "test/fixture/reference.go"),
      join(temporary, "reference.go"),
    )
    const executable = join(temporary, "reference")
    await run(
      "go",
      ["build", "-o", executable, generated, join(temporary, "reference.go")],
      repoRoot,
    )

    // Direction 1: JS client (WebSocket + HTTP) -> Go server.
    child = spawn(executable, ["server"], {
      stdio: ["ignore", "pipe", "inherit"],
    })
    const url = await new Promise<string>((resolve, reject) => {
      let line = ""
      child!.stdout!.setEncoding("utf8")
      child!.stdout!.on("data", (chunk: string) => {
        line += chunk
        const nl = line.indexOf("\n")
        if (nl >= 0) resolve(line.slice(0, nl).trim())
      })
      child!.once("exit", (code) => {
        reject(new Error(`Go server exited before startup (code ${code})`))
      })
      child!.once("error", reject)
    })

    const endpoint = url.replace("http:", "ws:") + "/plug"
    const client = await TypedClient.connect(endpoint, {
      compression: zstd,
      pipelines: true,
    })
    try {
      for (const note of [
        undefined,
        "compressible".repeat(1000),
        "large".repeat(450000),
      ]) {
        const value = note === undefined ? item : { ...item, note }
        assert.deepEqual(await client.echo({ item: value }), value)
      }
      assert.deepEqual(await client.get({ id: 42 }), item)
      await assert.rejects(() => client.get({ id: 999 }), NotFound)
      await client.ping()

      const pipelineItem = { ...item, note: "compressible".repeat(1000) }
      const pipeline = client.pipeline()
      const first = pipeline.call(
        "echo",
        { item: pipelineItem },
        {
          suppressResponse: true,
        },
      )
      const echoed = pipeline.callOps("echo", [
        {
          kind: "splice",
          step: first.step,
          path: [],
          expect: "Item",
        },
      ])
      const label = pipeline.callOps("wait", [
        {
          kind: "splice",
          step: echoed.step,
          path: [
            { kind: "field", name: "choice" },
            {
              kind: "field",
              name: "label",
            },
          ],
          expect: "string",
        },
      ])
      await pipeline.run()
      assert.equal(first.value(), undefined)
      assert.deepEqual(echoed.value(), pipelineItem)
      assert.equal(label.value(), "λ")

      const cancel = new AbortController()
      const waiting = client.wait(
        { token: "cancel" },
        {
          signal: cancel.signal,
        },
      )
      const rejection = assert.rejects(() => waiting, DOMException)
      await client.ping()
      cancel.abort()
      await rejection
      await client.ping()

      const raw = await client.raw()
      const writer = raw.writable.getWriter()
      const reader = raw.readable.getReader()
      try {
        await writer.write(Uint8Array.of(0, 1, 2, 255))
        assert.deepEqual(
          (await reader.read()).value,
          Uint8Array.of(0, 1, 2, 255),
        )
      } finally {
        await raw.close()
        writer.releaseLock()
        reader.releaseLock()
      }
    } finally {
      await client.close()
    }
    assert.equal(
      (await inspect(await connectWebSocket(endpoint))).source,
      service.source,
    )
    const http = new HTTPClient(url)
    assert.deepEqual(await http.echo({ item }), item)
    await assert.rejects(() => http.get({ id: 999 }), NotFound)
    assert.equal(await http.files({ path: "one/two ?#" }), "one/two ?#")

    // Direction 2: Go client (TCP + HTTP) -> JS server.
    const server = makeServer({}, { compression: zstd })
    const httpSrv = await startHTTPServer(server, {
      authenticate: () => ({ subject: "interop" }),
    })
    const serving = new Set<Promise<void>>()
    const tcpSrv = net.createServer((socket) => {
      const task = serveConnection(server, connection(socket), {
        principal: { subject: "interop" },
      })
      serving.add(task)
      task.finally(() => serving.delete(task))
    })
    await new Promise<void>((resolve) => tcpSrv.listen(0, "127.0.0.1", resolve))
    const { port } = tcpSrv.address() as net.AddressInfo
    try {
      await run(
        executable,
        ["client", httpSrv.url, `127.0.0.1:${port}`],
        repoRoot,
      )
    } finally {
      await server.shutdown()
      await httpSrv.close()
      await new Promise<void>((resolve) => tcpSrv.close(() => resolve()))
      await Promise.allSettled([...serving])
    }
  } finally {
    if (child && child.exitCode === null) {
      child.kill("SIGTERM")
      await new Promise<void>((resolve) => child!.once("exit", () => resolve()))
    }
    await rm(temporary, { recursive: true, force: true })
  }
})
