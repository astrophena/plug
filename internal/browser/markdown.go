// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package browser

import (
	"fmt"
	"go/doc/comment"
	"html"
	"net/http"
	"strings"

	"go.astrophena.name/plug"
)

type guideSection struct {
	heading    string
	paragraphs []string
}

const (
	authNote = "A private method requires an authenticated caller with its declared permission. " +
		"The server may also require authentication for public methods."
	httpIntro = "HTTP routes call the same handlers as native Plug requests."
)

var httpSections = []guideSection{
	{
		heading: "Requests",
		paragraphs: []string{
			"For `GET` and `DELETE`, pass fields in the path and query. Other verbs can also read fields from a JSON body.",
			"When a field is passed in more than one place, query values override the body and path values override both. Repeat a query parameter for each list element.",
		},
	},
	{
		heading: "JSON values",
		paragraphs: []string{
			"Records use schema field names as JSON keys. A sum also has a `type` field containing its constructor name.",
			"Encode `bytes` as a base64 string (using `\"\"` for empty bytes), `time` as an RFC 3339 string, `list<T>` as an array (`[]` when empty), and `map<K, V>` as an object (`{}` when empty).",
			"Omit an optional field when its value is absent. JSON input also accepts `null` for an absent value.",
		},
	},
	{
		heading: "Responses",
		paragraphs: []string{
			"Successful calls return JSON. A `void` result returns `204 No Content` with an empty body.",
			"Error responses contain `code` and `message`. Declared errors also contain `details` with their schema fields.",
		},
	},
}

var protocolGuide = []string{
	"Before making calls, the client and server exchange a schema handshake to check compatibility. Each request then travels in a frame with a method ID and a request ID.",
	"The server includes the request ID in its response so the client can match it to the call. Several calls may be active at once, and responses may arrive out of order.",
	"An inspection connection returns the schema and closes without making calls.",
	"When a client cancels a call, the server asks the handler to stop and discards its response.",
}

// inlineCodeHTML escapes text for HTML and turns backtick spans into <code> elements.
func inlineCodeHTML(text string) string {
	var b strings.Builder
	for {
		before, rest, ok := strings.Cut(text, "`")
		if !ok {
			b.WriteString(html.EscapeString(text))
			return b.String()
		}
		code, after, ok := strings.Cut(rest, "`")
		if !ok {
			b.WriteString(html.EscapeString(text))
			return b.String()
		}
		b.WriteString(html.EscapeString(before))
		b.WriteString("<code>")
		b.WriteString(html.EscapeString(code))
		b.WriteString("</code>")
		text = after
	}
}

func (b *browser) serveMarkdown(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", b.schema.Package+"-api.md"))
	if r.Method == http.MethodHead {
		return
	}
	w.Write([]byte(b.markdown(requestOrigin(r))))
}

