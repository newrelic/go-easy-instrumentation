package parser

import (
	"bytes"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dave/dst/decorator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

const sumDBNotFound = `github.com/newrelic/go-agent@v3.46.0+incompatible: verifying module: github.com/newrelic/go-agent@v3.46.0+incompatible: reading https://sum.golang.org/lookup/github.com/newrelic/go-agent@v3.46.0+incompatible: 404 Not Found
	server response: not found: `

// fakeGo simulates the go command. Commands without a response fail the way
// "go list -m" fails for a path that is not a module.
type fakeGo struct {
	responses map[string]fakeResult
	calls     []string
	dirs      []string
}

type fakeResult struct {
	out string
	err bool
}

func (f *fakeGo) run(dir, name string, args ...string) ([]byte, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, cmd)
	f.dirs = append(f.dirs, dir)

	r, ok := f.responses[cmd]
	if !ok {
		path := strings.TrimSuffix(args[len(args)-1], "@upgrade")
		return []byte("go: module " + path + `: no matching versions for query "upgrade"`), errors.New("exit status 1")
	}
	if r.err {
		return []byte(r.out), errors.New("exit status 1")
	}
	return []byte(r.out), nil
}

func listJSON(path, version string) fakeResult {
	return fakeResult{out: `{
	"Path": "` + path + `",
	"Version": "` + version + `",
	"Query": "upgrade"
}`}
}

// workspaceModFlag is how the go command rejects -mod=mod in workspace mode.
const workspaceModFlag = `go: -mod may only be set to readonly or vendor when in workspace mode, but it is set to "mod"
	Remove the -mod flag to use the default readonly value,
	or set GOWORK=off to disable workspace mode.`

func noDebug(string, ...any) {}

