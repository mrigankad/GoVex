package clientjs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Package holds the components of one package of generated code.
type Package struct {
	Name       string // Such as ui
	ImportPath string
	Components []Component
}

type listed struct {
	ImportPath, Dir, Name string
	GoFiles               []string
	ImportMap             map[string]string
}

// TranslateDir translates every component Vex generated below genDir. dir is where the
// go command runs, and env its environment (nil for the current one).
func TranslateDir(dir, genDir string, env []string) ([]Package, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Dir,Name,GoFiles,ImportMap", "./...")
	cmd.Dir, cmd.Env = dir, env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w\n%s", err, strings.TrimSpace(stderr.String()))
	}
	im := &importer{fset: token.NewFileSet(), listed: map[string]*listed{}, done: map[string]*types.Package{"unsafe": types.Unsafe}}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		p := &listed{}
		if err := dec.Decode(p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		im.listed[p.ImportPath] = p
	}

	genDir, err = filepath.Abs(genDir)
	if err != nil {
		return nil, err
	}
	var pkgs []Package
	for path, p := range im.listed {
		rel, err := filepath.Rel(genDir, p.Dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		pkg, files, err := im.check(p, info)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if comps := Translate(files, pkg, info); len(comps) > 0 {
			pkgs = append(pkgs, Package{Name: p.Name, ImportPath: path, Components: comps})
		}
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].ImportPath < pkgs[j].ImportPath })
	return pkgs, nil
}

// importer type checks dependencies from source. It only needs their declarations, so
// it skips function bodies and does not mind errors in them: a package written for a
// newer Go than this binary was built with still works.
type importer struct {
	fset   *token.FileSet
	listed map[string]*listed
	done   map[string]*types.Package
}

type importerFor struct {
	*importer
	importMap map[string]string
}

func (im importerFor) Import(path string) (*types.Package, error) {
	if mapped, ok := im.importMap[path]; ok {
		path = mapped
	}
	if p := im.done[path]; p != nil {
		return p, nil
	}
	l := im.listed[path]
	if l == nil {
		return nil, fmt.Errorf("package %s not found", path)
	}
	p, _, err := im.check(l, nil)
	im.done[path] = p
	return p, err
}

func (im *importer) check(l *listed, info *types.Info) (*types.Package, []*ast.File, error) {
	var files []*ast.File
	for _, name := range l.GoFiles {
		f, err := parser.ParseFile(im.fset, filepath.Join(l.Dir, name), nil, parser.SkipObjectResolution)
		if f == nil {
			return nil, nil, err
		}
		files = append(files, f)
	}
	var firstErr error
	conf := types.Config{
		Importer:         importerFor{im, l.ImportMap},
		IgnoreFuncBodies: info == nil,
		FakeImportC:      true,
		Error: func(err error) {
			if firstErr == nil {
				firstErr = err
			}
		},
	}
	pkg, _ := conf.Check(l.ImportPath, im.fset, files, info)
	if info == nil {
		firstErr = nil
	}
	return pkg, files, firstErr
}

// JS returns one script with the runtime and every translated component of pkgs. It
// defines goxComponents, a map from "package.Constructor" to the function.
func JS(pkgs []Package) string {
	var b, index strings.Builder
	b.WriteString(Runtime)
	for i, p := range pkgs {
		for _, c := range p.Components {
			if c.JS == "" {
				continue
			}
			name := fmt.Sprintf("%s$%d", c.Name, i)
			b.WriteString(strings.Replace(c.JS, "function "+c.Name+"(", "function "+name+"(", 1))
			fmt.Fprintf(&index, "  %q: %s,\n", p.Name+"."+c.Name, name)
		}
	}
	b.WriteString("const goxComponents = {\n" + index.String() + "};\n")
	return b.String()
}
