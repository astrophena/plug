// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/cli/clitest"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/internal/schema"
)

func TestGenerate(t *testing.T) {
	schemaPath := filepath.Join(t.TempDir(), "schema.plug")
	if err := os.WriteFile(schemaPath, []byte("package example\nexample.ping -> void public http GET \"/ping\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		flag string
		want string
	}{
		"native Go":  {want: "func RegisterHandlers("},
		"Go HTTP":    {flag: "-http-client", want: "func NewClient(baseURL string"},
		"TypeScript": {flag: "-ts", want: "export class Client"},
		"JSON":       {flag: "-json", want: `"format_version": 1`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "generated")
			args := []string{"generate", "-o", output}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			args = append(args, schemaPath)
			if err := runApp(t.Context(), args, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), tc.want) {
				t.Fatalf("generated output missing %q:\n%s", tc.want, got)
			}

			// Also verify -o - writes to stdout.
			var stdout bytes.Buffer
			stdoutArgs := append([]string{"generate", "-o", "-"}, args[3:]...)
			if err := runApp(t.Context(), stdoutArgs, &stdout, io.Discard); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(stdout.Bytes(), got) {
				t.Fatalf("-o - output differs from file output")
			}
		})
	}
}

func TestInspect(t *testing.T) {
	parsed, err := schema.Parse("inspect.plug", []byte("package example"))
	if err != nil {
		t.Fatal(err)
	}
	sch := schema.RuntimeSchema(parsed)
	server, err := plug.NewServer(&sch, plug.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "plug.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serveDone:
			if err != nil && !errors.Is(err, net.ErrClosed) {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("server did not stop")
		}
	})

	var output bytes.Buffer
	if err := runApp(ctx, []string{"inspect", "-network", "unix", path}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "version: 1\n") || !strings.Contains(output.String(), "fingerprint:") || !strings.Contains(output.String(), sch.Source) {
		t.Fatalf("inspect output:\n%s", output.String())
	}
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Test User")
	git(t, dir, "config", "user.email", "test@example.com")
}

func TestPreCommit(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)

	schemaPath := filepath.Join(dir, "test.plug")
	validSchema := []byte(`
// This schema describes a pre-commit test service.
package test version 1

// This method pings the service.
test.ping -> void public
`)
	if err := os.WriteFile(schemaPath, validSchema, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "test.plug")
	git(t, dir, "commit", "-m", "initial commit")

	args := []string{"pre-commit", "-dir", dir, "-no-color"}
	var stderr bytes.Buffer
	if err := runApp(t.Context(), args, io.Discard, &stderr); err != nil {
		t.Fatalf("pre-commit error = %v, stderr = %s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "valid for its declared version") {
		t.Fatalf("stderr output:\n%s", stderr.String())
	}

	invalidSchema := []byte(`
// This schema describes a pre-commit test service.
package test version 1

// This method pings the service.
test.ping -> invalidType public
`)
	if err := os.WriteFile(schemaPath, invalidSchema, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "test.plug")
	if err := os.WriteFile(schemaPath, validSchema, 0o644); err != nil {
		t.Fatal(err)
	}

	stderr.Reset()
	if err := runApp(t.Context(), args, io.Discard, &stderr); err == nil {
		t.Fatal("expected pre-commit error for staged invalid schema, got nil")
	}
	if !strings.Contains(stderr.String(), "Pre-commit check failed") || !strings.Contains(stderr.String(), "unknown type") {
		t.Fatalf("stderr output:\n%s", stderr.String())
	}

	if err := os.WriteFile(schemaPath, validSchema, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "test.plug")
	if err := os.WriteFile(schemaPath, invalidSchema, 0o644); err != nil {
		t.Fatal(err)
	}

	stderr.Reset()
	if err := runApp(t.Context(), args, io.Discard, &stderr); err != nil {
		t.Fatalf("expected staged valid content to pass despite unstaged breakage, got error = %v, stderr = %s", err, stderr.String())
	}
}

