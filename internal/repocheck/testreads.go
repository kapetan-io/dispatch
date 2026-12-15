package repocheck

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// readers are the calls whose first argument names a file or directory the test reads.
var readers = map[string][]string{
	"os":       {"ReadFile", "Open", "OpenFile", "Stat", "ReadDir", "DirFS"},
	"filepath": {"Glob", "Walk", "WalkDir"},
}

// testReads reports a Go test that reads a repo file which is neither Go source, test data nor shipped
// product. A test checks behavior, and a test that asserts on a file's text fails only when someone edits the
// file on purpose.
//
// It sees a path only when the call's first argument is a string literal, a filepath.Join that starts with
// one, or a variable or constant set to such literals in the same function or at the top of the file, or
// ranged over in a literal list or map. It does not see a path that arrives through a parameter or a
// function result, is joined with +, or is read through an embed directive or fs.FS. A path is read
// relative to the test's package directory.
func testReads(_ context.Context, root string, _ bool) ([]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var problems []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "testdata" || name == "node_modules" || name == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		found, err := readsIn(root, path)
		problems = append(problems, found...)
		return err
	})
	slices.Sort(problems)
	return problems, err
}

func readsIn(root, path string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	var problems []string
	top := bindings(file.Decls, nil)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		names := bindings(fn, top)
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 || !isReader(call.Fun) {
				return true
			}
			for _, literal := range literalPaths(call.Args[0], names) {
				rel, exists := repoFile(root, filepath.Dir(path), literal)
				if !exists || allowed(rel) {
					continue
				}
				where := fset.Position(call.Pos())
				shown, _ := filepath.Rel(root, where.Filename)
				problems = append(problems, fmt.Sprintf("%s:%d: %s reads %s, which is not Go source, test data or shipped product. Run the command the file feeds and assert on its output, or move the check into cmd/repocheck", shown, where.Line, fn.Name.Name, rel))
			}
			return true
		})
	}
	return problems, nil
}

func isReader(fun ast.Expr) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && slices.Contains(readers[pkg.Name], sel.Sel.Name)
}

// bindings maps each variable in fn that is assigned a path literal, or ranges over a literal list or map of
// them, to those paths.
func bindings(root any, outer map[string][]string) map[string][]string {
	names := map[string][]string{}
	for k, v := range outer {
		names[k] = v
	}
	var nodes []ast.Node
	switch r := root.(type) {
	case *ast.FuncDecl:
		nodes = []ast.Node{r}
	case []ast.Decl:
		for _, d := range r {
			if gen, ok := d.(*ast.GenDecl); ok {
				nodes = append(nodes, gen)
			}
		}
	}
	inspect := func(f func(ast.Node) bool) {
		for _, n := range nodes {
			ast.Inspect(n, f)
		}
	}
	inspect(func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ValueSpec:
			if len(s.Names) == len(s.Values) {
				for i, id := range s.Names {
					if paths := literalPaths(s.Values[i], names); len(paths) == 1 {
						names[id.Name] = paths
					}
				}
			}
		case *ast.AssignStmt:
			if len(s.Lhs) != 1 || len(s.Rhs) != 1 {
				return true
			}
			if id, ok := s.Lhs[0].(*ast.Ident); ok {
				if paths := literalPaths(s.Rhs[0], names); len(paths) == 1 {
					names[id.Name] = paths
				}
			}
		case *ast.RangeStmt:
			list, ok := s.X.(*ast.CompositeLit)
			if !ok {
				return true
			}
			var keys, values []string
			for _, el := range list.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					keys = append(keys, literalPaths(kv.Key, names)...)
					continue
				}
				values = append(values, literalPaths(el, names)...)
			}
			if id, ok := s.Key.(*ast.Ident); ok && len(keys) > 0 {
				names[id.Name] = keys
			}
			if id, ok := s.Value.(*ast.Ident); ok && len(values) > 0 {
				names[id.Name] = values
			}
		}
		return true
	})
	return names
}

// literalPaths returns the paths expr names so far: a string literal, a variable bound to some, or a
// filepath.Join that starts with such parts.
func literalPaths(expr ast.Expr, names map[string][]string) []string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return nil
		}
		return []string{s}
	case *ast.Ident:
		return names[e.Name]
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Join" {
			return nil
		}
		var parts []string
		for _, arg := range e.Args {
			paths := literalPaths(arg, names)
			if len(paths) != 1 {
				break
			}
			parts = append(parts, paths[0])
		}
		if len(parts) == 0 {
			return nil
		}
		return []string{filepath.Join(parts...)}
	}
	return nil
}

// repoFile resolves literal against the test's directory and returns its path from the repo root when
// it names something that exists inside the repo. A glob exists when it matches.
func repoFile(root, dir, literal string) (string, bool) {
	abs := literal
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(dir, literal)
	}
	matches, err := filepath.Glob(abs)
	if err != nil || len(matches) == 0 {
		return "", false
	}
	rel, err := filepath.Rel(root, matches[0])
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	if strings.ContainsAny(literal, "*?[") {
		rel = filepath.Join(filepath.Dir(rel), filepath.Base(literal))
	}
	return filepath.ToSlash(rel), true
}

// allowed says whether a test may read rel: Go source, test data, the rules and the shim the tests run, and the
// README and docs whose examples the tests run.
func allowed(rel string) bool {
	if strings.HasSuffix(rel, ".go") || slices.Contains(strings.Split(rel, "/"), "testdata") {
		return true
	}
	if rel == "README.md" || rel == "scripts/shims/claude" || rel == "rules" || strings.HasPrefix(rel, "rules/") {
		return true
	}
	dir, name := filepath.Split(rel)
	return dir == "docs/" && strings.HasSuffix(name, ".md") || rel == "docs/*.md"
}