func (b *browser) markdown(origin string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s API\n\n", b.serviceName())
	if b.schema.Documentation != "" {
		fmt.Fprintf(&sb, "%s\n\n", b.docMarkdown(b.schema.Documentation))
	}
	fmt.Fprintf(&sb, "Package: `%s`  \nSchema version: `%d`\n\n", b.schema.Package, b.schema.Major)
	sb.WriteString(authNote + "\n\n")

	if len(b.schema.Categories) > 0 {
		sb.WriteString("## Categories\n\n")
		for _, category := range b.schema.Categories {
			fmt.Fprintf(&sb, "### %s\n\n", category.Name)
			if category.Documentation != "" {
				fmt.Fprintf(&sb, "%s\n\n", b.docMarkdown(category.Documentation))
			}
			for _, name := range category.Methods {
				fmt.Fprintf(&sb, "- Method `%s`\n", name)
			}
			for _, name := range category.Types {
				fmt.Fprintf(&sb, "- Type `%s`\n", name)
			}
			sb.WriteByte('\n')
		}
	}

	sb.WriteString("## Methods\n\n")
	for _, method := range b.methods {
		b.markdownMethod(&sb, method, origin)
	}

	sb.WriteString("## Types\n\n")
	for _, typ := range b.types {
		b.markdownType(&sb, typ)
	}

	if len(b.schema.Permissions) > 0 {
		sb.WriteString("## Permissions\n\n")
		for _, permission := range b.schema.Permissions {
			fmt.Fprintf(&sb, "- `%s`", permission.Name)
			b.markdownListDoc(&sb, permission.Documentation)
		}
		sb.WriteByte('\n')
	}

	if b.httpRoutes > 0 {
		sb.WriteString("## HTTP conventions\n\n")
		sb.WriteString(httpIntro + "\n\n")
		for _, sec := range httpSections {
			fmt.Fprintf(&sb, "### %s\n\n", sec.heading)
			for _, p := range sec.paragraphs {
				sb.WriteString(p + "\n\n")
			}
		}
		sb.WriteString("See the [HTTP reference](https://github.com/astrophena/plug/tree/master/docs/http.md) " +
			"for route patterns, status codes, and generated clients.\n\n")
	}
	sb.WriteString("## Plug protocol\n\n")
	for _, p := range protocolGuide {
		sb.WriteString(p + "\n\n")
	}
	sb.WriteString("See the [wire protocol](https://github.com/astrophena/plug/tree/master/docs/protocol.md).\n\n")

	sb.WriteString("## Wire identity\n\n")
	fmt.Fprintf(&sb, "- Family: `%s`\n- Fingerprint: `%s`\n\n", fingerprint(b.schema.Family), fingerprint(b.schema.Fingerprint))
	sb.WriteString("The family identifies the package and major version. The fingerprint identifies its declarations.\n\n")
	sb.WriteString("## Schema\n\n")
	markdownCode(&sb, b.schema.Source)
	return sb.String()
}

func (b *browser) markdownMethod(sb *strings.Builder, m method, origin string) {
	info := m.Method
	fmt.Fprintf(sb, "<a id=\"method-%s\"></a>\n\n", info.Name)
	fmt.Fprintf(sb, "### `%s`\n\n", info.Name)
	if info.Documentation != "" {
		fmt.Fprintf(sb, "%s\n\n", b.docMarkdown(info.Documentation))
	}
	fmt.Fprintf(sb, "Method ID: `%s`. ", hexID(info.ID))
	if info.Public {
		sb.WriteString("Access: `public` (no Plug permission required).\n\n")
	} else {
		fmt.Fprintf(sb, "Permission: `%s`.\n\n", info.Permission)
	}
	markdownCode(sb, methodDeclaration(info))
	if len(info.Fields) > 0 {
		sb.WriteString("Parameters:\n\n")
		b.markdownFields(sb, info.Fields)
	}
	fmt.Fprintf(sb, "Result: `%s`.\n\n", info.Response.String())
	if info.Error != "" {
		fmt.Fprintf(sb, "Declared error: `%s`.\n\n", info.Error)
		for _, constructor := range m.Errors {
			status := constructor.HTTPStatus
			if status == 0 {
				status = http.StatusBadRequest
			}
			fmt.Fprintf(sb, "- `%s`: HTTP %d", constructor.Name, status)
			b.markdownListDoc(sb, constructor.Documentation)
		}
		sb.WriteByte('\n')
	}
	for _, example := range b.httpExamples(info, origin) {
		fmt.Fprintf(sb, "#### HTTP `%s %s`\n\n", example.Binding.Verb, example.Binding.Path)
		if len(example.Fields) > 0 {
			sb.WriteString("Request mapping:\n\n")
			for _, field := range example.Fields {
				fmt.Fprintf(sb, "- `%s` (`%s`): %s, %s.\n", field.Name, field.Type.String(), field.Location, field.Representation)
			}
			sb.WriteByte('\n')
		} else {
			sb.WriteString("No request parameters.\n\n")
		}
		sb.WriteString("Example request:\n\n")
		markdownCode(sb, example.Curl)
		if example.OmitOptional {
			sb.WriteString("Optional fields are omitted.\n\n")
		}
		if example.Void {
			sb.WriteString("Success returns HTTP 204 No Content.\n\n")
		} else {
			sb.WriteString("Success normally returns HTTP 200 with JSON. Example response:\n\n")
			markdownCode(sb, example.JSON)
		}
	}
	if len(info.HTTP) > 0 && info.Error != "" {
		sb.WriteString("Declared errors return JSON with `code`, `message`, and `details`. Example:\n\n")
		markdownCode(sb, b.exampleErrorJSON(info.Error))
	}
}

