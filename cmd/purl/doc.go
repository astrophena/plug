// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

/*
Purl calls Plug services and evaluates PlugScript expressions.

	$ purl [FLAGS] ENDPOINT
	$ purl -e 'greeting.greet(name: "Ada")' 127.0.0.1:9000
	$ purl -f script.purl -json 127.0.0.1:9000

Put flags before the endpoint.
Without -e or -f, Purl opens a prompt on a terminal and reads a script otherwise.
Use -f - to read a script from stdin.

# Endpoints

Use an absolute Unix socket path or a TCP host:port address.
Use a numeric port and put IPv6 addresses in brackets.
The unix:// and tcp:// forms also work.

For a native Plug endpoint, use http or https for Upgrade and ws or wss for WebSocket.
HTTPS and WSS verify server certificates.
Use -H to add a request header.
Purl cannot call raw methods.

# Interactive use

Tab completes methods and arguments.
Ctrl-R searches history, Ctrl-C cancels input or evaluation, and Ctrl-D exits.

	:help    Show methods, types, and builtins
	:schema  Print the schema
	:vars    List bindings
	:trace   Toggle call tracing
	:quit    Exit

Long output uses $PAGER or less -FRX.
Set NO_PAGER to disable paging and NO_COLOR to disable highlighting.
-json prints complete JSON without tables or annotations.
-trace prints request counts, pipelined calls, and timings to stderr.

History may contain secrets.
Start a line with a space to skip it or use -no-history.
Purl saves history with mode 0600 in $XDG_STATE_HOME/purl/history,
falling back to $HOME/.local/state/purl/history.
Credentials in flags can appear in shell history or process listings.

See https://github.com/astrophena/plug/blob/master/docs/purl.md for PlugScript examples.
*/
package main

import (
	_ "embed"

	"go.astrophena.name/base/cli"
)

//go:embed doc.go
var doc []byte

func init() { cli.SetDocComment(doc) }