func TestGoGet(t *testing.T) {
	tests := []struct {
		name       string
		importPath string
		responses  map[string]fakeResult
		wantCalls  []string
		wantPinned *pinnedModule
		wantErr    []string
		oneLineErr bool // the first attempt printed a single line
	}{
		{
			name:       "first attempt succeeds without fallback",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic": {},
			},
			wantCalls: []string{"go get github.com/newrelic/go-agent/v3/newrelic"},
		},
		{
			name:       "agent package falls back to the v3 module and never the root module",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":                   {out: sumDBNotFound, err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade": listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go list -mod=mod -m -json github.com/newrelic/go-agent@upgrade":    listJSON("github.com/newrelic/go-agent", "v3.46.0+incompatible"),
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0":           {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade",
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/newrelic/go-agent/v3/newrelic",
				module:     "github.com/newrelic/go-agent/v3",
				version:    "v3.46.0",
			},
		},
		{
			name:       "nested integration module is preferred over the modules containing it",
			importPath: "github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog":                            {out: sumDBNotFound, err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@upgrade": listJSON("github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog", "v1.4.0"),
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade":                                   listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@v1.4.0":                     {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@upgrade",
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@v1.4.0",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
				module:     "github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
				version:    "v1.4.0",
			},
		},
		{
			name:       "package in a directory of a nested module walks up to that module",
			importPath: "github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp":           {out: sumDBNotFound, err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc@upgrade": listJSON("github.com/newrelic/go-agent/v3/integrations/nrgrpc", "v1.4.6"),
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp@v1.4.6":    {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc@upgrade",
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp@v1.4.6",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp",
				module:     "github.com/newrelic/go-agent/v3/integrations/nrgrpc",
				version:    "v1.4.6",
			},
		},
		{
			name:       "non New Relic module without a major version suffix",
			importPath: "github.com/sirupsen/logrus/hooks/test",
			responses: map[string]fakeResult{
				"go get github.com/sirupsen/logrus/hooks/test":                 {out: "go: some transient failure", err: true},
				"go list -mod=mod -m -json github.com/sirupsen/logrus@upgrade": listJSON("github.com/sirupsen/logrus", "v1.9.3"),
				"go get github.com/sirupsen/logrus/hooks/test@v1.9.3":          {},
			},
			wantCalls: []string{
				"go get github.com/sirupsen/logrus/hooks/test",
				"go list -mod=mod -m -json github.com/sirupsen/logrus/hooks/test@upgrade",
				"go list -mod=mod -m -json github.com/sirupsen/logrus/hooks@upgrade",
				"go list -mod=mod -m -json github.com/sirupsen/logrus@upgrade",
				"go get github.com/sirupsen/logrus/hooks/test@v1.9.3",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/sirupsen/logrus/hooks/test",
				module:     "github.com/sirupsen/logrus",
				version:    "v1.9.3",
			},
		},
		{
			name:       "non New Relic module with a major version suffix",
			importPath: "github.com/go-chi/chi/v5/middleware",
			responses: map[string]fakeResult{
				"go get github.com/go-chi/chi/v5/middleware":                 {out: "go: some transient failure", err: true},
				"go list -mod=mod -m -json github.com/go-chi/chi/v5@upgrade": listJSON("github.com/go-chi/chi/v5", "v5.2.3"),
				"go list -mod=mod -m -json github.com/go-chi/chi@upgrade":    listJSON("github.com/go-chi/chi", "v1.5.5"),
				"go get github.com/go-chi/chi/v5/middleware@v5.2.3":          {},
			},
			wantCalls: []string{
				"go get github.com/go-chi/chi/v5/middleware",
				"go list -mod=mod -m -json github.com/go-chi/chi/v5/middleware@upgrade",
				"go list -mod=mod -m -json github.com/go-chi/chi/v5@upgrade",
				"go get github.com/go-chi/chi/v5/middleware@v5.2.3",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/go-chi/chi/v5/middleware",
				module:     "github.com/go-chi/chi/v5",
				version:    "v5.2.3",
			},
		},
		{
			name:       "resolved module that is not a prefix of the import path is skipped",
			importPath: "example.com/a/b",
			responses: map[string]fakeResult{
				"go get example.com/a/b":                            {out: "go: failure", err: true},
				"go list -mod=mod -m -json example.com/a/b@upgrade": listJSON("example.com/other", "v1.0.0"),
				"go list -mod=mod -m -json example.com/a@upgrade":   listJSON("example.com/a", "v1.2.0"),
				"go get example.com/a/b@v1.2.0":                     {},
			},
			wantCalls: []string{
				"go get example.com/a/b",
				"go list -mod=mod -m -json example.com/a/b@upgrade",
				"go list -mod=mod -m -json example.com/a@upgrade",
				"go get example.com/a/b@v1.2.0",
			},
			wantPinned: &pinnedModule{importPath: "example.com/a/b", module: "example.com/a", version: "v1.2.0"},
		},
		{
			name:       "both attempts fail and the original error is returned",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":                   {out: sumDBNotFound, err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade": listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0":           {out: "go: pinned failure\n\tdetail of the failure\n", err: true},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade",
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0",
			},
			wantErr: []string{
				`failed to execute "go get github.com/newrelic/go-agent/v3/newrelic": exit status 1`,
				"reading https://sum.golang.org/lookup/github.com/newrelic/go-agent@v3.46.0+incompatible: 404 Not Found",
				`(retrying with the version pinned, "go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0", also failed: go: pinned failure detail of the failure)`,
			},
		},
		{
			name:       "the retry pins the version go.mod already requires when it is newer than the latest",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic": {out: sumDBNotFound, err: true},
				// go.mod requires v3.47.0-rc.1, newer than the latest release, v3.46.0.
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade": listJSON("github.com/newrelic/go-agent/v3", "v3.47.0-rc.1"),
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.47.0-rc.1":      {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade",
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.47.0-rc.1",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/newrelic/go-agent/v3/newrelic",
				module:     "github.com/newrelic/go-agent/v3",
				version:    "v3.47.0-rc.1",
			},
		},
		{
			name:       "workspace mode: the queries are retried without -mod=mod",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":                            {out: sumDBNotFound, err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade": {out: workspaceModFlag, err: true},
				"go list -m -json github.com/newrelic/go-agent/v3@upgrade":                   listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0":                    {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -m -json github.com/newrelic/go-agent/v3@upgrade",
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0",
			},
			wantPinned: &pinnedModule{
				importPath: "github.com/newrelic/go-agent/v3/newrelic",
				module:     "github.com/newrelic/go-agent/v3",
				version:    "v3.46.0",
			},
		},
		{
			name:       "GOPROXY=off: the reason no module is found is shown",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":                            {out: "go: github.com/newrelic/go-agent/v3/newrelic: module lookup disabled by GOPROXY=off", err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade": {out: "go: github.com/newrelic/go-agent/v3/newrelic@upgrade: module lookup disabled by GOPROXY=off", err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade":          {out: "go: github.com/newrelic/go-agent/v3@upgrade: module lookup disabled by GOPROXY=off", err: true},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade",
			},
			wantErr: []string{
				`failed to execute "go get github.com/newrelic/go-agent/v3/newrelic": exit status 1`,
				"(could not resolve a version of github.com/newrelic/go-agent/v3/newrelic to retry with: no module providing github.com/newrelic/go-agent/v3/newrelic was found; tried github.com/newrelic/go-agent/v3/newrelic, github.com/newrelic/go-agent/v3; " +
					"go list -m github.com/newrelic/go-agent/v3@upgrade: go: github.com/newrelic/go-agent/v3@upgrade: module lookup disabled by GOPROXY=off)",
			},
			oneLineErr: true,
		},
		{
			name:       "no providing module is found and the original error is returned",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":                {out: sumDBNotFound, err: true},
				"go list -mod=mod -m -json github.com/newrelic/go-agent@upgrade": listJSON("github.com/newrelic/go-agent", "v3.46.0+incompatible"),
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/newrelic@upgrade",
				"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade",
			},
			wantErr: []string{
				`failed to execute "go get github.com/newrelic/go-agent/v3/newrelic": exit status 1`,
				"404 Not Found",
				"(could not resolve a version of github.com/newrelic/go-agent/v3/newrelic to retry with: no module providing",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeGo{responses: tt.responses}
			var debug []string
			debugf := func(format string, args ...any) { debug = append(debug, format) }

			pinned, err := goGet(fake.run, "/app", tt.importPath, debugf)

			assert.Equal(t, tt.wantCalls, fake.calls)
			for _, dir := range fake.dirs {
				assert.Equal(t, "/app", dir)
			}
			assert.Equal(t, tt.wantPinned, pinned)
			if tt.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.Contains(t, err.Error(), want)
				}
				// The original error leads, and the note about the retry is one extra line.
				assert.True(t, strings.HasPrefix(err.Error(), tt.wantErr[0]))
				firstLines := strings.Count(sumDBNotFound, "\n")
				if tt.oneLineErr {
					firstLines = 0
				}
				assert.Equal(t, firstLines+1, strings.Count(err.Error(), "\n"))
			}
			if len(fake.calls) == 1 {
				assert.Empty(t, debug, "no fallback should be logged when the first attempt succeeds")
			} else {
				assert.NotEmpty(t, debug, "the fallback should be logged at debug level")
			}
		})
	}
}

