// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package generate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTypeScript(t *testing.T) {
	s := readSchema(t, "testdata/typescript/schema.plug")
	// Metadata from other tools can contain text rejected by the schema parser.
	s.Documentation = "literal docs\u2028throw new Error('comment executed');"
	for i := range s.Methods {
		if s.Methods[i].Name == "typescript.get" {
			s.Methods[i].HTTP[0].Path = "/`+(globalThis.literalExecuted=true)+`/${text}/\\/{id}"
		}
	}
	got, err := TypeScript(s)
	if err != nil {
		t.Fatal(err)
	}
	snapshot(t, "testdata/typescript/client.ts", got)

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}

	dir := stageNodePackage(t)
	if err := os.WriteFile(filepath.Join(dir, "client.ts"), got, 0o644); err != nil {
		t.Fatal(err)
	}
	testSrc, err := os.ReadFile("testdata/typescript/client_test.ts")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "client_test.ts"), testSrc, 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), node, "--test", "client_test.ts")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated TypeScript: %v\n%s", err, out)
	}
}

func TestTypeScriptGenerics(t *testing.T) {
	s := readSchema(t, "internal/generics/schema.plug")
	got, err := TypeScript(s)
	if err != nil {
		t.Fatal(err)
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}

	dir := stageNodePackage(t)
	path := filepath.Join(dir, "generics.ts")
	if err := os.WriteFile(path, got, 0o644); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { decode, defaultLimits, encode } from "@astrophena/plug/runtime";
import { service } from "./generics.ts";

const inspect = service.methods.find((m) => m.name === "generics.inspect");
assert.ok(inspect);

const req = {
  page: {
    items: [
      { type: "ok", value: { type: "left", label: "a" } },
      { type: "err", detail: "boom" },
    ],
    next: "cursor-2",
  },
  dict: {
    entries: { "1": { type: "left", label: "one" }, "2": { type: "right" } },
  },
  at: "2026-01-02T03:04:05Z",
};

const wire = encode(inspect.request, req, defaultLimits);
const decoded = decode(inspect.request, wire, defaultLimits);
assert.deepEqual(decoded, req);

const json = inspect.response.json(req.page, defaultLimits, 0);
assert.deepEqual(json, req.page);
`
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module", "-e", script)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node generic TypeScript round-trip: %v\n%s\n%s", err, out, got)
	}
}

func TestTypeScriptOptions(t *testing.T) {
	s := readSchema(t, "testdata/generate.plug")

	clientOnly, err := TypeScriptWithOptions(s, TypeScriptOptions{Target: TypeScriptClient})
	if err != nil {
		t.Fatal(err)
	}
	clientStr := string(clientOnly)
	if !strings.Contains(clientStr, "export class Client") || strings.Contains(clientStr, "export function createServer") {
		t.Fatalf("client target output unexpected:\n%s", clientOnly)
	}
	for _, serverOnlyField := range []string{"\n  source:", "\n  newtypes:", "\n  status:"} {
		if strings.Contains(clientStr, serverOnlyField) {
			t.Errorf("client target should omit server-only field %q", strings.TrimSpace(serverOnlyField))
		}
	}

	serverOnly, err := TypeScriptWithOptions(s, TypeScriptOptions{Target: TypeScriptServer})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverOnly), "export class Client") || !strings.Contains(string(serverOnly), "export function createServer") {
		t.Fatalf("server target output unexpected:\n%s", serverOnly)
	}

	customPkg, err := TypeScriptWithOptions(s, TypeScriptOptions{Package: "@example/plug"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"/runtime", "/client", "/server"} {
		want := `"@example/plug` + sub + `"`
		if !strings.Contains(string(customPkg), want) {
			t.Errorf("missing import %s", want)
		}
	}

	if _, err := TypeScriptWithOptions(s, TypeScriptOptions{Target: "bogus"}); err == nil {
		t.Fatal("expected error for invalid target")
	}
}

func stageNodePackage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	jsRoot, err := filepath.Abs("../js")
	if err != nil {
		t.Fatal(err)
	}
	scopeDir := filepath.Join(dir, "node_modules", "@astrophena")
	if err := os.MkdirAll(scopeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(jsRoot, filepath.Join(scopeDir, "plug")); err != nil {
		t.Fatal(err)
	}
	return dir
}
