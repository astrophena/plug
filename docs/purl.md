# Purl and PlugScript

Purl reads a running server's schema and opens a PlugScript prompt.
Try it with the [greeting service](intro.md).

```sh
$ purl 127.0.0.1:9000
```

Enter a method name to read its docs.
Add parentheses to call it.

```purl
greeting.greet
greeting.greet(name: "Ada")
```

Tab completes methods and arguments without making calls.
Use `:help` to list methods, types, and builtins, or `:help NAME` for details.
Run `purl -help` for endpoints, flags, history, and paging.
Purl cannot call raw methods.

## Expressions

| Value | Example | Access |
| --- | --- | --- |
| List | `[1, 2]` | `xs[0]` |
| Map | `{"a": 1}`, `{1: "one"}` | `m["a"]`, `m[1]` |
| Record | `{name: "Ada"}` | `r.name`, `r["name"]` |
| Timestamp | `now()`, `time("2026-01-02T03:04:05Z")` | |

PlugScript also has strings, booleans, arbitrary-precision integers, floats,
and `nil` (alias `null`).
Use `+ - * / %` for arithmetic, `== != < <= > >=` for comparisons,
and `&& || !` for logic.
Comments start with `//` or span `/* ... */`.

## Bindings and functions

`let` waits until you use the name before evaluating its expression.
The first use caches the result, including errors and cancellations.

```purl
let message = greeting.greet(name: "Ada")
message          // calls the server
message | count  // uses the cached greeting
```

Rebind the name to retry.
Earlier expressions and functions keep the bindings they captured.
Use a function to make a fresh call each time.

```purl
let refresh = () => greeting.greet(name: "Ada")
let double = x => x * 2
let add = (a, b) => a + b
```

Tail calls reuse the current stack frame and can exceed the 256-level nesting limit.
Timeouts and Ctrl-C still apply.

## Pipes and builtins

`x | f(y)` means `f(x, y)`.
Write `x | f` for `f(x)`.
A pipe passes a complete value, with no streaming or automatic pagination.

```purl
let rows = [{name: "Ada", size: 3}, {name: "Bob", size: 5}]
rows | filter(r => r.size > 3) | map(r => r.name) // ["Bob"]
rows | sortBy(r => r.name) | take(1)
rows | map(r => r.size) | sum
rows | count
```

## Call order and batching

**Put writes in separate statements when order matters.**
Purl runs statements in order and stops a script at the first error.
Within an expression, independent calls can run concurrently.
This includes collection entries, operands, function arguments, and iterations of
`map`, `filter`, `sortBy`, `uniqueBy`, and `groupBy`.
Arguments are evaluated before the function runs.
`&&`, `||`, `find`, `any`, and `all` stop at the first deciding value or error,
working left to right.

On servers that support pipelines, Purl can send dependent calls together.
For example, these four calls to the [greeter](../example/greeter/schema.plug)
can run in one round trip.

```purl
let users = greeter.listUsers(limit: 10)
let first = greeter.getUser(id: users[0].id)
let second = greeter.getUser(id: users[1].id)
greeter.saveGreeting(id: first.name, translations: {"en": second.name})
```

The two lookups can run together once the list arrives.
The save needs both results, so either lookup failing skips the save.
Bindings keep the results or errors of calls that ran, even if the batch failed.
The server can omit intermediate values that only later calls need.
Use `-trace` or `:trace` to see dependencies, suppressed replies, and timing.

Purl calls older servers sequentially.
If a connection drops, Purl reconnects before the next call
and checks that the schema still matches.
It never retries a failed call automatically.

## Results and scripts

`_` holds the last successful result.
Use `let saved = _` to keep it.
The prompt shows lists of similar records as tables when they fit.
Use the row number in the `#` column to read a full row, for example `_[0]`.
Long output opens a pager.
Relative timestamps and shortened cells affect only the display.

Save expressions in a file such as `greet.purl`.

```purl
let names = ["Ada", "Bob"]
names | map(name => greeting.greet(name: name))
```

Put flags before the endpoint.
Scripts print without tables or a pager.
Use `-json` for complete JSON with `null` for `nil`, absolute timestamps, and no color.

```sh
$ purl -f greet.purl 127.0.0.1:9000
$ purl -json -f greet.purl 127.0.0.1:9000
```
