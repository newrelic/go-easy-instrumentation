package parser

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestModuleCandidates(t *testing.T) {
	tests := []struct {
		importPath string
		want       []string
	}{
		{
			importPath: "github.com/newrelic/go-agent/v3/newrelic",
			want:       []string{"github.com/newrelic/go-agent/v3/newrelic", "github.com/newrelic/go-agent/v3"},
		},
		{
			importPath: "github.com/newrelic/go-agent/v3/integrations/nrgin",
			want: []string{
				"github.com/newrelic/go-agent/v3/integrations/nrgin",
				"github.com/newrelic/go-agent/v3/integrations",
				"github.com/newrelic/go-agent/v3",
			},
		},
		{
			importPath: "example.com/lib/pkg",
			want:       []string{"example.com/lib/pkg", "example.com/lib"},
		},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, moduleCandidates(tt.importPath), tt.importPath)
	}
}

// fakeGo replaces runGo with a function that answers from replies, keyed by
// the joined arguments, and records the commands it was given.
func fakeGo(t *testing.T, replies map[string]string) *[]string {
	t.Helper()
	var ran []string
	saved := runGo
	t.Cleanup(func() { runGo = saved })
	runGo = func(args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		ran = append(ran, cmd)
		if out, ok := replies[cmd]; ok {
			return []byte(out), nil
		}
		return []byte("failed: " + cmd), errors.New("exit status 1")
	}
	return &ran
}

func TestGoGet(t *testing.T) {
	const pkg = "github.com/newrelic/go-agent/v3/newrelic"

	t.Run("succeeds without a retry", func(t *testing.T) {
		ran := fakeGo(t, map[string]string{"get " + pkg: ""})
		assert.NoError(t, goGet(pkg))
		assert.Equal(t, []string{"get " + pkg}, *ran)
	})

	t.Run("retries with the version of the module that provides the package", func(t *testing.T) {
		ran := fakeGo(t, map[string]string{
			"list -mod=mod -m -json github.com/newrelic/go-agent/v3@latest": `{"Path": "github.com/newrelic/go-agent/v3", "Version": "v3.46.0"}`,
			"get " + pkg + "@v3.46.0": "",
		})
		assert.NoError(t, goGet(pkg))
		assert.Equal(t, []string{
			"get " + pkg,
			"list -mod=mod -m -json " + pkg + "@latest",
			"list -mod=mod -m -json github.com/newrelic/go-agent/v3@latest",
			"get " + pkg + "@v3.46.0",
		}, *ran)
	})

	t.Run("returns the first error when no module is found", func(t *testing.T) {
		fakeGo(t, nil)
		err := goGet(pkg)
		assert.EqualError(t, err, "go get "+pkg+": exit status 1: failed: get "+pkg)
	})

	t.Run("adds why the retry failed", func(t *testing.T) {
		fakeGo(t, map[string]string{
			"list -mod=mod -m -json github.com/newrelic/go-agent/v3@latest": `{"Version": "v3.46.0"}`,
		})
		err := goGet(pkg)
		assert.ErrorContains(t, err, "retry with go get "+pkg+"@v3.46.0: failed: get "+pkg+"@v3.46.0")
	})
}
