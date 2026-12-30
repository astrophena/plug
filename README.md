# Plug

*Yet another RPC protocol nobody needs (probably).*

Plug generates Go clients and servers from a `.plug` schema.
Add HTTP routes to call the same handlers from Go, TypeScript, or curl.

<p align="center">
  <img alt="Achtung!" src=".github/achtung.webp" width="200"/>
</p>

> [!WARNING]
> I built Plug for fun in my homelab with help from clankers.
> It can break without notice.
> Don't depend on it (or do, I don't care).

## Get started

Follow [Using Plug](docs/intro.md) to build a greeting service.
See [HTTP](docs/http.md) to add routes or [Purl](docs/purl.md) to call it from a terminal.

Install the generator and Purl with Go 1.27 or later.

```sh
$ go install go.astrophena.name/plug/cmd/plug@latest
$ go install go.astrophena.name/plug/cmd/purl@latest
```

**Regenerate all bindings whenever you upgrade Plug.**

## Reference

- [Schema syntax and compatibility](docs/schema.md)
- [Wire protocol](docs/protocol.md)
- [Schema JSON export](docs/schema-json.md)

## Development

Run `go test ./...` for tests.
Run `go tool pre-commit` for all local checks and to install the Git hook.

## License

[ISC](LICENSE.md)