// TestLatestModuleProvidingVendored runs the go command in a module that vendors its
// dependencies, with GOFLAGS=-mod=vendor too, where "go list -m" refuses to query modules
// unless it is given -mod=mod. The module is served by a module proxy in a local directory.
func TestLatestModuleProvidingVendored(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping tests that run the go command in short mode")
	}

	root := t.TempDir()
	write := func(path, contents string) {
		t.Helper()
		path = filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o644))
	}
	write("proxy/example.com/dep/@v/list", "v1.0.0\nv1.2.0\n")
	write("proxy/example.com/dep/@v/v1.0.0.info", `{"Version":"v1.0.0","Time":"2024-01-01T00:00:00Z"}`)
	write("proxy/example.com/dep/@v/v1.0.0.mod", "module example.com/dep\n")
	write("proxy/example.com/dep/@v/v1.2.0.info", `{"Version":"v1.2.0","Time":"2024-02-01T00:00:00Z"}`)
	write("proxy/example.com/dep/@v/v1.2.0.mod", "module example.com/dep\n")
	write("app/go.mod", "module example.com/app\n\ngo 1.24\n")
	write("app/main.go", "package main\n\nfunc main() {}\n")
	write("app/vendor/modules.txt", "")

	env := []string{
		"GOFLAGS=-mod=vendor -modcacherw",
		"GOPROXY=file://" + filepath.ToSlash(filepath.Join(root, "proxy")),
		"GOSUMDB=off",
		"GOWORK=off",
		"GOMODCACHE=" + filepath.Join(root, "modcache"),
		"GOTOOLCHAIN=local",
	}
	run := func(dir, name string, args ...string) ([]byte, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		return cmd.CombinedOutput()
	}
	dir := filepath.Join(root, "app")

	// Without -mod=mod, the query fails the way it did before.
	out, err := run(dir, "go", "list", "-m", "-json", "example.com/dep@upgrade")
	require.Error(t, err)
	require.Contains(t, string(out), "cannot query module due to -mod=vendor")

	module, version, err := latestModuleProviding(run, dir, "example.com/dep/pkg")
	require.NoError(t, err)
	assert.Equal(t, "example.com/dep", module)
	assert.Equal(t, "v1.2.0", version)
}

