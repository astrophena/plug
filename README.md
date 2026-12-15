# Plug

<p align="center">
  <img alt="Achtung!" src=".github/achtung.webp" width="200"/>
</p>

> [!WARNING]
>
> This is unstable code for personal use, subject to change without notice and
> may gain or lose functionality at any time.
>
> This is just a project built for fun and experimentation inside my homelab
> infra with help of clankers.
>
> Don't use it, don't depend on it and don't complain about it (or do, I don't
> care).

*Yet another RPC protocol nobody needs (probably).*

## Documentation

- [Using Plug](docs/intro.md)
- [HTTP](docs/http.md)
- [Purl and PlugScript](docs/purl.md)

References:

- [Schema specification](docs/schema.md)
- [Wire protocol](docs/protocol.md)
- [Schema JSON export](docs/schema-json.md)

## Tools

Install the generator and [Purl](docs/purl.md):

```sh
$ go install go.astrophena.name/plug/cmd/plug@latest
$ go install go.astrophena.name/plug/cmd/purl@latest
```

*Regenerate all bindings whenever you upgrade Plug*.

## Development

Use the latest version of [Go].

Run the tests with:

```sh
$ go test ./...
```

Run the development checks and install the Git pre-commit hook with:

```sh
$ go tool pre-commit
```

## License

This code is licensed under the [ISC](LICENSE.md) license.

[go]: https://go.dev
