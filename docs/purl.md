# Purl and PlugScript

Purl inspects a running Plug server and calls its methods.
PlugScript is the expression language used at the prompt and in `.purl` scripts.

```sh
$ purl 127.0.0.1:9000
```

Enter a method name to read its docs, or add named arguments to call it:

```purl
greeting.greet
greeting.greet(name: "Ada")
```

Tab completes methods and arguments without making calls.
Use `:help` for methods, types, and builtins; `purl -help` lists endpoints, flags, paging, and history settings.
Raw methods are not supported.

After a lost connection, Purl reconnects before the next call if the server's schema still matches.
Failed calls are never retried automatically.

## Expressions

PlugScript has strings (`"hello"`), booleans, arbitrary-precision integers, floats, timestamps (`time("2026-01-02T03:04:05Z")`, `now()`), `nil` (alias `null`), lists (`[1, 2]`), maps (`{"a": 1}`, `{1: "one"}`), and records (`{name: "Ada"}`).
Index lists from 0 (`xs[0]`), maps by key (`m["a"]`, `m[1]`), and read record fields with `.name` or `["name"]`.
Arithmetic (`+ - * / %`), comparisons (`== != < <= > >=`), short-circuiting booleans (`&& || !`), and `//` or `/* ... */` comments work as usual.

## Bindings and functions

`let` binds a lazy expression: the first use evaluates it and caches the result (or error, including cancellation):

```purl
let message = greeting.greet(name: "Ada")
message
message | count
```

Rebind the name to retry; rebinding does not affect earlier bindings that captured the previous value.

When connected to a server that supports Plug Pipelines,
Purl automatically pipelines dependent calls through lazy `let` bindings, nested calls, lambdas, and list operations (`map`, `filter`, `sortBy`, `uniqueBy`, `groupBy`) into a single network round trip:

```purl
let users = greeter.listUsers(limit: 10)
let first = greeter.getUser(id: users[0].id)
let second = greeter.getUser(id: users[1].id)
greeter.saveGreeting(id: first.name, translations: {"en": second.name})
```

All four RPC calls above execute in one round trip:
`first` and `second` run concurrently on the server once `users` returns,
and `users`, `first`, and `second` are cached in their bindings for later use.
Anonymous intermediate calls suppress their response payloads on the wire when only downstream steps need them.
Against older servers without Plug Pipelines, Purl falls back to sequential calls automatically.

Evaluation order follows these rules:

- Separate statements execute strictly sequentially; scripts stop at the first error.
- Dependent calls execute strictly after their upstream dependencies; if an upstream call fails, downstream calls do not run.
- Short-circuiting operations (`&&`, `||`, `find`, `any`, `all`) evaluate strictly left-to-right and stop at the first deciding value or error.
- Independent sibling calls within a single expression (such as elements of a list, map, or record, operands of `+` or `==`, arguments to a call, or iterations of `map`, `filter`, `sortBy`, `uniqueBy`, and `groupBy`) may execute concurrently in one pipeline batch.
  If mutating calls must run in a specific order or stop on an earlier error, place them in separate statements or guard them with `&&`.
- When a batched expression fails, any lazy `let` bindings whose steps already ran in that batch cache their results or errors.

Use `-trace` on the command line or `:trace` in the REPL to inspect network requests, pipelined call counts, dependencies, suppressed responses, and round-trip latency after every RPC statement.

Use `=>` functions when each call should run fresh:

```purl
let refresh = () => greeting.greet(name: "Ada")
let double = x => x * 2
let add = (a, b) => a + b
```

Functions capture their defining scope.
Tail calls reuse the evaluator stack and can exceed the 256-level nesting limit (timeouts and Ctrl-C still apply).

## Pipelines and builtins

`x | f(y)` means `f(x, y)`; omit parentheses when there are no extra arguments:

```purl
let rows = [{name: "Ada", size: 3}, {name: "Bob", size: 5}]
rows | filter(r => r.size > 3) | map(r => r.name) // ["Bob"]
rows | sortBy(r => r.name) | take(1)
rows | map(r => r.size) | sum
rows | count
```

Arguments are evaluated before the function runs.
Pipelines pass complete values; they do not stream or paginate.
Use `:help NAME` for a builtin's arguments and behavior.

## Results and scripts

`_` holds the last successful result (`let saved = _` keeps it before the next command replaces it).

At the prompt, lists of similarly shaped records render as tables (with a `#` index column) when they fit;
long cells may be truncated, so use `_[0]` or a saved variable for the full value.
Long output uses a pager, and timestamps show relative times; display formatting never changes underlying values.

Save expressions in a `.purl` file and run with flags before the endpoint:

```purl
let names = ["Ada", "Bob"]
names | map(name => greeting.greet(name: name))
```

```sh
$ purl -f greet.purl 127.0.0.1:9000
$ purl -json -f greet.purl 127.0.0.1:9000
```

Scripts stop at the first error and print without tables or a pager.
`-json` prints complete JSON with `null` for `nil` and no colors or relative times.