func TestBriefOutput(t *testing.T) {
	assert.Equal(t, "go: a failure detail", briefOutput([]byte("go: a failure\n\tdetail\n"), errors.New("exit status 1")))
	assert.Equal(t, "exit status 1", briefOutput([]byte(" \n"), errors.New("exit status 1")))
	long := briefOutput([]byte(strings.Repeat("é", maxBriefOutput)), nil)
	assert.True(t, strings.HasSuffix(long, "..."))
	assert.LessOrEqual(t, len(long), maxBriefOutput+len("..."))
	assert.True(t, utf8.ValidString(long))
}

func TestModuleCandidates(t *testing.T) {
	tests := []struct {
		importPath string
		want       []string
	}{
		{
			importPath: "github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
			want: []string{
				"github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
				"github.com/newrelic/go-agent/v3/integrations/logcontext-v2",
				"github.com/newrelic/go-agent/v3/integrations",
				"github.com/newrelic/go-agent/v3",
			},
		},
		{
			importPath: "github.com/newrelic/go-agent/v3",
			want:       []string{"github.com/newrelic/go-agent/v3"},
		},
		{
			importPath: "github.com/sirupsen/logrus",
			want:       []string{"github.com/sirupsen/logrus", "github.com/sirupsen"},
		},
		{
			importPath: "gopkg.in/yaml.v3",
			want:       []string{"gopkg.in/yaml.v3"},
		},
		{
			// v1 and v0 are not major version suffixes
			importPath: "example.com/v1/pkg",
			want:       []string{"example.com/v1/pkg", "example.com/v1"},
		},
		{
			importPath: "example.com/a/v10/b",
			want:       []string{"example.com/a/v10/b", "example.com/a/v10"},
		},
		{importPath: "context"},
		{importPath: "net/http"},
		{importPath: "example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.importPath, func(t *testing.T) {
			assert.Equal(t, tt.want, moduleCandidates(tt.importPath))
		})
	}
}

