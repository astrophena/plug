# @astrophena/plug

TypeScript and JavaScript runtime for the [Plug](https://github.com/astrophena/plug) RPC protocol.

Requires Node.js 22.18 or later, a browser, or Cloudflare Workers.

```sh
$ npm install @astrophena/plug
```

Generate bindings from a `.plug` schema with the `plug` CLI.

```sh
$ go install go.astrophena.name/plug/cmd/plug@latest
$ plug generate -ts -o greeting.ts greeting/schema.plug
```

## Documentation

- [Using Plug](https://github.com/astrophena/plug/blob/master/docs/intro.md)
- [HTTP routes and WebSocket upgrades](https://github.com/astrophena/plug/blob/master/docs/http.md)
- [Schema syntax](https://github.com/astrophena/plug/blob/master/docs/schema.md)
- [Wire protocol](https://github.com/astrophena/plug/blob/master/docs/protocol.md)

## License

[ISC](https://github.com/astrophena/plug/blob/master/LICENSE.md)
