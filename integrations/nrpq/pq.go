package nrpq

import (
	"fmt"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/dave/dst"
	"github.com/dave/dst/decorator"
	"github.com/dave/dst/dstutil"
	"github.com/newrelic/go-easy-instrumentation/internal/codegen"
	"github.com/newrelic/go-easy-instrumentation/internal/comment"
	"github.com/newrelic/go-easy-instrumentation/internal/sqlhelpers"
	"github.com/newrelic/go-easy-instrumentation/parser"
)

const (
	// LibpqImportPath is the import path for the lib/pq PostgreSQL driver.
	LibpqImportPath = "github.com/lib/pq"
	// NrpqImportPath is the import path for the New Relic nrpq PostgreSQL driver wrapper.
	NrpqImportPath = "github.com/newrelic/go-agent/v3/integrations/nrpq"

	postgresDriver = `"postgres"`
	// nrpostgresDriver is the driver nrpq registers, in the init function of
	// https://github.com/newrelic/go-agent/blob/master/v3/integrations/nrpq/nrpq.go.
	nrpostgresDriver = `"nrpostgres"`
	// legacyNRPQDriver is the driver name v1.3.0 of this tool wrote in place of "postgres". No
	// driver is registered under it, so sql.Open fails with `sql: unknown driver "nrpq"`.
	legacyNRPQDriver = `"nrpq"`
)

// driverState classifies what we found at a `sql.Open(...)` site.
type driverState int

const (
	driverNone        driverState = iota // not a sql.Open call we recognize
	driverPostgres                       // sql.Open("postgres", ...) — needs swapping
	driverAlreadyNRPQ                    // sql.Open("nrpostgres", ...) — already instrumented, skip
	driverLegacyNRPQ                     // sql.Open("nrpq", ...) — written by v1.3.0 of this tool, needs fixing
)

// pqOpenScan is the result of a single pass over a function body looking for the postgres open.
type pqOpenScan struct {
	state     driverState
	index     int           // index into body.List of the matching statement (-1 if state == driverNone)
	dbVar     string        // LHS variable name; "_" if blank identifier
	driverArg *dst.BasicLit // pointer into the AST so callers can mutate the driver name in place
}

// scanForPostgresOpen walks body and returns the first sql.Open call whose driver string is
// "postgres" (instrumentable), "nrpostgres" (already instrumented) or "nrpq" (the unregistered name
// v1.3.0 of this tool wrote). The result distinguishes the states so callers can act on each.
func scanForPostgresOpen(body *dst.BlockStmt) pqOpenScan {
	if body == nil {
		return pqOpenScan{state: driverNone, index: -1}
	}
	for i, stmt := range body.List {
		dbVar, driverArg := sqlhelpers.DetectSQLOpen(stmt)
		if driverArg == nil {
			continue
		}
		switch driverArg.Value {
		case nrpostgresDriver:
			return pqOpenScan{state: driverAlreadyNRPQ, index: i, dbVar: dbVar, driverArg: driverArg}
		case postgresDriver:
			return pqOpenScan{state: driverPostgres, index: i, dbVar: dbVar, driverArg: driverArg}
		case legacyNRPQDriver:
			return pqOpenScan{state: driverLegacyNRPQ, index: i, dbVar: dbVar, driverArg: driverArg}
		}
	}
	return pqOpenScan{state: driverNone, index: -1}
}

// importNrpq makes the package import nrpq, which registers the "nrpostgres" driver, once the driver
// of a sql.Open call in file was swapped, and records the import so that its module is required.
//
// If the package imports nrpq already, nothing else is changed. If it has a blank lib/pq import, that
// import is replaced, preferably the one in file: nrpq imports lib/pq itself, so "postgres" stays
// registered for any database still opened with it. Otherwise lib/pq is imported by another package,
// such as main, and a blank nrpq import is added to file; without it "nrpostgres" would be registered
// nowhere, and sql.Open would fail at run time with `sql: unknown driver "nrpostgres"`.
func importNrpq(manager *parser.InstrumentationManager, pkg *decorator.Package, file *dst.File) {
	manager.AddImport(NrpqImportPath)

	var libpqImport *dst.ImportSpec
	for _, f := range pkg.Syntax {
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if path == NrpqImportPath {
				return
			}
			if path == LibpqImportPath && imp.Name != nil && imp.Name.Name == "_" && (libpqImport == nil || f == file) {
				libpqImport = imp
			}
		}
	}
	if libpqImport != nil {
		libpqImport.Path.Value = strconv.Quote(NrpqImportPath)
		return
	}
	if file != nil {
		addBlankImport(file, NrpqImportPath)
	}
}

