package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

// commandRunner runs an external command in dir and returns its combined
// output. An empty dir runs the command in the current working directory.
//
// It exists so that the go commands run while adding modules can be replaced
// in tests, which must not depend on the network or the state of the module
// proxy.
type commandRunner func(dir, name string, args ...string) ([]byte, error)

func execCommand(dir, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

// pinnedModule records a module that "go get" could only add once its version
// was pinned.
type pinnedModule struct {
	importPath string
	module     string
	version    string
}

// goGet adds the module providing importPath to the go.mod in dir.
//
// The first attempt is a plain "go get importPath", exactly as a user would
// run it. When that fails, the failure is not necessarily about importPath:
// to resolve an unpinned package query the go command also considers every
// module whose path is a prefix of it, and a broken version of any one of them
// fails the whole query. That happens when the module index is inconsistent,
// for example when proxy.golang.org lists a "+incompatible" version of an old
// root module that sum.golang.org has no checksum for.
//
// goGet then resolves the latest version of the module that provides
// importPath with "go list -m", which looks up that one module only, and
// retries once with the version pinned. Checksum verification is left exactly
// as the user configured it. If the retry fails too, the error of the first
// attempt is returned, since that is the one the user would see running "go
// get" themselves.
//
// The returned pinnedModule is non-nil only when the retry was needed and
// succeeded. debugf receives a description of each fallback step.
func goGet(run commandRunner, dir, importPath string, debugf func(format string, args ...any)) (*pinnedModule, error) {
	out, err := run(dir, "go", "get", importPath)
	if err == nil {
		return nil, nil
	}
	firstErr := commandError(fmt.Sprintf("go get %s", importPath), out, err)
	debugf("%v; resolving the module that provides %s to retry with its version pinned", firstErr, importPath)

	module, version, resolveErr := latestModuleProviding(run, dir, importPath)
	if resolveErr != nil {
		debugf("%v", resolveErr)
		return nil, fmt.Errorf("%w\n(could not resolve a version of %s to retry with: %v)", firstErr, importPath, resolveErr)
	}

	pinned := fmt.Sprintf("%s@%s", importPath, version)
	debugf("%s is provided by module %s, latest version %s; retrying with \"go get %s\"", importPath, module, version, pinned)

	out, err = run(dir, "go", "get", pinned)
	if err != nil {
		retryErr := commandError(fmt.Sprintf("go get %s", pinned), out, err)
		debugf("%v", retryErr)
		return nil, fmt.Errorf("%w\n(retrying with the version pinned, \"go get %s\", also failed)", firstErr, pinned)
	}

	return &pinnedModule{importPath: importPath, module: module, version: version}, nil
}

// latestModuleProviding returns the path and latest version of the module
// that provides importPath. Candidate module paths are tried from the longest
// to the shortest, so a nested module wins over the module containing it, as
// it does for the go command.
func latestModuleProviding(run commandRunner, dir, importPath string) (string, string, error) {
	candidates := moduleCandidates(importPath)
	if len(candidates) == 0 {
		return "", "", fmt.Errorf("%s is not a module import path", importPath)
	}

	for _, candidate := range candidates {
		out, err := run(dir, "go", "list", "-m", "-json", candidate+"@latest")
		if err != nil {
			// Most candidates are directories inside a module rather than
			// modules, and fail with "no matching versions".
			continue
		}

		var info struct {
			Path    string
			Version string
			Error   *struct{ Err string }
		}
		if err := json.Unmarshal(out, &info); err != nil || info.Error != nil || info.Version == "" {
			continue
		}
		if !isPathPrefix(info.Path, importPath) {
			continue
		}
		return info.Path, info.Version, nil
	}

	return "", "", fmt.Errorf("no module providing %s was found; tried %s", importPath, strings.Join(candidates, ", "))
}

var majorVersionElem = regexp.MustCompile(`^v[2-9][0-9]*$|^v[1-9][0-9]+$`)

// moduleCandidates returns the module paths that could provide importPath,
// longest first.
//
// An import path with a major version element such as "/v3" can only be
// provided by a module whose path includes that element, so no candidate is
// shorter than it. That is what keeps the old root module of a project, such
// as github.com/newrelic/go-agent for github.com/newrelic/go-agent/v3, out of
// the candidates. A bare host name is never a candidate.
func moduleCandidates(importPath string) []string {
	elems := strings.Split(strings.Trim(importPath, "/"), "/")
	// The first element is a host and must contain a dot; anything else is a
	// standard library or otherwise unresolvable path.
	if len(elems) < 2 || !strings.Contains(elems[0], ".") {
		return nil
	}

	shortest := 2
	for i := 1; i < len(elems); i++ {
		if majorVersionElem.MatchString(elems[i]) {
			shortest = i + 1
			break
		}
	}

	candidates := make([]string, 0, len(elems)-shortest+1)
	for n := len(elems); n >= shortest; n-- {
		candidates = append(candidates, strings.Join(elems[:n], "/"))
	}
	return candidates
}

// isPathPrefix reports whether module is importPath or one of its parent
// directories.
func isPathPrefix(module, importPath string) bool {
	return module == importPath || strings.HasPrefix(importPath, module+"/")
}

// commandError describes a failed command along with what it printed.
func commandError(command string, out []byte, err error) error {
	if msg := string(bytes.TrimSpace(out)); msg != "" {
		return fmt.Errorf("failed to execute \"%s\": %w: %s", command, err, msg)
	}
	return fmt.Errorf("failed to execute \"%s\": %w", command, err)
}

// pinnedModulesWarning is shown once per run when any module could only be
// added with its version pinned.
func pinnedModulesWarning(pinned []*pinnedModule) string {
	versions := make([]string, 0, len(pinned))
	for _, p := range pinned {
		v := fmt.Sprintf("%s@%s", p.module, p.version)
		if !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	return fmt.Sprintf("warning: \"go get\" could not add the latest version of some modules, so they were added with their latest version pinned (%s); the Go module proxy or checksum database may be in an inconsistent state", strings.Join(versions, ", "))
}
