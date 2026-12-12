// Package storagecheck is the analyzer that keeps database access behind the
// storage facade (ADR-0021).
//
// It runs with the test suite and reports, in every package outside the
// facade, five ways of going around it:
//
//   - import: importing database/sql, a database driver or a Bun dialect or driver;
//   - rawpool: using anything declared in database/sql, including the raw
//     connection pool Bun exposes through embedding;
//   - rawexec: executing SQL text or opening connections and transactions
//     directly on a Bun DB, Tx or Conn;
//   - querytext: passing non-constant text to one of Bun's text parameters;
//   - safetext: converting non-constant text to Bun's verbatim-SQL Safe type.
//
// The facade is <module>/internal/storage and the engine and test-support
// packages beneath it. There is no allowlist and no suppression comment: code
// that needs something the facade lacks gets a facade method.
package storagecheck

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

const (
	storageSegment = "/internal/storage"
	bunPath        = "github.com/uptrace/bun"
	bunSchemaPath  = "github.com/uptrace/bun/schema"
	sqlPath        = "database/sql"
	reportSuffix   = " - use the storage facade"
)

// Analyzer reports database access that goes around the storage facade.
var Analyzer = &analysis.Analyzer{
	Name:     "storagecheck",
	Doc:      "reports database access that goes around the storage facade (ADR-0021)",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

// facadeSubpackages are the packages below <module>/internal/storage that are
// part of the facade. Any other package there is checked.
var facadeSubpackages = map[string]bool{
	"storagetest":     true,
	"containertest":   true,
	"postgres":        true,
	"postgres/pgtest": true,
	"mssql":           true,
	"oracle":          true,
	"mysql":           true,
	"storagecheck":    true,
}

// forbiddenImports are matched by prefix.
var forbiddenImports = []string{
	"database/sql",
	"database/sql/driver",
	"github.com/jackc/pgx",
	"github.com/microsoft/go-mssqldb",
	"github.com/sijms/go-ora",
	"github.com/go-sql-driver/mysql",
	"github.com/lib/pq",
	"github.com/godror/godror",
	"github.com/uptrace/bun/dialect/",
	"github.com/uptrace/bun/driver/",
}

// rawExecMethods run SQL text or open connections and transactions.
var rawExecMethods = map[string]bool{
	"NewRaw":          true,
	"ExecContext":     true,
	"QueryContext":    true,
	"QueryRowContext": true,
	"Exec":            true,
	"Query":           true,
	"QueryRow":        true,
	"Conn":            true,
	"Begin":           true,
	"BeginTx":         true,
	"RunInTx":         true,
	"Prepare":         true,
	"PrepareContext":  true,
}

// rawExecReceivers are the Bun types whose raw methods are reported.
var rawExecReceivers = map[string]bool{
	"DB":    true,
	"Tx":    true,
	"Conn":  true,
	"IDB":   true,
	"IConn": true,
}

// allArgs marks a method whose every string argument is a name, not query text.
const allArgs = -1

// nameParams maps a Bun method to the index of its parameter that takes a
// column, table or relation name rather than query text.
var nameParams = map[string]int{
	"Column":           allArgs,
	"ExcludeColumn":    allArgs,
	"Table":            allArgs,
	"OrderBy":          0,
	"Relation":         0,
	"RelationWithOpts": 0,
	"With":             0,
	"WithRecursive":    0,
	"SetColumn":        0,
	"Value":            0,
}

// isFacade reports whether pkgPath is part of the storage facade. An external
// test package (path ending in _test) belongs to the package it tests.
func isFacade(pkgPath string) bool {
	pkgPath = strings.TrimSuffix(pkgPath, "_test")
	idx := strings.Index(pkgPath, storageSegment)
	for idx >= 0 {
		rest := pkgPath[idx+len(storageSegment):]
		if rest == "" {
			return true
		}
		if strings.HasPrefix(rest, "/") {
			return facadeSubpackages[rest[1:]]
		}
		next := strings.Index(rest, storageSegment)
		if next < 0 {
			return false
		}
		idx += len(storageSegment) + next
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	if isFacade(pass.Pkg.Path()) {
		return nil, nil
	}
	insp, ok := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	if !ok {
		return nil, nil
	}
	checkImports(pass)
	nodes := []ast.Node{(*ast.Ident)(nil), (*ast.CallExpr)(nil)}
	insp.Preorder(nodes, func(n ast.Node) {
		switch n := n.(type) {
		case *ast.Ident:
			checkRawPool(pass, n)
		case *ast.CallExpr:
			checkRawExec(pass, n)
			checkQueryText(pass, n)
			checkSafeText(pass, n)
		}
	})
	return nil, nil
}

func report(pass *analysis.Pass, node ast.Node, rule, format string, args ...any) {
	pass.ReportRangef(node, rule+": "+format+reportSuffix, args...)
}

func checkImports(pass *analysis.Pass) {
	for _, file := range pass.Files {
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			for _, prefix := range forbiddenImports {
				if strings.HasPrefix(path, prefix) {
					report(pass, spec, "import", "%s is reached only through the facade", path)
					break
				}
			}
		}
	}
}

// checkRawPool reports an identifier that refers to an object declared in
// database/sql, or to an embedded field whose type is declared there.
func checkRawPool(pass *analysis.Pass, id *ast.Ident) {
	obj := pass.TypesInfo.Uses[id]
	if obj == nil {
		return
	}
	if obj.Pkg() != nil && obj.Pkg().Path() == sqlPath {
		report(pass, id, "rawpool", "%s is declared in database/sql", id.Name)
		return
	}
	field, ok := obj.(*types.Var)
	if !ok || !field.IsField() || !field.Embedded() {
		return
	}
	if named := namedType(field.Type()); named != nil && pkgPathOf(named.Obj()) == sqlPath {
		report(pass, id, "rawpool", "%s embeds database/sql's %s", id.Name, named.Obj().Name())
	}
}

// checkRawExec reports a raw method called on a Bun DB, Tx or Conn.
func checkRawExec(pass *analysis.Pass, call *ast.CallExpr) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || !rawExecMethods[sel.Sel.Name] {
		return
	}
	selection := pass.TypesInfo.Selections[sel]
	if selection == nil || selection.Kind() != types.MethodVal {
		return
	}
	named := namedType(selection.Recv())
	if named == nil || pkgPathOf(named.Obj()) != bunPath || !rawExecReceivers[named.Obj().Name()] {
		return
	}
	report(pass, sel.Sel, "rawexec", "%s on bun.%s runs SQL outside a built query", sel.Sel.Name, named.Obj().Name())
}

