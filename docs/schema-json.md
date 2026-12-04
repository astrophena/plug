# Schema JSON export (version 1)

`plug generate -json` exports resolved types, wire IDs, handshake hashes, and formatted schema text so tools and generators do not need to parse `.plug` files or compute identity hashes.

```sh
$ go tool plug generate -json -o greeting.json greeting/schema.plug
```

Output is UTF-8 JSON with two-space indentation, a trailing newline, and `snake_case` keys.
All listed properties are always present (`[]` for empty arrays); `type_params` on types and `name`, `element`, `key`, `value`, and `type_args` on type expressions are conditional.
Check `format_version` and `protocol_version` before reading, and ignore unknown properties within a supported `format_version`.

## Service object

| Property           | Type   | Meaning                                                        |
| ------------------ | ------ | -------------------------------------------------------------- |
| `format_version`   | number | Export format version (`1`)                                    |
| `protocol_version` | number | Wire protocol version (`1`)                                    |
| `package`          | string | Package name                                                   |
| `major`            | number | Schema version (`1`–`65535`)                                   |
| `family`           | string | 64-hex-char family SHA-256 hash                                |
| `fingerprint`      | string | 64-hex-char exact-schema SHA-256 hash                          |
| `source`           | string | Formatted schema text                                          |
| `documentation`    | string | Package doc, or `""`                                           |
| `permissions`      | array  | `{name, documentation}` objects                                |
| `types`            | array  | Named type objects                                             |
| `categories`       | array  | `{name, documentation, types, methods}` objects                |
| `methods`          | array  | Method objects                                                 |

Decode `family` and `fingerprint` to 32 bytes and send the first 16 in a call hello; encode `id` fields as `u32le` (see [schema identity](protocol.md#schema-identity)).
Permissions, types, methods, constructors, and category member lists are sorted by name; HTTP bindings are sorted by verb, then path; categories keep source order; fields keep declaration (wire) order.
Documentation uses normalized [Go doc syntax](schema.md#documentation-and-linting) without comment markers or a trailing newline.

## Types and fields

| Property        | Type    | Meaning                                        |
| --------------- | ------- | ---------------------------------------------- |
| `name`          | string  | Type name                                      |
| `type_params`   | array   | Type parameter names (omitted when non-generic) |
| `documentation` | string  | Type doc, or `""`                              |
| `kind`          | string  | `"newtype"`, `"record"`, or `"sum"`            |
| `underlying`    | string  | Base scalar for a newtype; otherwise `""`      |
| `error`         | boolean | `true` for declared error types                |
| `constructors`  | array   | Constructor objects (`[]` for a newtype)       |

In a schema with no methods, a constructor with `httpStatus` marks its type as an error type.
Each constructor has `name`, `documentation`, `id`, `fields`, and `http_status` (`0` when unset; [HTTP](http.md#responses-and-errors) defaults to 400).
Each field has `name`, `documentation`, and `type`.

Every type expression has `kind` and `optional`:
`"primitive"` and `"type_param"` include `name`; `"named"` includes `name` and optional `type_args`; `"list"` includes `element`; `"map"` includes `key` and `value`.
For example, `list<User>?`:

```json
{
  "kind": "list",
  "element": { "kind": "named", "name": "User", "optional": false },
  "optional": true
}
```

See [value encoding](protocol.md#value-encoding) for wire layout.

## Methods

| Property        | Type    | Meaning                                          |
| --------------- | ------- | ------------------------------------------------ |
| `name`          | string  | Qualified method name                            |
| `documentation` | string  | Method doc, or `""`                              |
| `id`            | number  | Method wire ID                                   |
| `fields`        | array   | Request fields in wire order                     |
| `response`      | object  | Response type expression                         |
| `error`         | string  | Declared error type name, or `""`                |
| `public`        | boolean | Whether the method skips permission checks       |
| `permission`    | string  | Required permission, or `""` for a public method |
| `http`          | array   | `{verb, path}` objects                           |