// addBlankImport adds `import _ "<path>"` to file, in its first import declaration.
func addBlankImport(file *dst.File, path string) {
	spec := &dst.ImportSpec{
		Name: dst.NewIdent("_"),
		Path: &dst.BasicLit{Kind: token.STRING, Value: strconv.Quote(path)},
	}
	file.Imports = append(file.Imports, spec)
	for _, decl := range file.Decls {
		gen, ok := decl.(*dst.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		if len(gen.Specs) == 1 && !gen.Lparen {
			gen.Lparen, gen.Rparen = true, true
		}
		// Join the group of the last import, unless that is the standard library's.
		spec.Decs.Before = dst.EmptyLine
		if n := len(gen.Specs); n > 0 {
			if last, ok := gen.Specs[n-1].(*dst.ImportSpec); ok && strings.Contains(last.Path.Value, ".") {
				spec.Decs.Before = dst.NewLine
			}
		}
		gen.Specs = append(gen.Specs, spec)
		return
	}
	file.Decls = append([]dst.Decl{&dst.GenDecl{Tok: token.IMPORT, Specs: []dst.Spec{spec}}}, file.Decls...)
}

// fileOf returns the file of pkg that holds node.
func fileOf(pkg *decorator.Package, node dst.Node) *dst.File {
	for _, file := range pkg.Syntax {
		found := false
		dst.Inspect(file, func(n dst.Node) bool {
			if n == node {
				found = true
			}
			return !found
		})
		if found {
			return file
		}
	}
	return nil
}

// findSQLExecutionStatement scans stmts starting at startIndex for the first SQL execution call
// on dbName. Returns the index, method name, and result variable, or -1/"" if not found. A
// blank-identifier LHS (`_, err := …`) is reported with an empty resultVar.
func findSQLExecutionStatement(stmts []dst.Stmt, dbName string, startIndex int) (index int, method string, resultVar string) {
	for i := startIndex; i < len(stmts); i++ {
		m := sqlhelpers.DetectSQLExecutionCall(stmts[i], dbName)
		if m == "" {
			continue
		}
		if assign, ok := stmts[i].(*dst.AssignStmt); ok && len(assign.Lhs) > 0 {
			if ident, ok := assign.Lhs[0].(*dst.Ident); ok && ident.Name != "_" {
				resultVar = ident.Name
			}
		}
		return i, m, resultVar
	}
	return -1, "", ""
}

// InstrumentPQHandler instruments PostgreSQL database operations by swapping the driver name to
// "nrpostgres" and, when both the open and a SQL execution call live in the same function body, also
// wrapping the execution with a New Relic transaction. The driver swap runs in any function
// (named or literal); the transaction wrap only runs in main, where the agent variable is in
// scope.
func InstrumentPQHandler(manager *parser.InstrumentationManager, c *dstutil.Cursor) {
	var (
		body   *dst.BlockStmt
		isMain bool
	)
	switch node := c.Node().(type) {
	case *dst.FuncDecl:
		body = node.Body
		isMain = node.Name.Name == "main"
	case *dst.FuncLit:
		body = node.Body
	default:
		return
	}
	if body == nil {
		return
	}

	scan := scanForPostgresOpen(body)
	if scan.state != driverPostgres && scan.state != driverLegacyNRPQ {
		return
	}

	pkg := manager.GetDecoratorPackage()
	if pkg == nil {
		return
	}
	scan.driverArg.Value = nrpostgresDriver
	importNrpq(manager, pkg, fileOf(pkg, c.Node()))

	// An open with "nrpq" was instrumented by v1.3.0 of this tool, which also wrapped its query in a
	// transaction; only the driver name needs fixing.
	if scan.state == driverLegacyNRPQ {
		comment.Info(pkg, body.List[scan.index], scan.driverArg,
			`the driver name "nrpq" was changed to "nrpostgres", the name the nrpq driver is registered under.`,
			`No driver is registered as "nrpq", so sql.Open failed with: sql: unknown driver "nrpq".`)
		return
	}

	// Transaction wrap only runs in main (agent variable is in scope) and requires a usable
	// DB handle (a blank-identifier LHS can't be referenced by a later execution call).
	if !isMain || scan.dbVar == "" || scan.dbVar == "_" {
		return
	}
	wrapWithTransaction(manager, body, scan.index, scan.dbVar)
}

// wrapWithTransaction inserts a New Relic transaction around the first SQL execution call on
// dbName that follows openIdx. No-op if no execution call is found.
func wrapWithTransaction(manager *parser.InstrumentationManager, body *dst.BlockStmt, openIdx int, dbName string) {
	execIdx, methodName, resultVar := findSQLExecutionStatement(body.List, dbName, openIdx+1)
	if execIdx == -1 {
		return
	}

	txnName := codegen.DefaultTransactionVariable

	lastUsage := sqlhelpers.FindLastUsageOfExecutionResult(body.List, resultVar, execIdx)

	sqlhelpers.ReplaceSQLMethodWithContext(body.List[execIdx], codegen.DefaultContextParameter)

	// Insert nrTxn.End() immediately after the last usage of the result variable:
	//   row.Scan(...)   <- lastUsage
	//   nrTxn.End()    <- inserted here
	body.List = slices.Concat(body.List[:lastUsage+1], []dst.Stmt{codegen.EndTransaction(txnName)}, body.List[lastUsage+1:])

	// Insert transaction start and context before the (now context-aware) SQL execution:
	//   nrTxn := NewRelicAgent.StartTransaction("postgres/QueryRow")   <- inserted
	//   ctx := newrelic.NewContext(context.Background(), nrTxn)        <- inserted
	//   row := db.QueryRowContext(ctx, ...)                            <- execIdx
	body.List = slices.Concat(body.List[:execIdx], []dst.Stmt{
		codegen.StartTransaction(manager.AgentVariableName(), txnName, fmt.Sprintf("postgres/%s", methodName), false),
		createContextWithTransaction(txnName),
	}, body.List[execIdx:])

	manager.AddImport(codegen.NewRelicAgentImportPath)
}
