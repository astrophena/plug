// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import assert from "node:assert/strict";
import test from "node:test";
import { HTTPClient, OptionalError, Problem, TextError } from "./client.ts";

test("schema fields preserve HTTP error metadata", async () => {
  const details = {
    status: "pending",
    name: 7,
    code: true,
    details: ["reason"],
    stack: "c3RhY2s=",
    cause: "schema cause",
    constructor: "schema constructor",
    message: 42,
    toString: "schema string",
    valueOf: 9,
  };
  const client = new HTTPClient("https://example.test", {
    fetch: () =>
      Promise.resolve(
        Response.json(
          {
            code: "problem",
            message: "transport message",
            details,
          },
          { status: 400 },
        ),
      ),
  });
  await assert.rejects(
    () => client.fail(),
    (err: unknown) => {
      assert.ok(err instanceof Problem);
      assert.equal(err.code, "problem");
      assert.equal(err.name, "Problem");
      assert.equal(err.details.status, "pending");
      assert.equal(err.details.message, 42);
      assert.equal(err.details.constructor, "schema constructor");
      assert.equal(err.details.details[0], "reason");
      assert.equal(err.details.toString, "schema string");
      assert.equal(err.details.valueOf, 9);
      assert.ok(err.toString().includes("transport message"));
      assert.ok(err.message.includes("transport message"));
      return true;
    },
  );
});

test("string messages keep the generated error behavior", () => {
  const err = new TextError({
    message: "schema message",
    value: "field",
  });
  assert.equal(err.message, "schema message");
  assert.equal(err.details.value, "field");

  const override = new TextError(
    { message: "schema message", value: "field" },
    "transport",
  );
  assert.equal(override.message, "transport");

  const optional = new OptionalError({}, "transport");
  assert.equal(optional.message, "transport");
});

test("schema text stays literal", async () => {
  let url = "";
  const client = new HTTPClient("https://example.test", {
    fetch: (input) => {
      url = String(input);
      return Promise.resolve(new Response(null, { status: 204 }));
    },
  });
  await client.get({ id: "a/b" });
  const want = new URL(
    "https://example.test/`+(globalThis.literalExecuted=true)+`/${text}/\\/a%2Fb",
  ).toString();
  assert.equal(url, want);
  assert.equal("literalExecuted" in globalThis, false);
});

test("wildcard paths", async () => {
  for (
    const [path, want] of [
      [undefined, ""],
      ["", ""],
      ["docs/a file%?.txt", "docs/a%20file%25%3F.txt"],
      ["日本語/資料.txt", "%E6%97%A5%E6%9C%AC%E8%AA%9E/%E8%B3%87%E6%96%99.txt"],
    ] as const
  ) {
    const client = new HTTPClient("https://example.test", {
      fetch: (input) => {
        const url = new URL(String(input));
        const expected = "/repos/group%2Fnested%2Frepo/contents/" + want;
        assert.equal(url.pathname, expected);
        assert.equal(url.searchParams.get("rev"), "feature/a");
        assert.equal(url.searchParams.has("path"), false);
        return Promise.resolve(new Response(null, { status: 204 }));
      },
    });
    await client.browse({
      repository: "group/nested/repo",
      path,
      rev: "feature/a",
    });
  }
});