// checkQueryText reports a non-constant string passed to a function or method
// declared in Bun, unless the parameter takes a name rather than query text.
func checkQueryText(pass *analysis.Pass, call *ast.CallExpr) {
	fn, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
	if !ok || pkgPathOf(fn) != bunPath {
		return
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return
	}
	var exempt int
	var hasExempt bool
	if sig.Recv() != nil {
		exempt, hasExempt = nameParams[fn.Name()]
	}
	params := sig.Params()
	for i, arg := range call.Args {
		if hasExempt && (exempt == allArgs || exempt == i) {
			continue
		}
		if !takesString(sig, params, i) {
			continue
		}
		if tv, ok := pass.TypesInfo.Types[arg]; ok && tv.Value != nil {
			continue
		}
		report(pass, arg, "querytext", "argument %d of %s is not constant query text", i+1, fn.Name())
	}
}

// takesString reports whether argument i of a call to sig binds to a
// parameter (or variadic element) of type string. A spread slice (names...)
// bound to a ...string parameter counts: it is never constant.
func takesString(sig *types.Signature, params *types.Tuple, i int) bool {
	n := params.Len()
	if n == 0 {
		return false
	}
	if sig.Variadic() && i >= n-1 {
		slice, ok := params.At(n - 1).Type().(*types.Slice)
		if !ok {
			return false
		}
		return types.Identical(slice.Elem(), types.Typ[types.String])
	}
	if i >= n {
		return false
	}
	return types.Identical(params.At(i).Type(), types.Typ[types.String])
}

// checkSafeText reports a conversion of non-constant text to bun.Safe or
// schema.Safe.
func checkSafeText(pass *analysis.Pass, call *ast.CallExpr) {
	if len(call.Args) != 1 {
		return
	}
	fun, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !fun.IsType() {
		return
	}
	named := namedType(fun.Type)
	if named == nil || named.Obj().Name() != "Safe" {
		return
	}
	if path := pkgPathOf(named.Obj()); path != bunPath && path != bunSchemaPath {
		return
	}
	if tv, ok := pass.TypesInfo.Types[call.Args[0]]; ok && tv.Value != nil {
		return
	}
	report(pass, call, "safetext", "non-constant text converted to bun.Safe is emitted verbatim")
}

// namedType returns the named type t denotes, through aliases and one pointer.
func namedType(t types.Type) *types.Named {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	named, _ := t.(*types.Named)
	return named
}

func pkgPathOf(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	return obj.Pkg().Path()
}
