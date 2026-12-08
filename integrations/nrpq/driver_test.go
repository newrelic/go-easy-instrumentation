package nrpq

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dave/dst/decorator"
	"github.com/dave/dst/decorator/resolver/gopackages"
	"github.com/newrelic/go-easy-instrumentation/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// TestInstrumentPQHandlerOpenInAnotherPackage checks that a package that opens a PostgreSQL database
// imports nrpq when lib/pq is imported by another package, here main. Without that import
// "nrpostgres" is registered nowhere, and the instrumented application fails at run time with
// `sql: unknown driver "nrpostgres"`.
func TestInstrumentPQHandlerOpenInAnotherPackage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping tests that load packages in short mode")
	}

	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module testapp\n\ngo 1.24\n",
		"main.go": `package main

import (
	"log"

	_ "github.com/lib/pq"

	"testapp/store"
)

func main() {
	db, err := store.Open()
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
}
`,
		"store/store.go": `package store

import "database/sql"

func Open() (*sql.DB, error) {
	db, err := sql.Open("postgres", "postgres://localhost/x")
	if err != nil {
		return nil, err
	}
	return db, nil
}
`,
	}
	for name, contents := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o644))
	}

	// lib/pq is not resolvable here; the packages load with an error, as an application missing
	// a dependency does, and their syntax is still complete.
	pkgs, err := decorator.Load(&packages.Config{Dir: dir, Mode: packages.LoadSyntax}, "./...")
	require.NoError(t, err)
	require.Len(t, pkgs, 2)

	manager := parser.NewInstrumentationManager(pkgs, "", "NewRelicAgent", filepath.Join(dir, "out.diff"), dir)
	importsAdded := map[string]map[string]bool{}
	for _, pkg := range pkgs {
		importsAdded[pkg.PkgPath] = map[string]bool{}
		manager.SetPackageState(pkg.ID, &parser.PackageState{Pkg: pkg, ImportsAdded: importsAdded[pkg.PkgPath]})
	}
	manager.LoadStatelessTracingFunctions(InstrumentPQHandler)
	require.NoError(t, manager.InstrumentApplication())

	out := map[string]string{}
	for _, pkg := range pkgs {
		r := decorator.NewRestorerWithImports(pkg.Dir, gopackages.New(pkg.Dir))
		var buf bytes.Buffer
		require.NoError(t, r.Fprint(&buf, pkg.Syntax[0]))
		out[pkg.PkgPath] = buf.String()
	}

	assert.Equal(t, files["main.go"], out["testapp"], "main imports lib/pq and opens no database, so it is left as it is")
	assert.Equal(t, `package store

import (
	"database/sql"

	_ "github.com/newrelic/go-agent/v3/integrations/nrpq"
)

func Open() (*sql.DB, error) {
	db, err := sql.Open("nrpostgres", "postgres://localhost/x")
	if err != nil {
		return nil, err
	}
	return db, nil
}
`, out["testapp/store"])

	assert.True(t, importsAdded["testapp/store"][NrpqImportPath], "the nrpq module must be required by the package that imports it")
	assert.Empty(t, importsAdded["testapp"])
}

// TestNrpostgresIsTheDriverNrpqRegisters pins the driver name sql.Open is given to the name nrpq
// registers its driver under, in the init function of
// https://github.com/newrelic/go-agent/blob/master/v3/integrations/nrpq/nrpq.go:
//
//	sql.Register("nrpostgres", newrelic.InstrumentSQLDriver(&pq.Driver{}, baseBuilder))
//
// v1.3.0 wrote "nrpq", which no driver is registered under. When a copy of nrpq is in the module
// cache, its source is checked as well.
func TestNrpostgresIsTheDriverNrpqRegisters(t *testing.T) {
	assert.Equal(t, `"nrpostgres"`, nrpostgresDriver)

	gomodcache, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Skipf("go env GOMODCACHE: %v", err)
	}
	sources, _ := filepath.Glob(filepath.Join(strings.TrimSpace(string(gomodcache)),
		"github.com", "newrelic", "go-agent", "v3", "integrations", "nrpq@*", "nrpq.go"))
	if len(sources) == 0 {
		t.Skip("nrpq is not in the module cache")
	}

	register := regexp.MustCompile(`sql\.Register\(("[^"]*")`)
	for _, source := range sources {
		contents, err := os.ReadFile(source)
		require.NoError(t, err)
		registered := register.FindAllSubmatch(contents, -1)
		if assert.NotEmpty(t, registered, "%s registers no driver", source) {
			for _, m := range registered {
				name, err := strconv.Unquote(string(m[1]))
				require.NoError(t, err)
				assert.Equal(t, nrpostgresDriver, strconv.Quote(name), "driver registered by %s", source)
			}
		}
	}
}
