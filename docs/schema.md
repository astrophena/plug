# Schema specification

A `.plug` file declares a service's package, version, permissions, types, methods, and HTTP bindings.
Field order determines wire encoding; declaration order determines category membership.
Other source ordering does not affect the schema fingerprint.
See [protocol.md](protocol.md) for wire encoding and identity, and [schema-json.md](schema-json.md) for JSON export.

## Package

The package declaration comes first:

```plug
// directory describes a user directory.
package directory version 1
```

The version is a positive 16-bit decimal integer (default `1`).
Package and version identify a compatibility family; a breaking change needs a new version.

## Names

Names use ASCII letters, digits, and `_`, starting with a letter or `_`.
`_` and Go keywords are invalid.
Method and permission names have two parts separated by `.` with no whitespace (`directory.getUser`, `user.read`).
Referenced types and permissions must be declared.

`http`, `httpStatus`, `list`, `map`, `package`, `permission`, `public`, `requires`, `throws`, `type`, `use`, and `version`
are reserved in declarations and fields (package names may still use them).

`plug` validates Go binding names for every schema (including TypeScript and JSON output):
names split at `_` and `.`, preserve common initialisms (`user_id` → `UserID`, `directory.getUser` → `GetUser`),
and cannot collide within their Go scope or with generated package symbols.
If the schema has an HTTP binding, a sum constructor field cannot generate the Go name `MarshalJSON`.
Go names do not affect the wire format.

## Types

### Primitives

| Type     | Meaning                 |
| -------- | ----------------------- |
| `bool`   | Boolean                 |
| `bytes`  | Byte sequence           |
| `f64`    | IEEE 754 binary64       |
| `i32`    | Signed 32-bit integer   |
| `i64`    | Signed 64-bit integer   |
| `u32`    | Unsigned 32-bit integer |
| `u64`    | Unsigned 64-bit integer |
| `string` | UTF-8 string            |
| `time`   | UTC instant             |
| `void`   | No response value       |
| `raw`    | Connection takeover     |

`void` and `raw` are valid only as non-optional method responses; `raw` methods cannot have HTTP bindings.

### Lists, maps, and optional values

`list<T>` is an ordered list of `T`.
Lists may be nested, but elements cannot be optional; use `list<T>?` for an optional list.

`map<K, V>` maps keys of type `K` to values of type `V`.
`K` must be `string`, `i32`, `i64`, `u32`, `u64`, a newtype of one, or a type parameter instantiated with one.
Keys and values cannot be optional; use `map<K, V>?` for an optional map.

`T?` is an optional value.
Required fields must precede optional fields in every constructor and request so newer schemas can append optional fields that older peers ignore.

```plug
labels: list<string>
tags: map<string, string>
email: string?
```

### Newtypes

A newtype wraps a scalar primitive (`bool`, `bytes`, `f64`, `i32`, `i64`, `string`, `u32`, or `u64`; `time` is not allowed as a newtype base) as a distinct type:

```plug
// UserID identifies a user.
type UserID = i64
```

Type names cannot shadow primitives.

### Records, sums, and type parameters

A constructor lists fields and a result type.
One constructor for a result type defines a record; two or more define a sum:

```plug
// user describes a user.
user
  id: UserID
  name: string
= User

// Role is a user's access role.
type Role

admin level: u32 = Role
guest = Role
```

Records and sums may declare one or more type parameters on the result type (and matching optional `type` declaration):

```plug
// page holds a page of items and an optional cursor.
page
  items: list<T>
  next: Cursor?
= Page<T>

// Result holds a value or an error detail.
type Result<T, E>

ok value: T = Result<T, E>
err detail: E = Result<T, E>
```

All constructors of a parameterized type must declare the same type parameter list, every parameter must be referenced by at least one constructor, and type arguments cannot be optional (`Page<User?>` is invalid).
Declared `throws` error types cannot have type parameters.
In Go, parameterized types generate Go generic types (`Page[T any]`, `Dict[K comparable, V any]`).

An optional `type Role` declaration documents the result type, requires at least one constructor, and does not affect encoding.
Constructor names are unique across the schema; field names are unique within their constructor or request.
Recursive types (direct or indirect) are not allowed.

## Imports

`use` imports types and constructors (never methods, permissions, or categories) from another `.plug` file using a relative path:

```plug
use "../common/pagination.plug"::{Cursor, Page}
use "../common/errors.plug"::{notFound, invalidArgument}
use "../common/types.plug"::*
```

Importing a result type pulls in its `type` declaration (unless declared locally) and all its constructors; importing an individual constructor pulls in that constructor and its result type.
Referenced types are imported transitively, and the importing schema may add local constructors to an imported sum type.
Imports are flattened into the importing schema so generated bindings and remote inspection remain self-contained.
Type-only shared schemas (with no methods) skip unused-type warnings in `plug lint`.

## Permissions and methods

A permission declares a name that restricted methods may require:

