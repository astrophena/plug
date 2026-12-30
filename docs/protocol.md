# Plug protocol (version 1)

Plug runs over a reliable, ordered byte stream such as a Unix or TCP socket.
The application handles encryption, credentials, retries, discovery, and pooling.
Version 1 has no framed streaming or server push.
See the [schema](schema.md) for declarations, the [JSON export](schema-json.md)
for IDs and hashes, and [HTTP](http.md) for JSON routes.

## Notation

| Type       | Encoding                                                 |
| ---------- | -------------------------------------------------------- |
| `u8`       | Unsigned byte                                            |
| `u32le`    | Four-byte unsigned integer, least-significant byte first |
| `uvarint`  | Unsigned base-128 LEB128 integer, up to 64 bits          |
| `varint`   | Signed integer ZigZag-encoded to `uvarint`               |
| `bytes[n]` | Exactly `n` bytes                                        |

Lengths count bytes.
Fields have no padding.
Encoders emit shortest-form `uvarint` (`0` → `00`, `127` → `7f`, `128` → `80 01`),
and decoders must reject truncation and overflow (at most 10 bytes, tenth byte `00` or `01`).
ZigZag maps `n ≥ 0` to `2n` and `n < 0` to `-2n-1` (`0`, `-1`, `1` → `00`, `01`, `02`) without signed overflow.

Request IDs are 64-bit unsigned integers.
String and byte lengths, list and map counts, and record and sum body lengths are `u32` values encoded as `uvarint`.
Receivers may enforce smaller limits.

## Schema identity

All identity text is UTF-8 with single ASCII spaces.
Type expressions have no spaces (`User`, `list<User>`, `map<string,User>`, `Page<User>`, `string?`) and keep named types unexpanded.
Parameterized constructors include their type parameter list on the result type (`pkg.page items:list<T> = Page<T>`).

### Compatibility family

SHA-256 of `package name || 0x00 || decimal version` (no leading zeros, no trailing newline).

### Constructor and method IDs

IDs use IEEE CRC-32 (`0x04c11db7`, reflected `0xedb88320`, init and final XOR `0xffffffff`).
Hash one line per declaration without a trailing newline.

- For a constructor, start with `PACKAGE.CONSTRUCTOR`, append ` name:TYPE` for each required field in order, then ` = RESULT`.
- For a method, start with `GROUP.METHOD`, append the required fields, then ` -> RESPONSE` and any ` throws ERROR`.

```text
directory.user id:UserID name:string = User
directory.getUser id:UserID -> User throws LookupError
greeting.greet name:string -> string
```

Optional fields, access rules, HTTP bindings, and HTTP statuses are excluded.
Any ID collision makes the schema invalid.

### Exact fingerprint

| Declaration | Identity text                                                                    |
| ----------- | -------------------------------------------------------------------------------- |
| Package     | `package PACKAGE version VERSION`                                                |
| Permission  | `permission GROUP.NAME`                                                          |
| Newtype     | `type PACKAGE.NAME = SCALAR`                                                     |
| Constructor | Constructor ID text, with all fields and any nonzero ` httpStatus STATUS`        |
| Method      | Method ID text, with all fields, an access clause, and sorted HTTP clauses       |

For methods, append ` public` (default) or ` requires GROUP.PERMISSION` after any `throws` clause,
then each ` http VERB "PATH"` sorted by verb, then unquoted path.
Paths are quoted like Go's `strconv.Quote` (printable UTF-8 literal, `"` / `\` and ASCII controls escaped, lowercase hex).
Version and status numbers use decimal without leading zeros.

Keep the package line first, sort all other lines by UTF-8 bytes, join with LF (`0a`), and hash with SHA-256 (no trailing newline).
Omit documentation, categories, and `type Name` declarations.
Call handshakes send the first 16 bytes of each hash.
Inspection and JSON export carry all 32 bytes.

## Connection handshake

Every connection begins with a client hello and a server hello.

### Client hello

The client sends 38 bytes to open a call connection.