func (b *browser) markdownType(sb *strings.Builder, typ typeDoc) {
	info := typ.Type
	fmt.Fprintf(sb, "<a id=\"type-%s\"></a>\n\n", info.Name)
	fmt.Fprintf(sb, "### `%s` (%s)\n\n", typeDisplayName(info), typeKind(info))
	if info.Documentation != "" {
		fmt.Fprintf(sb, "%s\n\n", b.docMarkdown(info.Documentation))
	}
	for _, declaration := range typeDeclarations(info) {
		if declaration.Documentation != "" && declaration.Documentation != info.Documentation {
			fmt.Fprintf(sb, "%s\n\n", b.docMarkdown(declaration.Documentation))
		}
		if declaration.ID != 0 {
			fmt.Fprintf(sb, "Constructor ID: `%s`. ", hexID(declaration.ID))
			if declaration.HTTPStatus != 0 {
				fmt.Fprintf(sb, "HTTP status: %d. ", declaration.HTTPStatus)
			}
			sb.WriteString("\n\n")
		}
		markdownCode(sb, declaration.Source)
		if len(declaration.Fields) > 0 {
			b.markdownFields(sb, declaration.Fields)
		}
	}
	if b.httpRoutes > 0 {
		sb.WriteString("Example JSON value:\n\n")
		markdownCode(sb, b.exampleTypeJSON(info))
	}
	if len(typ.Requests) > 0 || len(typ.Responses) > 0 || len(typ.Failures) > 0 || len(typ.Types) > 0 {
		sb.WriteString("Used by:\n\n")
		for _, method := range typ.Requests {
			fmt.Fprintf(sb, "- Request parameter of `%s`\n", method.Name)
		}
		for _, method := range typ.Responses {
			fmt.Fprintf(sb, "- Returned by `%s`\n", method.Name)
		}
		for _, method := range typ.Failures {
			fmt.Fprintf(sb, "- Returned as an error by `%s`\n", method.Name)
		}
		for _, owner := range typ.Types {
			fmt.Fprintf(sb, "- Referenced by type `%s`\n", owner.Name)
		}
		sb.WriteByte('\n')
	}
}

func (b *browser) markdownFields(sb *strings.Builder, fields []plug.Field) {
	for _, field := range fields {
		fmt.Fprintf(sb, "- `%s`: `%s`", field.Name, field.Type.String())
		if field.Type.Optional {
			sb.WriteString(" (optional)")
		} else {
			sb.WriteString(" (required)")
		}
		b.markdownListDoc(sb, field.Documentation)
	}
	sb.WriteByte('\n')
}

func markdownCode(sb *strings.Builder, source string) {
	for line := range strings.SplitSeq(strings.TrimSuffix(source, "\n"), "\n") {
		sb.WriteString("    ")
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
}

func (b *browser) docMarkdown(text string) string {
	printer := b.commentPrinter(5, func(link *comment.DocLink) string {
		if b.hasMethod(link.Name) {
			return "#method-" + link.Name
		}
		return "#type-" + link.Name
	})
	return strings.TrimSuffix(string(printer.Markdown(b.docs.Parse(text))), "\n")
}

// markdownListDoc writes a description after a list item's label.
func (b *browser) markdownListDoc(sb *strings.Builder, text string) {
	if text == "" {
		sb.WriteByte('\n')
		return
	}
	sb.WriteString("\n\n")
	for line := range strings.SplitSeq(b.docMarkdown(text), "\n") {
		if line != "" {
			sb.WriteString("  ")
			// Expand code-block tabs before adding list indentation
			// to preserve their four-space width.
			for strings.HasPrefix(line, "\t") {
				sb.WriteString("    ")
				line = line[1:]
			}
			sb.WriteString(line)
		}
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
}
