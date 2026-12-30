# Schema JSON export (version 1)

Use `plug generate -json` to get resolved types, IDs, and hashes
without parsing a schema yourself.

```sh
$ go tool plug generate -json -o greeting.json greeting/schema.plug
```

The output uses UTF-8, two-space indentation, a final newline, and `snake_case` keys.
Empty arrays are `[]`.
Only `type_params` and the kind-specific type expression fields can be absent.
Check `format_version` and `protocol_version` before reading the rest.
Ignore unknown properties in a supported version.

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

For a call hello, send the first 16 bytes of each decoded hash.
Encode IDs as `u32le` (see [schema identity](protocol.md#schema-identity)).

Categories keep source order and fields keep wire order.
HTTP bindings sort by verb, then path.
Permissions, types, methods, constructors, and category members sort by name.
Documentation uses normalized [Go doc syntax](schema.md#documentation-and-linting) without comment markers or a trailing newline.

## Types and fields

| Property        | Type    | Meaning                                        |
| --------------- | ------- | ---------------------------------------------- |
| `name`          | string  | Type name                                      |
| `type_params`   | array   | Type parameter names (omitted when non-generic) |
| `documentation` | string  | Type doc, or `""`                              |
| `kind`          | string  | `"newtype"`, `"record"`, or `"sum"`            |
| `underlying`    | string  | Base scalar for a newtype, `""` otherwise       |
| `error`         | boolean | `true` for declared error types                |
| `constructors`  | array   | Constructor objects (`[]` for a newtype)       |

In a schema with no methods, a constructor with `httpStatus` marks its type as an error type.
Each constructor has `name`, `documentation`, `id`, `fields`, and `http_status`.
An unset status is `0` in JSON and defaults to 400 for [HTTP errors](http.md#responses-and-errors).
Each field has `name`, `documentation`, and `type`.

Every type expression has `kind` and `optional`.
The kind determines the remaining fields.

| Kind | Fields |
| --- | --- |
| `primitive`, `type_param` | `name` |
| `named` | `name`, plus `type_args` for generic types |
| `list` | `element` |
| `map` | `key`, `value` |

For example, `list<User>?` has an optional list and a required element.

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
