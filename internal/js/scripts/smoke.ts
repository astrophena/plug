// © 2027 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

import { Client, HTTPTransport } from "@astrophena/plug/client"
import { connect, createHandler, upgrade } from "@astrophena/plug/cloudflare"
import { connection } from "@astrophena/plug/node"
import {
  base64,
  decode,
  defaultLimits,
  encode,
  string,
  unbase64,
  zstd,
} from "@astrophena/plug/runtime"
import { createHTTPHandler, Server } from "@astrophena/plug/server"

const wire = encode(string, "ok", defaultLimits)
if (decode(string, wire, defaultLimits) !== "ok") {
  throw new Error("codec round-trip failed")
}
const sample = Uint8Array.of(0, 1, 255, 128)
if (base64(unbase64(base64(sample))) !== "AAH/gA==") {
  throw new Error("base64 round-trip failed")
}

void [
  zstd,
  Client,
  HTTPTransport,
  Server,
  createHTTPHandler,
  connection,
  connect,
  upgrade,
  createHandler,
]
