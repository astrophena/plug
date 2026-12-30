# Schema specification

A `.plug` file declares a service's package, version, permissions, types, methods, and HTTP bindings.
Field order determines the [wire encoding](protocol.md).
Declaration order determines category membership.
For tooling, use the [JSON export](schema-json.md).

## Package

Start each file with its package name and optional version.

```plug
// directory describes a user directory.
package directory version 1
```

The version is a positive 16-bit decimal integer (default `1`).
The package and version identify a compatibility family.
Bump the version for breaking changes.

## Names

Names use ASCII letters, digits, and `_`, starting with a letter or `_`.
`_` and Go keywords are invalid.
Method and permission names have two parts separated by `.` with no whitespace (`directory.getUser`, `user.read`).
Referenced types and permissions must be declared.

`http`, `httpStatus`, `list`, `map`, `package`, `permission`, `public`, `requires`, `throws`, `type`, `use`, and `version`
are reserved in declarations and fields.
Package names may use any of these except Go keywords.

`plug` checks Go names even when generating TypeScript or JSON.
It splits names at `_` and `.` and preserves common initialisms
(`user_id` → `UserID`, `directory.getUser` → `GetUser`).
Generated names must be unique in their Go scope.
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

`void` and `raw` are valid only as non-optional method responses.
Raw methods cannot have HTTP bindings.

### Lists, maps, and optional values

`list<T>` is an ordered list of `T`.
Lists can nest.
Only the list itself can be optional (`list<T>?`).

`map<K, V>` maps keys of type `K` to values of type `V`.
`K` must be `string`, `i32`, `i64`, `u32`, `u64`, a newtype of one, or a type parameter instantiated with one.
Only the map itself can be optional (`map<K, V>?`).

Put optional fields (`T?`) last in each constructor and request.
Older peers can then skip any optional fields you append.

```plug
labels: list<string>
tags: map<string, string>
email: string?
```

### Newtypes

A newtype gives a scalar its own type.
Its base must be `bool`, `bytes`, `f64`, `i32`, `i64`, `string`, `u32`, or `u64`.

```plug
// UserID identifies a user.
type UserID = i64
```

Type names cannot shadow primitives.

### Records, sums, and type parameters

A constructor lists fields and a result type.
A record has one constructor.
A sum has two or more.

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

Declare type parameters on the result type and any matching `type` declaration.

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

All constructors of a type must declare the same parameters in the same order.
Each parameter must appear in at least one constructor's fields.
Type arguments cannot be optional (`Page<User?>` is invalid).
Declared `throws` error types cannot have type parameters.
Go bindings use generics, for example `Page[T any]` and `Dict[K comparable, V any]`.

Use `type Role` to document a result type without changing its encoding.
Each type needs at least one constructor.
Constructor names must be unique across the schema,
and field names within their constructor or request.
Types cannot refer to themselves, even indirectly.

## Imports

Use relative paths to import types and constructors from another `.plug` file.
Methods, permissions, and categories stay in that file.

```plug
use "../common/pagination.plug"::{Cursor, Page}
use "../common/errors.plug"::{notFound, invalidArgument}
use "../common/types.plug"::*
```

Import a result type to get all its constructors.
Import a constructor to get just that constructor and its result type.
Local `type` declarations take precedence over imported documentation.
Both forms include all types needed by the imported fields.
You can add constructors to an imported sum.

Generated bindings and inspection output include the resolved declarations.
In files without methods, `plug lint` skips unused-type warnings.

## Permissions and methods

Declare each permission that a method requires.

```plug
// user.read allows callers to read users.
permission user.read
```

After the request fields and response type, a method can declare errors,
restrict access, and define HTTP routes.

```plug
// directory.getUser returns the requested user.
directory.getUser
  id: UserID
-> User
  throws LookupError
  requires user.read
  http GET "/v1/users/{id}"
```

Methods default to `public`, which skips authorization.
Transport authentication still applies.
Use `requires P` to restrict a method to callers with permission `P`.

A method may have several [HTTP bindings](http.md).
The server exposes all of them.
Generated clients use the first binding after sorting by verb, then path.
Changing a binding changes the fingerprint but leaves the method ID and native encoding alone.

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
Comments are optional.
`plug lint` and `plug pre-commit` flag missing comments and unused declarations.
Start comments with the declaration name when it fits (`users.get returns ...` becomes `Get returns ...` in Go).

Inspection and JSON export return formatted source with normalized comments and sorted declarations.
The [fingerprint](protocol.md#schema-identity) excludes docs and categories.

[Go doc comment syntax]: https://go.dev/doc/comment

## Compatible evolution

Check whether a newer schema can replace an older one in the same package and version.

```sh
$ go tool plug check old.plug new.plug
```

You can add methods, types, permissions, and HTTP bindings.
You can add constructors to a sum, but a record must stay a record.
Append only optional fields to requests, records, sums, and declared errors.
Keep existing field names, types, and order.

Keep response and error types, access rules, HTTP bindings, newtype bases,
constructors, permissions, and error HTTP statuses.
A new binding that sorts first changes the route newly generated clients use.
Documentation and categories can change freely.

Older peers skip unknown optional fields and preserve unknown sum constructors.
Calling a method an older server lacks returns `Unimplemented`.
The default handshake checks only the family hash.
Strict matching also checks the fingerprint and rejects additive changes.

Breaking changes need a new package version.
See [example/greeter/schema.plug](../example/greeter/schema.plug) for a full example.

## Syntax

Whitespace separates tokens.
Semicolons after declarations are optional.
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