func TestUsage(t *testing.T) {
	clitest.Run(t, func(*testing.T) cli.AppFunc { return run }, map[string]clitest.Case[cli.AppFunc]{
		"empty": {
			WantErr:            cli.ErrInvalidArgs,
			WantNothingPrinted: true,
		},
		"unknown": {
			Args:               []string{"wat"},
			WantErr:            cli.ErrInvalidArgs,
			WantNothingPrinted: true,
		},
		"generate missing output": {
			Args:    []string{"generate", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate missing schema": {
			Args:    []string{"generate", "-o", "out.go"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate extra schema": {
			Args:    []string{"generate", "-o", "out.go", "a.plug", "b.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate check stdout": {
			Args:    []string{"generate", "-check", "-o", "-", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate json and http-client": {
			Args:    []string{"generate", "-json", "-http-client", "-o", "out", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate json and ts": {
			Args:    []string{"generate", "-json", "-ts", "-o", "out", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate http-client and ts": {
			Args:    []string{"generate", "-http-client", "-ts", "-o", "out", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate ts-target without ts": {
			Args:    []string{"generate", "-ts-target", "client", "-o", "out", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate invalid ts-target": {
			Args:    []string{"generate", "-ts", "-ts-target", "bogus", "-o", "out", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"generate empty ts-package": {
			Args:    []string{"generate", "-ts", "-ts-package", "", "-o", "out", "schema.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"doc missing schema": {
			Args:    []string{"doc"},
			WantErr: cli.ErrInvalidArgs,
		},
		"doc extra schema": {
			Args:    []string{"doc", "a.plug", "b.plug"},
			WantErr: cli.ErrInvalidArgs,
		},
		"doc missing file": {
			Args:    []string{"doc", filepath.Join(t.TempDir(), "missing.plug")},
			WantErr: os.ErrNotExist,
		},
		"pre-commit extra arg": {
			Args:    []string{"pre-commit", "extra"},
			WantErr: cli.ErrInvalidArgs,
		},
	})
}

func runApp(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return cli.Run(cli.WithEnv(ctx, &cli.Env{
		Args:   args,
		Getenv: os.Getenv,
		Stdin:  strings.NewReader(""),
		Stdout: stdout,
		Stderr: stderr,
	}), cli.AppFunc(run))
}

func TestGenerateFreshness(t *testing.T) {
	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "schema.plug")
	if err := os.WriteFile(schemaPath, []byte("package example version 1\ntype ID = i64\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	output := filepath.Join(dir, "generated")
	args := []string{"generate", "-o", output, schemaPath}
	checkArgs := append([]string{"generate", "-check"}, args[1:]...)

	if err := runApp(t.Context(), checkArgs, io.Discard, io.Discard); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "is missing or unreadable") {
		t.Fatalf("check missing output: %v; want missing-file error", err)
	}
	if _, err := os.Stat(output); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("check created output: %v", err)
	}
	if err := runApp(t.Context(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runApp(t.Context(), checkArgs, io.Discard, io.Discard); err != nil {
		t.Fatalf("check fresh output: %v", err)
	}

	const stale = "stale output\n"
	if err := os.WriteFile(output, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runApp(t.Context(), checkArgs, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "is out of date") {
		t.Fatalf("check stale output: %v; want out-of-date error", err)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != stale {
		t.Fatalf("check changed stale output to %q", got)
	}

	// A parse error must leave an existing output file untouched.
	badSchema := filepath.Join(dir, "bad.plug")
	if err := os.WriteFile(badSchema, []byte("package example\nexample.ping -> Missing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runApp(t.Context(), []string{"generate", "-o", output, badSchema}, io.Discard, io.Discard); err == nil {
		t.Fatal("expected generation to fail on invalid schema")
	}
	got, err = os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != stale {
		t.Fatalf("failed generation changed existing output to %q", got)
	}
}

func TestPreCommitMajorVersionMigration(t *testing.T) {
	cases := map[string]struct {
		before, after string
		wantErr       bool
	}{
		"same version": {
			before:  "package test version 1",
			after:   "package test version 1",
			wantErr: true,
		},
		"higher version": {
			before: "package test version 1",
			after:  "package test version 2",
		},
		"lower version": {
			before:  "package test version 2",
			after:   "package test version 1",
			wantErr: true,
		},
		"renamed package": {
			before:  "package test version 1",
			after:   "package renamed version 2",
			wantErr: true,
		},
		"undocumented higher version": {
			before:  "package test version 1",
			after:   "package test version 2",
			wantErr: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			path := filepath.Join(dir, "test.plug")
			before := "// This schema describes a test service.\n" + tc.before + "\n\n// This method pings the service.\ntest.ping -> void public\n"
			if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, dir, "add", "test.plug")
			git(t, dir, "commit", "-m", "initial schema")
			// Removing a method breaks compatibility within the same version.
			after := "// This schema describes a test service.\n" + tc.after + "\n"
			if name == "undocumented higher version" {
				after = tc.after + "\n"
			}
			if err := os.WriteFile(path, []byte(after), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, dir, "add", "test.plug")
			var stderr bytes.Buffer
			err := runApp(t.Context(), []string{"pre-commit", "-dir", dir, "-no-color"}, io.Discard, &stderr)
			if (err != nil) != tc.wantErr {
				t.Fatalf("pre-commit: err=%v wantErr=%v\n%s", err, tc.wantErr, stderr.String())
			}
		})
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestPreCommitWithUseImports(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)

	if err := os.MkdirAll(filepath.Join(dir, "common"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "svc"), 0o755); err != nil {
		t.Fatal(err)
	}

	commonV1 := `// Shared errors.
package common version 1

// APIError is an application error.
type APIError

// notFound reports a missing resource.
notFound
  // id identifies the resource.
  id: string
= APIError httpStatus 404
`
	svcV1 := `// Service schema.
package svc version 1

use "../common/errors.plug"::APIError

// svc.get fetches a resource.
svc.get
  // id identifies the resource.
  id: string
-> string
  throws APIError
  public
`
	if err := os.WriteFile(filepath.Join(dir, "common/errors.plug"), []byte(commonV1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "svc/schema.plug"), []byte(svcV1), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "common/errors.plug", "svc/schema.plug")
	git(t, dir, "commit", "-m", "initial")

	var stderr bytes.Buffer
	if err := runApp(t.Context(), []string{"pre-commit", "-dir", dir, "-no-color"}, io.Discard, &stderr); err != nil {
		t.Fatalf("clean pre-commit failed: %v\n%s", err, stderr.String())
	}

	// Breaking change in common/errors.plug must be caught on svc/schema.plug too.
	commonBroken := `// Shared errors.
package common version 1

// APIError is an application error.
type APIError

// notFound reports a missing resource.
notFound
  // id identifies the resource.
  id: i64
= APIError httpStatus 404
`
	if err := os.WriteFile(filepath.Join(dir, "common/errors.plug"), []byte(commonBroken), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "common/errors.plug")
	stderr.Reset()
	if err := runApp(t.Context(), []string{"pre-commit", "-dir", dir, "-no-color"}, io.Discard, &stderr); err == nil {
		t.Fatalf("expected pre-commit to catch breaking change in imported file\n%s", stderr.String())
	}
}
