// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package js_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.astrophena.name/plug/internal/generate"
	"go.astrophena.name/plug/internal/schema"
)

func TestFixtureUpToDate(t *testing.T) {
	s, err := schema.ParseFile("test/fixture/service.plug")
	if err != nil {
		t.Fatal(err)
	}
	want, err := generate.TypeScript(schema.RuntimeSchema(s))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("test/fixture/service.ts")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("test/fixture/service.ts is out of date; regenerate with: go run ./cmd/plug generate -ts -o internal/js/test/fixture/service.ts internal/js/test/fixture/service.plug")
	}
}

func TestRuntime(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, "-p", "process.versions.node").CombinedOutput()
	if err != nil {
		t.Fatalf("node version check failed: %v\n%s", err, out)
	}
	if !nodeAtLeast(strings.TrimSpace(string(out)), 22, 18) {
		t.Skipf("node %s is older than 22.18.0", strings.TrimSpace(string(out)))
	}

	files, err := filepath.Glob("test/*_test.ts")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no JavaScript test files found")
	}

	args := append([]string{"--test"}, files...)
	cmd := exec.CommandContext(t.Context(), node, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node --test failed: %v\n%s", err, out)
	}
}

func nodeAtLeast(version string, wantMajor, wantMinor int) bool {
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	return major > wantMajor || (major == wantMajor && minor >= wantMinor)
}
