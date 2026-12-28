package main

// How the code is divided into features, checked by reading the code itself.
// See "A folder for each feature" in the plan.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// shared is what every feature may use.
var shared = []string{"apierr", "auth", "system", "pluginkit"}

type feature struct {
	name string
	uses []string
}

// features are the folders under internal/, from the bottom up, and the ones
// each may use besides the shared ones and webapi.
var features = []feature{
	{"webapi", nil},
	{"branding", nil},
	{"sso", nil},
	{"catalog", nil},
	{"platform", []string{"catalog"}},
	{"server", []string{"catalog", "platform"}},
	{"backup", []string{"catalog", "platform", "server"}},
	{"schedule", []string{"catalog", "platform", "server"}},
	{"content", []string{"catalog", "platform", "server"}},
	{"modpack", []string{"catalog", "platform", "server", "content"}},
	{"player", []string{"catalog", "platform", "server"}},
	{"logs", []string{"catalog", "platform", "server"}},
	{"commands", []string{"catalog", "platform", "server"}},
	{"optimize", []string{"catalog", "platform", "server"}},
	{"files", []string{"catalog", "platform", "server", "content"}},
	{"world", []string{"catalog", "platform", "server", "content", "modpack"}},
	{"packlink", []string{"catalog", "platform", "server", "content", "modpack"}},
	{"update", []string{"catalog", "platform", "server", "backup", "content", "modpack"}},
	{"extension", []string{"catalog", "platform", "server", "backup", "content", "update"}},
	{"network", []string{"catalog", "platform", "server", "backup", "content", "modpack", "world", "update", "extension"}},
	{"forward", []string{"catalog", "platform", "server", "network"}},
	{"mcp", []string{"catalog", "platform", "server", "backup", "content", "modpack", "optimize", "packlink", "update", "extension", "network"}},
}

// featureOf is the feature a file of the panel belongs to: its folder under
// internal/, or "main", which may use everything.
func featureOf(file string) string {
	dir := filepath.Dir(file)
	switch name := filepath.Base(dir); {
	case slices.Contains(shared, name):
		return name
	case slices.ContainsFunc(features, func(f feature) bool { return f.name == name }):
		return name
	case filepath.Base(file) == "main.go" && filepath.Base(filepath.Dir(dir)) != "internal":
		return "main"
	}
	return ""
}

func mayUse(from, to string) bool {
	if from == to || from == "main" || slices.Contains(shared, to) {
		return true
	}
	for _, f := range features {
		if f.name == from {
			return to == "webapi" || slices.Contains(f.uses, to)
		}
	}
	return false
}

// goPackage is one of this program's packages, read and type-checked.
type goPackage struct {
	path  string
	files []*ast.File
	info  *types.Info
}

type goCode struct {
	fset     *token.FileSet
	packages []goPackage
}

// readCode reads the panel's code, without its tests.
var readCode = sync.OnceValues(func() (goCode, error) {
	code := goCode{fset: token.NewFileSet()}
	list := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,GoFiles,Export,Module", ".")
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		return code, fmt.Errorf("go list: %w: %s", err, stderr.String())
	}
	type listed struct {
		ImportPath, Dir, Export string
		GoFiles                 []string
		Module                  *struct{ Path string }
	}
	exports := map[string]string{}
	var ours []listed
	for d := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listed
		if err := d.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return code, err
		}
		exports[p.ImportPath] = p.Export
		if p.Module != nil && p.Module.Path == "craftwarden" {
			ours = append(ours, p)
		}
	}
	imports := importer.ForCompiler(code.fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	for _, p := range ours {
		pkg := goPackage{path: p.ImportPath, info: &types.Info{
			Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}}
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(code.fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return code, err
			}
			pkg.files = append(pkg.files, f)
		}
		conf := types.Config{Importer: imports}
		if _, err := conf.Check(p.ImportPath, code.fset, pkg.files, pkg.info); err != nil {
			return code, err
		}
		code.packages = append(code.packages, pkg)
	}
	return code, nil
})

func allCode(t *testing.T) goCode {
	t.Helper()
	code, err := readCode()
	must(t, err)
	return code
}

// named is a method's or field's type, and the name itself for anything else.
func named(obj types.Object) string {
	if f, ok := obj.(*types.Func); ok {
		if r := f.Signature().Recv(); r != nil {
			return receiver(r.Type()) + "." + f.Name()
		}
	}
	return obj.Name()
}

func receiver(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name()
	}
	return t.String()
}

