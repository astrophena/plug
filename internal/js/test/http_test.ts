// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict"
import test from "node:test"
import { HTTPTransport } from "@astrophena/plug/client"
import { createHTTPHandler, Server } from "@astrophena/plug/server"
import { HTTPClient, NotFound, service } from "./fixture/service.ts"
import { item, makeServer, startHTTPServer } from "./helpers.ts"

test("HTTP clients choose the canonical binding and retain method ownership", async () => {
  const files = service.methods.find((m) => m.name === "interop.files")!
  const method = {
    ...files,
    http: [
      { verb: "POST", path: "/z" },
      { verb: "GET", path: "/b" },
      { verb: "GET", path: "/a" },
    ],
  }
  const transport = new HTTPTransport(
    { ...service, methods: [method] },
    "https://example.test",
    {
      fetch(input, init) {
        const req = new Request(input, init)
        assert.equal(req.method, "GET")
        assert.equal(req.url, "https://example.test/a?path=value")
        return Promise.resolve(Response.json("ok"))
      },
    },
  )
  assert.equal(await transport.call(method, { path: "value" }), "ok")
  await assert.rejects(
    () => transport.call({ ...method }),
    /method belongs to a different service/,
  )
})

test("HTTP bodies decode UTF-8 across chunks and cancel oversized streams", async () => {
  const server = makeServer()
  const handler = createHTTPHandler(server)
  const value = { ...item, note: "🦊λ\ufeff" }
  const wire = new TextEncoder().encode(JSON.stringify({ item: value }))
  const req = (chunks: Uint8Array[]) =>
    new Request("https://example.test/echo", {
      method: "POST",
      body: new ReadableStream<Uint8Array>({
        start(ctrl) {
          for (const chunk of chunks) ctrl.enqueue(chunk)
          ctrl.close()
        },
      }),
      // @ts-expect-error Node Request requires duplex for ReadableStream body.
      duplex: "half",
    })
  try {
    const emoji = wire.indexOf(0xf0)
    const lambda = wire.indexOf(0xce)
    const bom = wire.indexOf(0xef)
    for (const split of [emoji + 2, lambda + 1, bom + 1]) {
      const res = await handler(
        req([wire.subarray(0, split), wire.subarray(split)]),
      )
      assert.equal(res.status, 200)
      assert.deepEqual(await res.json(), value)
    }
    for (const chunks of [
      [wire, Uint8Array.of(0xf0, 0x9f)],
      [wire, Uint8Array.of(255)],
      [Uint8Array.of(0xef), Uint8Array.of(0xbb, 0xbf), wire],
    ])
      assert.equal((await handler(req(chunks))).status, 400)

    const limited = createHTTPHandler(server, { maxBodyBytes: 6 })
    let reads = 0
    let canceled = false
    const body = new ReadableStream<Uint8Array>(
      {
        pull(ctrl) {
          reads++
          ctrl.enqueue(Uint8Array.of(1, 2, 3, 4))
        },
        cancel() {
          canceled = true
        },
      },
      { highWaterMark: 0 },
    )
    const res = await limited(
      new Request("https://example.test/echo", {
        method: "POST",
        body,
        // @ts-expect-error Node Request requires duplex for ReadableStream body.
        duplex: "half",
      }),
    )
    assert.equal(res.status, 400)
    assert.equal(reads, 2)
    assert.equal(canceled, true)
  } finally {
    await server.shutdown()
  }
})

test("generated HTTP client shares server handlers, errors, User-Agent, and value conventions", async () => {
  const server = makeServer()
  const agents: (string | null)[] = []
  const srv = await startHTTPServer(server, {
    authenticate: () => ({ subject: "test" }),
    onRequest: (req) => {
      if (new URL(req.url).pathname === "/items/42") {
        agents.push(req.headers.get("user-agent"))
      }
    },
  })
  try {
    const client = new HTTPClient(srv.url)
    assert.deepEqual(await client.echo({ item }), item)
    const wide = { ...item, id: 9223372036854775807n }
    assert.deepEqual(await client.echo({ item: wide }), wide)
    assert.deepEqual(await client.get({ id: 42 }), item)
    await assert.rejects(
      () => client.get({ id: wide.id }),
      (err: unknown) => err instanceof NotFound && err.details.id === wide.id,
    )
    assert.equal(await client.files({ path: "one/two ?/#" }), "one/two ?/#")
    assert.equal(await client.files({}), "")
    assert.equal(await client.maybe({ present: false }), null)
    await client.ping()

    await new HTTPClient(srv.url, { headers: { "User-Agent": "example" } }).get(
      { id: 42 },
    )
    await new HTTPClient(srv.url, { headers: { "User-Agent": "" } }).get({
      id: 42,
    })
    await new HTTPClient(srv.url, { fetch }).get({ id: 42 })
    assert.deepEqual(agents.slice(0, 3), ["Plug", "example", ""])
    assert.notEqual(agents[3], "Plug")

    const head = await fetch(srv.url + "/ping", { method: "HEAD" })
    assert.equal(head.status, 204)
    assert.equal(await head.text(), "")
  } finally {
    await srv.close()
    await server.shutdown()
  }
})

