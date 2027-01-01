// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/plug/internal/generate"
	"go.astrophena.name/plug/internal/schema"
)

func runGenerate(args []string, stdout io.Writer) error {
	fs := newFlagSet("plug generate")

	var (
		out        = fs.String("o", "", "generated Go, TypeScript, or JSON output `path`")
		check      = fs.Bool("check", false, "check that output is up-to-date without writing")
		httpClient = fs.Bool("http-client", false, "generate Go HTTP client (standard library only)")
		ts         = fs.Bool("ts", false, "generate TypeScript bindings for @astrophena/plug")
		tsTarget   = fs.String("ts-target", "all", "TypeScript bindings to generate: all, client, or server")
		tsPackage  = fs.String("ts-package", "@astrophena/plug", "runtime package imported by generated TypeScript")
		json       = fs.Bool("json", false, "export the resolved schema as JSON")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *out == "" || fs.NArg() != 1 {
		return fmt.Errorf("%w: usage: plug generate [-check] [-http-client|-ts|-json] [-ts-target all|client|server] [-ts-package PKG] -o OUTPUT SCHEMA.plug", cli.ErrInvalidArgs)
	}
	if *check && *out == "-" {
		return fmt.Errorf("%w: cannot use -check with stdout output", cli.ErrInvalidArgs)
	}
	if *httpClient && *ts {
		return fmt.Errorf("%w: cannot specify both -http-client and -ts", cli.ErrInvalidArgs)
	}
	if *json && (*httpClient || *ts) {
		return fmt.Errorf("%w: cannot combine -json with -http-client or -ts", cli.ErrInvalidArgs)
	}
	var usedTSOption bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "ts-target" || f.Name == "ts-package" {
			usedTSOption = true
		}
	})
	if usedTSOption && !*ts {
		return fmt.Errorf("%w: -ts-target and -ts-package require -ts", cli.ErrInvalidArgs)
	}
	if *ts {
		switch generate.TypeScriptTarget(*tsTarget) {
		case generate.TypeScriptAll, generate.TypeScriptClient, generate.TypeScriptServer:
		default:
			return fmt.Errorf("%w: invalid -ts-target %q (want all, client, or server)", cli.ErrInvalidArgs, *tsTarget)
		}
		if *tsPackage == "" {
			return fmt.Errorf("%w: -ts-package cannot be empty", cli.ErrInvalidArgs)
		}
	}

	path := fs.Arg(0)
	s, err := readSchema(path)
	if err != nil {
		return err
	}

	var (
		sch  = schema.RuntimeSchema(s)
		data []byte
	)
	switch {
	case *httpClient:
		data, err = generate.GoHTTPClient(sch)
	case *ts:
		data, err = generate.TypeScriptWithOptions(sch, generate.TypeScriptOptions{
			Target:  generate.TypeScriptTarget(*tsTarget),
			Package: *tsPackage,
		})
	case *json:
		data, err = generate.JSON(sch)
	default:
		data, err = generate.Go(sch)
	}
	if err != nil {
		return err
	}

	if *check {
		old, err := os.ReadFile(*out)
		if err != nil {
			return fmt.Errorf("generated output file %s is missing or unreadable: %w", *out, err)
		}
		if !bytes.Equal(old, data) {
			return fmt.Errorf("generated output file %s is out of date", *out)
		}
		return nil
	}

	if *out == "-" {
		_, err := stdout.Write(data)
		return err
	}
	if err := writeAtomic(*out, data); err != nil {
		return fmt.Errorf("write generated output: %w", err)
	}
	return nil
}

func writeAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer func() {
		if removeErr := os.Remove(tmp); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()

	if err := f.Chmod(0o644); err != nil {
		return errors.Join(err, f.Close())
	}
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