// TestFeaturesUseOnlyWhatTheyMay compares every use of one feature's code by
// another with the table above. Go itself refuses a circle, and another
// feature's private names, which most locks are. Two are public: network takes
// extension.Host.Admin on purpose, and auth.Auth.Mu is for tests only.
func TestFeaturesUseOnlyWhatTheyMay(t *testing.T) {
	code := allCode(t)
	for _, pkg := range code.packages {
		for _, file := range pkg.files {
			name := code.fset.Position(file.Pos()).Filename
			from := featureOf(name)
			if from == "" {
				t.Errorf("%s belongs to no feature: only main.go stays in the top folder, and a new folder goes in the table", name)
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj := pkg.info.Uses[id]
				if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() == pkg.path || !strings.HasPrefix(obj.Pkg().Path(), "craftwarden") {
					return true
				}
				if to := filepath.Base(obj.Pkg().Path()); !mayUse(from, to) {
					t.Errorf("%s: %s uses %s: %s, which the plan's table does not allow", code.fset.Position(id.Pos()), from, to, named(obj))
				}
				return true
			})
		}
	}
}

// TestOnlyTestsReachInside keeps the panel from using what a testing.go offers
// to tests, which goes around every check.
func TestOnlyTestsReachInside(t *testing.T) {
	code := allCode(t)
	inside := map[string]bool{}
	for _, pkg := range code.packages {
		for _, file := range pkg.files {
			if filepath.Base(code.fset.Position(file.Pos()).Filename) != "testing.go" {
				continue
			}
			for _, d := range file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok {
					inside[pkg.info.Defs[f.Name].(*types.Func).FullName()] = true
				}
			}
		}
	}
	if len(inside) == 0 {
		t.Fatal("found nothing for tests")
	}
	for _, pkg := range code.packages {
		for id, obj := range pkg.info.Uses {
			if f, ok := obj.(*types.Func); ok && inside[f.FullName()] {
				t.Errorf("%s uses %s", code.fset.Position(id.Pos()), f.FullName())
			}
		}
	}
}

// TestRecordedMessages records every message a person can be shown for an
// error, wherever in the code it is.
func TestRecordedMessages(t *testing.T) {
	code := allCode(t)
	makes := []string{"New", "Conflict", "Invalid", "Errorf"}
	var out []string
	for _, pkg := range code.packages {
		for _, file := range pkg.files {
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var id *ast.Ident
				switch f := call.Fun.(type) {
				case *ast.Ident:
					id = f
				case *ast.SelectorExpr:
					id = f.Sel
				default:
					return true
				}
				if !slices.Contains(makes, id.Name) {
					return true
				}
				for _, arg := range call.Args {
					out = append(out, texts(pkg.info, arg)...)
				}
				return true
			})
		}
	}
	slices.Sort(out)
	recorded(t, "messages.txt", strings.Join(slices.Compact(out), "\n"))
}

// texts are the constant strings in an expression.
func texts(info *types.Info, e ast.Expr) (out []string) {
	ast.Inspect(e, func(n ast.Node) bool {
		x, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if tv := info.Types[x]; tv.Value != nil {
			if tv.Value.Kind() == constant.String {
				out = append(out, fmt.Sprintf("%q", constant.StringVal(tv.Value)))
			}
			return false
		}
		_, inner := n.(*ast.CallExpr)
		return !inner || n == e
	})
	return out
}

var jsonTag = regexp.MustCompile(`^[^,]*`)

// TestRecordedFields records the JSON fields of every struct that has any,
// without the Go names, which may change: what is saved, sent and accepted.
func TestRecordedFields(t *testing.T) {
	code := allCode(t)
	var out []string
	for _, pkg := range code.packages {
		for _, file := range pkg.files {
			ast.Inspect(file, func(n ast.Node) bool {
				s, ok := n.(*ast.StructType)
				if !ok {
					return true
				}
				var fields []string
				for _, f := range s.Fields.List {
					if f.Tag == nil {
						continue
					}
					tag, ok := reflect.StructTag(strings.Trim(f.Tag.Value, "`")).Lookup("json")
					if !ok || jsonTag.FindString(tag) == "-" {
						continue
					}
					fields = append(fields, tag+" "+kindOf(pkg.info.Types[f.Type].Type))
				}
				if len(fields) > 0 {
					out = append(out, strings.Join(fields, "; "))
				}
				return true
			})
		}
	}
	slices.Sort(out)
	recorded(t, "fields.txt", strings.Join(slices.Compact(out), "\n"))
}

// kindOf is a type as JSON has it.
func kindOf(t types.Type) string {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Name()
	case *types.Pointer:
		return "*" + kindOf(u.Elem())
	case *types.Slice:
		return "[]" + kindOf(u.Elem())
	case *types.Array:
		return "[]" + kindOf(u.Elem())
	case *types.Map:
		return "map[" + kindOf(u.Key()) + "]" + kindOf(u.Elem())
	case *types.Struct:
		if n, ok := t.(*types.Named); ok && n.Obj().Pkg().Path() == "time" {
			return "time"
		}
		return "{}"
	}
	return "any"
}