test("HTTP rejects invalid JSON, unknown input, duplicate scalars, and integer overflow", async () => {
  const server = makeServer()
  const handler = createHTTPHandler(server, {
    authenticate: () => ({ subject: "test" }),
  })
  try {
    for (const body of [
      '{"item":null}',
      '{"item":{},"item":{}}',
      '{"item":{"id":9223372036854775808,"data":"","labels":[],"choice":{"type":"right"}}}',
      JSON.stringify({ item: { ...item, extra: true } }),
      JSON.stringify({ item: { ...item, choice: { type: "future" } } }),
      JSON.stringify({ item: { ...item, data: "invalid" } }),
      "null",
      "[]",
    ]) {
      assert.equal(
        (
          await handler(
            new Request("https://example.test/echo", { method: "POST", body }),
          )
        ).status,
        400,
        body,
      )
    }
    for (const path of [
      "/items/42?extra=1",
      "/maybe?present=true&present=false",
      "/items/9223372036854775808",
    ]) {
      assert.equal(
        (await handler(new Request("https://example.test" + path))).status,
        400,
      )
    }
    const head = await handler(
      new Request("https://example.test/items/no", { method: "HEAD" }),
    )
    assert.equal(head.status, 400)
    assert.equal(await head.text(), "")
  } finally {
    await server.shutdown()
  }
})

test("path and query override body; routes preserve escaping and reject conflicts", async () => {
  const echo = service.methods.find((m) => m.name === "interop.echo")!
  const files = service.methods.find((m) => m.name === "interop.files")!
  const method = { ...files, http: [{ verb: "POST", path: "/paths/{path}" }] }
  const server = new Server(
    { ...service, methods: [method] },
    {
      [method.name]: (_ctx, req) => (req as { path: string }).path,
    },
  )
  const handler = createHTTPHandler(server)
  try {
    const res = await handler(
      new Request("https://example.test/paths/a%2Fb?path=query", {
        method: "POST",
        body: '{"path":"body"}',
      }),
    )
    assert.equal(await res.json(), "a/b")
    assert.equal(
      (await handler(new Request("https://example.test/paths/a"))).status,
      405,
    )
    const invalid = new Server(
      {
        ...service,
        methods: [
          { ...echo, http: [{ verb: "POST", path: "/paths/{item}" }] },
          method,
        ],
      },
      {
        [echo.name]: () => item,
        [method.name]: () => "",
      },
    )
    assert.throws(() => createHTTPHandler(invalid))
    await invalid.shutdown()
  } finally {
    await server.shutdown()
  }
})

test("HTTP authentication and authorization precede handlers and sanitize failures", async () => {
  const server = makeServer(
    {
      echo() {
        throw new Error("secret")
      },
    },
    {
      authorize() {
        throw new Error("secret permission")
      },
    },
  )
  try {
    const anonymous = createHTTPHandler(server)
    assert.equal(
      (await anonymous(new Request("https://example.test/items/42"))).status,
      401,
    )
    const authenticated = createHTTPHandler(server, {
      authenticate: () => ({ subject: "test" }),
    })
    assert.equal(
      (await authenticated(new Request("https://example.test/items/42")))
        .status,
      403,
    )
    const res = await authenticated(
      new Request("https://example.test/echo", {
        method: "POST",
        body: JSON.stringify({ item }),
      }),
    )
    assert.equal(res.status, 500)
    assert.deepEqual(await res.json(), {
      code: "internal",
      message: "internal server error",
    })
  } finally {
    await server.shutdown()
  }
})
