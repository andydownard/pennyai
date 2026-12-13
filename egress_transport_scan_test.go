package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The egress guard (egress_guard_test.go) wraps http.DefaultTransport. A client
// that builds its own http.Transport, or sets Client.Transport to anything but
// nil or defaultClientTransport{}, would bypass it and could reach a real host
// from the suite. This test scans the non-test Go source for either.

// transportViolations reports every place in src (one Go file) that builds an
// http.Transport or sets a Transport to something other than nil or
// defaultClientTransport{}.
func transportViolations(fset *token.FileSet, filename string, src any) ([]string, error) {
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	httpName := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "net/http" {
			httpName = "http"
			if imp.Name != nil {
				httpName = imp.Name.Name
			}
		}
	}
	if httpName == "" || httpName == "_" {
		return nil, nil
	}
	isHTTP := func(e ast.Expr, sel string) bool {
		s, ok := e.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != sel {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		return ok && id.Name == httpName
	}
	allowed := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		switch v := e.(type) {
		case *ast.Ident:
			return v.Name == "nil"
		case *ast.CompositeLit:
			id, ok := v.Type.(*ast.Ident)
			return ok && id.Name == "defaultClientTransport" && len(v.Elts) == 0
		}
		return false
	}
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, fset.Position(n.Pos()).String()+": "+what)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CompositeLit:
			if isHTTP(v.Type, "Transport") {
				report(v, "builds its own http.Transport")
			}
			if isHTTP(v.Type, "Client") {
				for _, el := range v.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Transport" && !allowed(kv.Value) {
						report(kv, "sets http.Client Transport to something other than nil or defaultClientTransport{}")
					}
				}
			}
		case *ast.CallExpr:
			if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 && isHTTP(v.Args[0], "Transport") {
				report(v, "builds its own http.Transport with new")
			}
		case *ast.AssignStmt:
			for i, lhs := range v.Lhs {
				if isHTTP(lhs, "DefaultTransport") {
					report(v, "replaces http.DefaultTransport")
					continue
				}
				s, ok := lhs.(*ast.SelectorExpr)
				if !ok || s.Sel.Name != "Transport" {
					continue
				}
				if len(v.Rhs) != len(v.Lhs) || !allowed(v.Rhs[i]) {
					report(v, "sets a Transport to something other than nil or defaultClientTransport{}")
				}
			}
		}
		return true
	})
	return out, nil
}

func TestEgressGuard_NoProductionCodeBypassesDefaultTransport(t *testing.T) {
	fset := token.NewFileSet()
	scanned := 0
	var all []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != "." && (name == "node_modules" || name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		v, err := transportViolations(fset, path, nil)
		if err != nil {
			return err
		}
		scanned++
		all = append(all, v...)
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if scanned < 10 {
		t.Fatalf("scanned only %d Go files; the walk is not finding the source", scanned)
	}
	for _, v := range all {
		t.Errorf("%s: every HTTP client must leave Transport nil (or use defaultClientTransport{}) so it goes through http.DefaultTransport and the test egress guard", v)
	}
}

// The scanner must catch each form it claims to, and pass the allowed ones.
func TestEgressGuard_TransportScannerCatchesEachForm(t *testing.T) {
	bad := map[string]string{
		"literal":         `c := &http.Client{Transport: &http.Transport{}}`,
		"value literal":   `t := http.Transport{}; _ = t`,
		"new":             `t := new(http.Transport); _ = t`,
		"client field":    `c := &http.Client{Transport: myRT{}}; _ = c`,
		"assign":          `var c http.Client; c.Transport = myRT{}`,
		"default replace": `http.DefaultTransport = myRT{}`,
		"aliased import":  `c := &nethttp.Client{Transport: &nethttp.Transport{}}; _ = c`,
	}
	for name, body := range bad {
		imp := `"net/http"`
		if strings.Contains(body, "nethttp") {
			imp = `nethttp "net/http"`
		}
		src := "package p\nimport " + imp + "\ntype myRT struct{}\nfunc f() {\n" + body + "\n}\n"
		v, err := transportViolations(token.NewFileSet(), name+".go", src)
		if err != nil {
			t.Fatalf("%s: parse: %v", name, err)
		}
		if len(v) == 0 {
			t.Errorf("%s: scanner missed %q", name, body)
		}
	}
	good := []string{
		`c := &http.Client{Timeout: 5}; _ = c`,
		`c := &http.Client{Transport: nil}; _ = c`,
		`c := &http.Client{Transport: defaultClientTransport{}}; _ = c`,
		`var c http.Client; c.Transport = nil`,
		`_ = http.DefaultTransport`,
	}
	for _, body := range good {
		src := "package p\nimport \"net/http\"\ntype defaultClientTransport struct{}\nfunc f() {\n" + body + "\n}\n"
		v, err := transportViolations(token.NewFileSet(), "good.go", src)
		if err != nil {
			t.Fatalf("parse %q: %v", body, err)
		}
		if len(v) != 0 {
			t.Errorf("scanner flagged allowed code %q: %v", body, v)
		}
	}
}
