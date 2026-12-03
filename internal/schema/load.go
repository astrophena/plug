// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package schema

import (
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
)

// ParseFile reads, resolves imports, and validates the Plug schema at path.
func ParseFile(path string) (*Schema, error) {
	return parseWithResolver(filepath.Clean(path), joinOSPath, os.ReadFile)
}

// ParseWithLoader reads, resolves imports, and validates the Plug schema at path
// using read to load the root schema and any files referenced by use declarations.
func ParseWithLoader(path string, read func(string) ([]byte, error)) (*Schema, error) {
	return parseWithResolver(pathpkg.Clean(path), joinSlashPath, read)
}

func joinOSPath(base, rel string) string {
	return filepath.Clean(filepath.Join(filepath.Dir(base), filepath.FromSlash(rel)))
}

func joinSlashPath(base, rel string) string {
	return pathpkg.Clean(pathpkg.Join(pathpkg.Dir(base), rel))
}

func parseWithResolver(
	root string,
	join func(base, rel string) string,
	read func(string) ([]byte, error),
) (*Schema, error) {
	l := &loader{
		join:  join,
		read:  read,
		cache: make(map[string]*Schema),
	}
	return l.load(root, nil)
}

type loader struct {
	join  func(base, rel string) string
	read  func(string) ([]byte, error)
	cache map[string]*Schema
}

func (l *loader) load(file string, stack []string) (*Schema, error) {
	if cached, ok := l.cache[file]; ok {
		return cached, nil
	}
	if idx := slices.Index(stack, file); idx >= 0 {
		cycle := append(slices.Clone(stack[idx:]), file)
		return nil, fmt.Errorf("circular schema import: %s", strings.Join(cycle, " -> "))
	}

	src, err := l.read(file)
	if err != nil {
		return nil, fmt.Errorf("read schema %q: %w", file, err)
	}
	s, err := parseRaw(file, src)
	if err != nil {
		return nil, err
	}
	if len(s.uses) > 0 {
		if err := l.resolveUses(s, file, append(stack, file)); err != nil {
			return nil, err
		}
		s.uses = nil
	}
	if err := validate(s); err != nil {
		return nil, err
	}
	if err := assignIDs(s); err != nil {
		return nil, err
	}
	l.cache[file] = s
	return s, nil
}

func (l *loader) resolveUses(s *Schema, file string, stack []string) error {
	var (
		localDeclared = make(map[string]bool, len(s.types))
		seenNewtype   = make(map[Position]bool)
		seenDeclared  = make(map[Position]bool)
		seenCtor      = make(map[Position]bool)
	)
	for _, dt := range s.types {
		localDeclared[dt.name] = true
	}

	addNewtype := func(nt newtype) {
		if seenNewtype[nt.position] {
			return
		}
		seenNewtype[nt.position] = true
		s.newtypes = append(s.newtypes, nt)
	}
	addDeclared := func(dt declaredType) {
		if localDeclared[dt.name] || seenDeclared[dt.position] {
			return
		}
		seenDeclared[dt.position] = true
		s.types = append(s.types, dt)
	}
	addCtor := func(c constructor) {
		if seenCtor[c.position] {
			return
		}
		seenCtor[c.position] = true
		s.constructors = append(s.constructors, c)
	}

	for _, u := range s.uses {
		if u.path == "" {
			return diagnostic(u.position, "use import path is empty")
		}
		if strings.HasPrefix(u.path, "/") || filepath.IsAbs(u.path) {
			return diagnostic(u.position, "use import path %q must be relative", u.path)
		}

		targetPath := l.join(file, u.path)
		target, err := l.load(targetPath, stack)
		if err != nil {
			return diagnostic(u.position, "import %q: %v", u.path, err)
		}

		idx := indexTarget(target)

		var importType func(name string, visited map[string]bool)
		importDeps := func(c constructor, visited map[string]bool) {
			params := paramSet(c.typeParams)
			for _, f := range c.fields {
				walkTypeRefNames(f.typ, func(dep string) {
					if isPrimitive(dep) || params[dep] {
						return
					}
					importType(dep, visited)
				})
			}
		}
		importType = func(name string, visited map[string]bool) {
			if visited[name] {
				return
			}
			visited[name] = true
			if nt, ok := idx.newtypes[name]; ok {
				addNewtype(nt)
				return
			}
			if dt, ok := idx.declared[name]; ok {
				addDeclared(dt)
			}
			for _, c := range idx.groups[name] {
				addCtor(c)
				importDeps(c, visited)
			}
		}

		visited := make(map[string]bool)
		if u.all {
			for _, nt := range target.newtypes {
				addNewtype(nt)
				appendCategoryType(s, u.category, nt.name)
			}
			for _, dt := range target.types {
				addDeclared(dt)
			}
			for _, c := range target.constructors {
				addCtor(c)
				appendCategoryType(s, u.category, c.result)
			}
			continue
		}

		seenItem := make(map[string]bool, len(u.items))
		for _, item := range u.items {
			if seenItem[item] {
				return diagnostic(u.position, "duplicate use import item %q", item)
			}
			seenItem[item] = true
			if idx.methods[item] {
				return diagnostic(u.position, "cannot import method %q from %q; only types and constructors can be imported", item, u.path)
			}
			if idx.permissions[item] {
				return diagnostic(u.position, "cannot import permission %q from %q; only types and constructors can be imported", item, u.path)
			}
			if _, ok := idx.newtypes[item]; ok {
				importType(item, visited)
				appendCategoryType(s, u.category, item)
				continue
			}
			if _, ok := idx.groups[item]; ok {
				importType(item, visited)
				appendCategoryType(s, u.category, item)
				continue
			}
			if c, ok := idx.ctors[item]; ok {
				addCtor(c)
				if dt, ok := idx.declared[c.result]; ok {
					addDeclared(dt)
				}
				importDeps(c, visited)
				appendCategoryType(s, u.category, c.result)
				continue
			}
			return diagnostic(u.position, "unknown type or constructor %q in %q", item, u.path)
		}
	}
	return nil
}

type targetIndex struct {
	newtypes    map[string]newtype
	declared    map[string]declaredType
	groups      map[string][]constructor
	ctors       map[string]constructor
	methods     map[string]bool
	permissions map[string]bool
}

func indexTarget(s *Schema) targetIndex {
	idx := targetIndex{
		newtypes:    make(map[string]newtype, len(s.newtypes)),
		declared:    make(map[string]declaredType, len(s.types)),
		groups:      make(map[string][]constructor),
		ctors:       make(map[string]constructor, len(s.constructors)),
		methods:     make(map[string]bool, len(s.methods)),
		permissions: make(map[string]bool, len(s.permissions)),
	}
	for _, nt := range s.newtypes {
		idx.newtypes[nt.name] = nt
	}
	for _, dt := range s.types {
		idx.declared[dt.name] = dt
	}
	for _, c := range s.constructors {
		idx.groups[c.result] = append(idx.groups[c.result], c)
		idx.ctors[c.name] = c
	}
	for _, m := range s.methods {
		idx.methods[m.name] = true
	}
	for _, p := range s.permissions {
		idx.permissions[p.name] = true
	}
	return idx
}

func walkTypeRefNames(ref typeRef, fn func(string)) {
	if ref.element != nil {
		walkTypeRefNames(*ref.element, fn)
		return
	}
	if ref.key != nil && ref.value != nil {
		walkTypeRefNames(*ref.key, fn)
		walkTypeRefNames(*ref.value, fn)
		return
	}
	if ref.name != "" {
		fn(ref.name)
	}
	for _, arg := range ref.args {
		walkTypeRefNames(arg, fn)
	}
}