```plug
// user.read allows callers to read users.
permission user.read
```

A method lists request fields, a response type, and optional error, access, and HTTP clauses:

```plug
// directory.getUser returns the requested user.
directory.getUser
  id: UserID
-> User
  throws LookupError
  requires user.read
  http GET "/v1/users/{id}"
```

Methods without an access clause are `public` (skip authorization, though transport authentication may still reject the connection).
`requires P` requires a caller authorized for `P`.

A method may declare multiple `http` bindings (see [HTTP](http.md)): servers expose all of them, and generated HTTP clients pick the first sorted by verb, then path.
HTTP clauses affect the schema fingerprint, not method IDs or native encoding.

`throws` names a record or sum that cannot also be used in fields or successful responses.
Only error constructors may declare `httpStatus` (400 through 599).
In a schema with no methods, `httpStatus` on a constructor marks its type as an error type.

```plug
// notFound indicates that the user does not exist.
notFound id: UserID = LookupError httpStatus 404
```

Declared errors are separate from protocol errors (authentication, authorization, decoding, or internal failures).

## Categories

A category groups the types and methods introduced after it and before the next category.

```plug
// Users groups user operations.
category "Users"
```

Categories organize documentation and do not affect IDs or fingerprints.
Names must be nonempty with no surrounding whitespace.
Each category must contain at least one type or method.
A type belongs to a category if any of its declarations or an explicit import places it there.
Each type can belong to at most one category.
Formatted schema source groups all declarations of a categorized type together.
Methods before the first category and types with no category assignment are uncategorized.

## Documentation and linting

Comments use [Go doc comment syntax], normalized by `go/doc/comment`.
Exact references like `[User]` and `[users.get]` link to declarations in the browser and Markdown output (URL definitions take precedence).
Documentation is optional in the language; `plug lint` and `plug pre-commit` flag missing comments and unused declarations.
Start comments with the declaration name when it fits (`users.get returns ...` becomes `Get returns ...` in Go).

Inspection and JSON export return formatted schema source with normalized comments and sorted declarations;
the fingerprint uses the separate [identity text](protocol.md#schema-identity), which excludes docs and categories.

[Go doc comment syntax]: https://go.dev/doc/comment

## Compatible evolution

Compatibility is directional: a new schema is an additive replacement for an old schema in the same package and version.

A compatible update may:

- add methods, types, permissions, categories, and HTTP bindings;
- add a constructor to an existing sum; and
- append optional fields to requests, records, sums, and declared errors.

A compatible update keeps existing fields in the same order with the same names and types.
It preserves method response types, error types, access rules, and existing HTTP bindings.
It also preserves newtype bases, constructors, permissions, and error HTTP statuses.
A record must stay a record, and new fields must be optional.
Adding a binding that sorts first changes the route chosen by newly generated HTTP clients.
Documentation and categories can change without affecting wire identity.

Older clients can keep calling existing methods on a newer server; calling a method an older server lacks returns `Unimplemented`.
Unknown sum constructors and optional tails let older peers read extended values.
The default handshake checks only the family hash; strict matching also checks the fingerprint and rejects additive changes.

```sh
$ go tool plug check old.plug new.plug
```

Breaking changes need a new package version.
See [example/greeter/schema.plug](../example/greeter/schema.plug) for a full example.

## Syntax

Whitespace separates tokens and is otherwise insignificant; semicolons after declarations are optional.
Consecutive `//` comments attach to the following declaration or field.
Strings use Go double-quoted syntax without unescaped newlines.

```ebnf
Schema          = Documentation PackageDecl {Documentation Declaration} .
PackageDecl     = 'package' name ['version' number] [';'] .
Declaration     = UseDecl | PermissionDecl | NewtypeDecl | TypeDecl | ConstructorDecl | CategoryDecl | MethodDecl .
UseDecl         = 'use' string '::' ( '*' | name | '{' name { ',' name } [ ',' ] '}' ) [';'] .
PermissionDecl  = 'permission' qualifiedName [';'] .
NewtypeDecl     = 'type' name '=' scalar [';'] .
TypeDecl        = 'type' name [ TypeParamList ] [';'] .
TypeParamList   = '<' name { ',' name } '>' .
CategoryDecl    = 'category' string [';'] .
ConstructorDecl = name {Documentation Field} '=' name [ TypeParamList ] ['httpStatus' number] [';'] .
MethodDecl      = qualifiedName {Documentation Field} '->' Type ['throws' name] {MethodClause} [';'] .
MethodClause    = 'public' | 'requires' qualifiedName | 'http' httpVerb string .
Field           = name ':' Type .
Type            = (scalar | name [ '<' Type { ',' Type } '>' ] | 'list' '<' Type '>' | 'map' '<' Type ',' Type '>') ['?'] .
httpVerb        = 'DELETE' | 'GET' | 'PATCH' | 'POST' | 'PUT' .
```

A method has at most one access clause. `throws` comes before `public`, `requires`, and `http` clauses.