| Offset | Size | Field                                   |
| -----: | ---: | --------------------------------------- |
| 0      | 4    | ASCII `PLUG`                            |
| 4      | 1    | Wire version (`1`)                      |
| 5      | 1    | Flags                                   |
| 6      | 16   | Compatibility-family SHA-256 prefix     |
| 22     | 16   | Exact-schema SHA-256 fingerprint prefix |

| Flag bit | Request |
| ---: | --- |
| 0 | Schema inspection |
| 1 | Exact schema match |
| 2 | Zstandard compression |
| 3 | Pipelines |

All other bits must be zero.
Call hellos clear bit 0.
Inspection hellos are 6 bytes long (no hash prefixes) with bit 0 set and bits 1, 2, and 3 clear.

### Server hello

The first byte of the reply gives the status.

| Status | Name                     | Meaning                             |
| -----: | ------------------------ | ----------------------------------- |
| 0      | `OK`                     | Accepted                            |
| 1      | `UnsupportedVersion`     | Wire version unsupported            |
| 2      | `SchemaMismatch`         | Schema did not match                |
| 3      | `UnsupportedCompression` | Zstandard unavailable or disallowed |

An `OK` reply to a call hello ends after this byte and framing begins immediately.
For inspection and rejected calls, the server appends its description and closes the connection.

```text
status:u8 version:u8 family:bytes[32] fingerprint:bytes[32]
source_length:uvarint source:bytes[source_length]
```

`version` is the server's wire version.
`source` is the formatted UTF-8 schema (at most 16 MiB).
Malformed hellos (bad magic or reserved flags) may be closed without a reply.
Transport authentication applies to both call and inspection connections.