func TestAddRequiredModules(t *testing.T) {
	newManager := func(fake *fakeGo, imports ...string) *InstrumentationManager {
		added := map[string]bool{}
		for _, i := range imports {
			added[i] = true
		}
		return &InstrumentationManager{
			runCommand: fake.run,
			packages: map[string]*packageState{
				"app": {
					pkg:          &decorator.Package{Package: &packages.Package{ID: "app"}, Dir: "/app"},
					importsAdded: added,
				},
				"app.test": {
					pkg:          &decorator.Package{Package: &packages.Package{ID: "app.test"}, Dir: "/app"},
					importsAdded: map[string]bool{"github.com/stretchr/testify/assert": true},
				},
			},
		}
	}

	captureLog := func(t *testing.T) *bytes.Buffer {
		buf := &bytes.Buffer{}
		out, flags := log.Writer(), log.Flags()
		log.SetOutput(buf)
		log.SetFlags(0)
		t.Cleanup(func() {
			log.SetOutput(out)
			log.SetFlags(flags)
		})
		return buf
	}

	t.Run("no warning when go get succeeds", func(t *testing.T) {
		logs := captureLog(t)
		fake := &fakeGo{responses: map[string]fakeResult{
			"go get github.com/newrelic/go-agent/v3/newrelic": {},
			"go mod download all":                             {},
		}}

		require.NoError(t, newManager(fake, "github.com/newrelic/go-agent/v3/newrelic").AddRequiredModules())

		assert.Equal(t, []string{"go get github.com/newrelic/go-agent/v3/newrelic", "go mod download all"}, fake.calls)
		assert.Equal(t, []string{"/app", "/app"}, fake.dirs)
		assert.Empty(t, logs.String())
	})

	t.Run("one warning when the fallback is needed", func(t *testing.T) {
		logs := captureLog(t)
		fake := &fakeGo{responses: map[string]fakeResult{
			"go get github.com/newrelic/go-agent/v3/newrelic":                                      {out: sumDBNotFound, err: true},
			"go get github.com/newrelic/go-agent/v3/integrations/nrgin":                            {out: sumDBNotFound, err: true},
			"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade":                    listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
			"go list -mod=mod -m -json github.com/newrelic/go-agent/v3/integrations/nrgin@upgrade": listJSON("github.com/newrelic/go-agent/v3/integrations/nrgin", "v1.4.2"),
			"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0":                              {},
			"go get github.com/newrelic/go-agent/v3/integrations/nrgin@v1.4.2":                     {},
			"go mod download all": {},
		}}

		m := newManager(fake, "github.com/newrelic/go-agent/v3/newrelic", "github.com/newrelic/go-agent/v3/integrations/nrgin")
		require.NoError(t, m.AddRequiredModules())

		assert.Equal(t, "go mod download all", fake.calls[len(fake.calls)-1])
		for _, call := range fake.calls {
			assert.NotContains(t, call, "github.com/newrelic/go-agent@", "the root module must never be resolved")
			assert.NotContains(t, call, "testify", "test packages are skipped")
		}
		out := logs.String()
		assert.Equal(t, 1, strings.Count(out, "\n"), "expected exactly one warning line, got: %q", out)
		assert.Contains(t, out, "github.com/newrelic/go-agent/v3@v3.46.0")
		assert.Contains(t, out, "github.com/newrelic/go-agent/v3/integrations/nrgin@v1.4.2")
	})

	t.Run("failure stops before go mod download", func(t *testing.T) {
		captureLog(t)
		fake := &fakeGo{responses: map[string]fakeResult{
			"go get github.com/newrelic/go-agent/v3/newrelic": {out: sumDBNotFound, err: true},
		}}

		err := newManager(fake, "github.com/newrelic/go-agent/v3/newrelic").AddRequiredModules()

		require.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), `failed to execute "go get github.com/newrelic/go-agent/v3/newrelic"`))
		assert.NotContains(t, fake.calls, "go mod download all")
	})

	t.Run("each import path is added once per module", func(t *testing.T) {
		logs := captureLog(t)
		root := t.TempDir()
		other := filepath.Join(root, "tools")
		for _, dir := range []string{root, other} {
			require.NoError(t, os.MkdirAll(dir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/m\n"), 0o644))
		}
		const agent = "github.com/newrelic/go-agent/v3/newrelic"
		fake := &fakeGo{responses: map[string]fakeResult{
			"go get " + agent: {out: sumDBNotFound, err: true},
			"go list -mod=mod -m -json github.com/newrelic/go-agent/v3@upgrade": listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
			"go get " + agent + "@v3.46.0":                                      {},
			"go mod download all":                                               {},
		}}
		pkg := func(id, dir string) *packageState {
			return &packageState{
				pkg:          &decorator.Package{Package: &packages.Package{ID: id}, Dir: dir},
				importsAdded: map[string]bool{agent: true},
			}
		}
		m := &InstrumentationManager{
			runCommand: fake.run,
			packages: map[string]*packageState{
				"m/a":       pkg("m/a", filepath.Join(root, "a")),
				"m/b":       pkg("m/b", filepath.Join(root, "b")),
				"m":         pkg("m", root),
				"m/tools/x": pkg("m/tools/x", filepath.Join(other, "x")),
			},
		}
		require.NoError(t, m.AddRequiredModules())

		// The fallback runs once in each of the two modules, and go.sum is completed once in each.
		count := func(cmd string) int { return strings.Count(strings.Join(fake.calls, "\n")+"\n", cmd+"\n") }
		assert.Equal(t, 2, count("go get "+agent), "calls: %q", fake.calls)
		assert.Equal(t, 2, count("go get "+agent+"@v3.46.0"), "calls: %q", fake.calls)
		assert.Equal(t, 2, count("go mod download all"), "calls: %q", fake.calls)
		assert.Equal(t, 1, strings.Count(logs.String(), "\n"))
	})
}
