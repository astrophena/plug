// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package names converts Plug identifiers to Go and TypeScript names.
package names

import "strings"

var initialisms = map[string]string{
	"api":   "API",
	"dc":    "DC",
	"http":  "HTTP",
	"https": "HTTPS",
	"id":    "ID",
	"ip":    "IP",
	"mime":  "MIME",
	"png":   "PNG",
	"qr":    "QR",
	"rpc":   "RPC",
	"sql":   "SQL",
	"ssh":   "SSH",
	"tcp":   "TCP",
	"udp":   "UDP",
	"url":   "URL",
	"uuid":  "UUID",
	"wal":   "WAL",
}

// Go maps a schema identifier to an exported Go identifier.
func Go(name string) string {
	parts := strings.FieldsFunc(name, func(value rune) bool {
		return value == '_' || value == '.'
	})
	for i, part := range parts {
		parts[i] = goPart(part)
	}
	return strings.Join(parts, "")
}

func leadingInitialism(s string) (lower, upper, rest string, ok bool) {
	if upper, ok := initialisms[strings.ToLower(s)]; ok {
		return strings.ToLower(s), upper, "", true
	}
	for lower, upper := range initialisms {
		if len(s) > len(lower) &&
			strings.EqualFold(s[:len(lower)], lower) &&
			s[len(lower)] >= 'A' && s[len(lower)] <= 'Z' {
			return lower, upper, s[len(lower):], true
		}
	}
	return "", "", "", false
}

func goPart(part string) string {
	if _, upper, rest, ok := leadingInitialism(part); ok {
		return upper + rest
	}
	return strings.ToUpper(part[:1]) + part[1:]
}

// GoMethod maps the method part of a qualified name to a Go identifier.
func GoMethod(name string) string {
	_, method, ok := strings.Cut(name, ".")
	if !ok {
		return Go(name)
	}
	return Go(method)
}

// TypeScriptMethod maps the method part of a qualified name to a TypeScript identifier.
func TypeScriptMethod(name string) string {
	goName := GoMethod(name)
	if goName == "" {
		return ""
	}
	if lower, _, rest, ok := leadingInitialism(goName); ok {
		return lower + rest
	}
	return strings.ToLower(goName[:1]) + goName[1:]
}