For calls, the server compares the 16-byte family prefixes.
If either peer requests an exact match, it also compares the fingerprint prefixes.
A mismatch returns `SchemaMismatch`.
A shared family alone does not guarantee [compatibility](schema.md#compatible-evolution).
If the client sets bit 2, the server must enable Zstandard or return `UnsupportedCompression`.

## Frames

```text
+-------------+------+------------+---------------+---------+
| frame size  | kind | request ID | optional code | payload |
|  uvarint    |  u8  |  uvarint   | 0, 1, or 4 B  |         |
+-------------+------+------------+---------------+---------+
              \________ frame size bytes _________/
```

`frame size` counts all bytes after the prefix.
Receivers must reject frames above their configured limit.

| Kind | Name               | Direction        | Code                | Payload          |
| ---: | ------------------ | ---------------- | ------------------- | ---------------- |
| 1    | `Request`          | Client to server | Method `u32le`      | Request fields   |
| 2    | `Response`         | Server to client | None                | Response value   |
| 3    | `ApplicationError` | Server to client | Constructor `u32le` | Error fields     |
| 4    | `ProtocolError`    | Server to client | Protocol error `u8` | UTF-8 message    |
| 5    | `Cancel`           | Client to server | None                | Empty            |
| 6    | `Pipeline`         | Client to server | None                | Pipeline program |

Peers must not send a kind in the wrong direction, and `Cancel` must have an empty payload.
The low 7 bits of `kind` select the frame kind.
Bit 7 marks a compressed payload and requires negotiated compression.

Request ID 0 is reserved.
Active calls must have distinct nonzero IDs.
Write whole frames without interleaving their bytes.
Replies can arrive out of order.
Each call decodes the request, authorizes it when required, runs the handler, and replies with `Response`, `ApplicationError`, or `ProtocolError`.

A client abandoning a call should send `Cancel`.
The server ignores unknown or finished IDs.
For an active call, it asks the handler to stop and suppresses the reply,
even if the client reuses the ID.
The handler keeps its concurrency slot until it returns.

### Compression

Compress only the payload, leaving `kind`, `request ID`, and `code` unchanged.

```text
decoded_size:uvarint zstandard_data
```

`decoded_size` must be positive and match the decompressed length.
Zstandard data must follow [RFC 8878] with a window of at most 1 MiB, independent per frame.
Senders may leave any payload uncompressed.
Receivers must reject invalid compressed data, size mismatches, or compressed/decompressed frames above their limit.

### Pipelines

A pipeline sends several calls in one frame.
Each step can use results from earlier steps.
The client must negotiate bit 3 in the call hello before sending a `Pipeline` frame.
Older servers close the connection on unknown flags.
If support is unknown, request bit 3 only if you can reconnect without it.

Raw methods cannot run in a pipeline.
The frame's request ID identifies the whole pipeline for cancellation.
The payload lists steps in order, starting at index 0.

```text
step_count:uvarint
repeat step_count times (step i = 0 .. step_count-1):
  step_request_id:uvarint  method_id:u32le  flags:u8  op_count:uvarint
  repeat op_count times:
    op_kind:u8  op_body
```

Each step needs a nonzero request ID distinct from the pipeline ID,
other steps, and active calls.
Set bit 0 of a step's flags to omit its success payload.
The server still sends an empty `Response` and keeps the value for later steps.
All other bits must be zero.

The server builds each request from these operations.

| Op  | Name          | Body                                                               |
| --: | ------------- | ------------------------------------------------------------------ |
| 1   | `Literal`     | `len:uvarint bytes[len]`                                           |
| 2   | `Splice`      | `source_step:uvarint path_len:uvarint path_seg* expect_type:string` |
| 3   | `BeginLength` | Empty (starts a length-delimited record or sum body)               |
| 4   | `EndLength`   | Empty (patches the innermost `BeginLength` prefix)                 |

`source_step` must be less than the current step index `i`.
`expect_type` uses [schema identity](#schema-identity) syntax, for example `map<string,User>`.
The server uses its schema to follow each `path_seg` in the encoded response.

| Segment | Name     | Body                                   |
| ------: | -------- | -------------------------------------- |
| 1       | `Field`  | `name:string` (record or sum field)    |
| 2       | `Index`  | `index:uvarint` (zero-based list slot) |
| 3       | `MapKey` | `len:uvarint key:bytes[len]`           |

Independent steps can run concurrently up to the connection's call limit.
The server replies to each step under its own ID with `Response`,
`ApplicationError`, or `ProtocolError`.

Receivers limit steps, operations across all steps, concurrent pipelines,
and bytes held for later steps.
Release a result once its reply is written and all consumers have built their requests.
If keeping a result would exceed the byte limit, send its reply anyway
and fail its direct dependents with `Pipeline` (6).

A failed splice returns `Pipeline` (6) and leaves the connection open.
Examples include a missing field or key, an out-of-range index,
an absent required value, and a type mismatch.
A step that depends on a failed step returns `DependencyFailed` (7) without running.

Cancel the pipeline ID to cancel all pending and running steps atomically
and suppress their remaining replies.
Cancel a step ID to suppress just that step's reply and stop its work.
Its dependents return `DependencyFailed` (7).
Independent steps continue.

### Wire example

The [greeting service](intro.md) declares `greeting.greet name:string -> string`.

```text
family       e8a2564c6385458545099556c056eca38a8848cf59e4b774c49ace47c9ce7465
fingerprint  92f3c0f69028f948ec0909cf1d337f8bcc2596a132dd3af383e7412443e37adf
method ID    54dee25b
```

The client sends a call hello with all flags clear.

```text
50 4c 55 47 01 00
e8 a2 56 4c 63 85 45 85 45 09 95 56 c0 56 ec a3
92 f3 c0 f6 90 28 f9 48 ec 09 09 cf 1d 33 7f 8b
```

Request 1 calls `greeting.greet(name: "Ada")` and receives `"Hello, Ada!"`.

```text
0a 01 01 5b e2 de 54 03 41 64 61
|  |  |  \_________/ |  \______/
|  |  |    method    |    Ada
|  |  |              +-- string byte length 3
|  |  +----------------- request ID 1
|  +-------------------- Request
+----------------------- 10 body bytes

0e 02 01 0b 48 65 6c 6c 6f 2c 20 41 64 61 21
|  |  |  |  \______________________________/
|  |  |  |             Hello, Ada!
|  |  |  +-- string byte length 11
|  |  +----- request ID 1
|  +-------- Response
+----------- 14 body bytes
```

## Value encoding

| Value        | Encoding                                                   |
| ------------ | ---------------------------------------------------------- |
| `bool`       | `00` (false) or `01` (true)                                |
| `i32`, `i64` | ZigZag `varint`                                            |
| `u32`, `u64` | `uvarint`                                                  |
| `f64`        | Eight-byte IEEE 754 binary64, little-endian                |
| `string`     | Byte length as `uvarint`, then valid UTF-8                 |
| `bytes`      | Byte length as `uvarint`, then bytes                       |
| `time`       | Signed Unix seconds (`varint`), then nanoseconds (`uvarint`, `0`–`999999999`), UTC |
| `void`       | Empty                                                      |
| `T?`         | Boolean presence byte, then `T` when present               |
| `list<T>`    | Element count as `uvarint`, then each element              |
| `map<K, V>`  | Entry count as `uvarint`, then each `K` and `V` pair (duplicate keys are invalid) |
| Newtype      | Underlying scalar                                          |
| Record       | Body length as `uvarint`, then fields                      |
| Sum          | Constructor `u32le`, body length as `uvarint`, then fields |

Integers must fit their declared ranges.
For records and sums, body length counts only the encoded fields.
Requests and declared errors encode fields directly without a body-length prefix because the frame already carries the ID and payload boundary.

Fields follow declaration order.
Encoders may omit absent trailing optional fields, but must emit `00` for an absent field followed by a present one.
Decoders must treat a missing optional tail as absent.
Skip unknown trailing bytes at the end of a request, record, sum, or declared error.
Reject trailing bytes anywhere else.
Unknown sum constructors (including sum errors) must keep their ID and raw body so older peers can round-trip values from newer schemas.
Decoders must reject truncation, invalid booleans, invalid UTF-8, integer overflow, and values above local limits.

## Errors

| Code | Name               | Meaning                                              |
| ---: | ------------------ | ---------------------------------------------------- |
| 1    | `BadRequest`       | Request did not match the schema                     |
| 2    | `Internal`         | Server could not complete the call                   |
| 3    | `Unauthenticated`  | Method requires a principal                          |
| 4    | `PermissionDenied` | Principal is not permitted                           |
| 5    | `Unimplemented`    | Method ID is unknown                                 |
| 6    | `Pipeline`         | Pipeline splice or path extraction failed at runtime |
| 7    | `DependencyFailed` | Step skipped because a dependency failed             |

Unknown methods, `Pipeline`, and `DependencyFailed` return without closing the connection.
Declared handler errors return `ApplicationError`.
Other handler errors and panics return `Internal`.
When a malformed request can be identified, the server sends `BadRequest` before closing the connection.
Peers must close on invalid framing, invalid responses, or I/O errors, failing all active calls.

## Raw connection takeover

Call a raw method on a fresh connection and send no other requests.

```text
Client                                      Server
  |---- Request(raw method, request ID) ----->|
  |                                           | decode, authorize, set up
  |<--- empty Response with same request ID --|
  |                                           |
  |<========== application bytes ===========>|
```

Before accepting, the server may return a declared or protocol error.
After the empty `Response`, both peers exchange raw bytes without framing or compression until the stream closes.

## WebSocket transport

WebSocket carries the full Plug stream (handshake, frames, and raw takeover) in concatenated binary messages.
Plug frames may span messages or share a message.
Reject text messages and keep ping/pong frames outside the Plug stream.
Raw stream readers over WebSocket must keep reading so ping/pong control frames are handled.

For native HTTP Upgrade, send an HTTP/1.1 `GET` with `Connection: Upgrade` and `Upgrade: plug`.
The server replies with `101 Switching Protocols` and the same headers, then runs Plug on the upgraded connection.
See [HTTP](http.md#native-plug-over-http) for Go usage.

[RFC 8878]: https://www.rfc-editor.org/rfc/rfc8878.html
