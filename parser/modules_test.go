package parser

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"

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
		path := strings.TrimSuffix(args[len(args)-1], "@latest")
		return []byte("go: module " + path + `: no matching versions for query "latest"`), errors.New("exit status 1")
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
	"Query": "latest"
}`}
}

func noDebug(string, ...any) {}

func TestGoGet(t *testing.T) {
	tests := []struct {
		name       string
		importPath string
		responses  map[string]fakeResult
		wantCalls  []string
		wantPinned *pinnedModule
		wantErr    []string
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
				"go get github.com/newrelic/go-agent/v3/newrelic":         {out: sumDBNotFound, err: true},
				"go list -m -json github.com/newrelic/go-agent/v3@latest": listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go list -m -json github.com/newrelic/go-agent@latest":    listJSON("github.com/newrelic/go-agent", "v3.46.0+incompatible"),
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0": {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -m -json github.com/newrelic/go-agent/v3/newrelic@latest",
				"go list -m -json github.com/newrelic/go-agent/v3@latest",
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
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog":                  {out: sumDBNotFound, err: true},
				"go list -m -json github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@latest": listJSON("github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog", "v1.4.0"),
				"go list -m -json github.com/newrelic/go-agent/v3@latest":                                   listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@v1.4.0":           {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog",
				"go list -m -json github.com/newrelic/go-agent/v3/integrations/logcontext-v2/nrslog@latest",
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
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp":        {out: sumDBNotFound, err: true},
				"go list -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc@latest":        listJSON("github.com/newrelic/go-agent/v3/integrations/nrgrpc", "v1.4.6"),
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp@v1.4.6": {},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp",
				"go list -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal/testapp@latest",
				"go list -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc/internal@latest",
				"go list -m -json github.com/newrelic/go-agent/v3/integrations/nrgrpc@latest",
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
				"go get github.com/sirupsen/logrus/hooks/test":        {out: "go: some transient failure", err: true},
				"go list -m -json github.com/sirupsen/logrus@latest":  listJSON("github.com/sirupsen/logrus", "v1.9.3"),
				"go get github.com/sirupsen/logrus/hooks/test@v1.9.3": {},
			},
			wantCalls: []string{
				"go get github.com/sirupsen/logrus/hooks/test",
				"go list -m -json github.com/sirupsen/logrus/hooks/test@latest",
				"go list -m -json github.com/sirupsen/logrus/hooks@latest",
				"go list -m -json github.com/sirupsen/logrus@latest",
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
				"go get github.com/go-chi/chi/v5/middleware":        {out: "go: some transient failure", err: true},
				"go list -m -json github.com/go-chi/chi/v5@latest":  listJSON("github.com/go-chi/chi/v5", "v5.2.3"),
				"go list -m -json github.com/go-chi/chi@latest":     listJSON("github.com/go-chi/chi", "v1.5.5"),
				"go get github.com/go-chi/chi/v5/middleware@v5.2.3": {},
			},
			wantCalls: []string{
				"go get github.com/go-chi/chi/v5/middleware",
				"go list -m -json github.com/go-chi/chi/v5/middleware@latest",
				"go list -m -json github.com/go-chi/chi/v5@latest",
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
				"go get example.com/a/b":                  {out: "go: failure", err: true},
				"go list -m -json example.com/a/b@latest": listJSON("example.com/other", "v1.0.0"),
				"go list -m -json example.com/a@latest":   listJSON("example.com/a", "v1.2.0"),
				"go get example.com/a/b@v1.2.0":           {},
			},
			wantCalls: []string{
				"go get example.com/a/b",
				"go list -m -json example.com/a/b@latest",
				"go list -m -json example.com/a@latest",
				"go get example.com/a/b@v1.2.0",
			},
			wantPinned: &pinnedModule{importPath: "example.com/a/b", module: "example.com/a", version: "v1.2.0"},
		},
		{
			name:       "both attempts fail and the original error is returned",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":         {out: sumDBNotFound, err: true},
				"go list -m -json github.com/newrelic/go-agent/v3@latest": listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0": {out: "go: pinned failure", err: true},
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -m -json github.com/newrelic/go-agent/v3/newrelic@latest",
				"go list -m -json github.com/newrelic/go-agent/v3@latest",
				"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0",
			},
			wantErr: []string{
				`failed to execute "go get github.com/newrelic/go-agent/v3/newrelic": exit status 1`,
				"reading https://sum.golang.org/lookup/github.com/newrelic/go-agent@v3.46.0+incompatible: 404 Not Found",
				`(retrying with the version pinned, "go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0", also failed)`,
			},
		},
		{
			name:       "no providing module is found and the original error is returned",
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			responses: map[string]fakeResult{
				"go get github.com/newrelic/go-agent/v3/newrelic":      {out: sumDBNotFound, err: true},
				"go list -m -json github.com/newrelic/go-agent@latest": listJSON("github.com/newrelic/go-agent", "v3.46.0+incompatible"),
			},
			wantCalls: []string{
				"go get github.com/newrelic/go-agent/v3/newrelic",
				"go list -m -json github.com/newrelic/go-agent/v3/newrelic@latest",
				"go list -m -json github.com/newrelic/go-agent/v3@latest",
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
				assert.Equal(t, strings.Count(sumDBNotFound, "\n")+1, strings.Count(err.Error(), "\n"))
			}
			if len(fake.calls) == 1 {
				assert.Empty(t, debug, "no fallback should be logged when the first attempt succeeds")
			} else {
				assert.NotEmpty(t, debug, "the fallback should be logged at debug level")
			}
		})
	}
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
			"go get github.com/newrelic/go-agent/v3/newrelic":                            {out: sumDBNotFound, err: true},
			"go get github.com/newrelic/go-agent/v3/integrations/nrgin":                  {out: sumDBNotFound, err: true},
			"go list -m -json github.com/newrelic/go-agent/v3@latest":                    listJSON("github.com/newrelic/go-agent/v3", "v3.46.0"),
			"go list -m -json github.com/newrelic/go-agent/v3/integrations/nrgin@latest": listJSON("github.com/newrelic/go-agent/v3/integrations/nrgin", "v1.4.2"),
			"go get github.com/newrelic/go-agent/v3/newrelic@v3.46.0":                    {},
			"go get github.com/newrelic/go-agent/v3/integrations/nrgin@v1.4.2":           {},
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
}
