package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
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
// goGet then resolves the version of the module that provides importPath with
// "go list -m", which looks up that one module only, and retries once with the
// version pinned. Checksum verification is left exactly as the user configured
// it. If the retry fails too, the error of the first attempt is returned, since
// that is the one the user would see running "go get" themselves, followed by
// a one-line note of why the fallback failed.
//
// The retry pins the package, "go get importPath@version", rather than the
// module: "go get module@version" adds only the requirement of the module, not
// those of the modules the package imports, which a go.mod at go 1.17 or newer
// must list, and the instrumented code would then fail to build with "updates
// to go.mod needed".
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
	debugf("%s is provided by module %s, version %s; retrying with \"go get %s\"", importPath, module, version, pinned)

	out, err = run(dir, "go", "get", pinned)
	if err != nil {
		retryErr := commandError(fmt.Sprintf("go get %s", pinned), out, err)
		debugf("%v", retryErr)
		return nil, fmt.Errorf("%w\n(retrying with the version pinned, \"go get %s\", also failed: %s)", firstErr, pinned, briefOutput(out, err))
	}

	return &pinnedModule{importPath: importPath, module: module, version: version}, nil
}

// latestModuleProviding returns the path and version of the module that
// provides importPath. Candidate module paths are tried from the longest to
// the shortest, so a nested module wins over the module containing it, as it
// does for the go command.
//
// The version is the one the "upgrade" query resolves to: the latest version,
// or the version the module already requires when that is newer, so that
// pinning it never downgrades a requirement.
//
// The queries are run with -mod=mod, since the go command refuses to query
// modules when it loads them from a vendor directory, as it does by default in
// a module that vendors its dependencies or with GOFLAGS=-mod=vendor. The go
// command rejects -mod=mod in workspace mode, where the queries are run
// without it.
func latestModuleProviding(run commandRunner, dir, importPath string) (string, string, error) {
	candidates := moduleCandidates(importPath)
	if len(candidates) == 0 {
		return "", "", fmt.Errorf("%s is not a module import path", importPath)
	}

	modFlags := []string{"-mod=mod"}
	var lastErr error
	for _, candidate := range candidates {
		query := candidate + "@upgrade"
		list := func() ([]byte, error) {
			args := append(append([]string{"list"}, modFlags...), "-m", "-json", query)
			return run(dir, "go", args...)
		}
		out, err := list()
		if err != nil && len(modFlags) > 0 && bytes.Contains(out, []byte("workspace mode")) {
			modFlags = nil
			out, err = list()
		}
		if err != nil {
			// Most candidates are directories inside a module rather than
			// modules, and fail with "no matching versions". Any other failure,
			// such as GOPROXY=off or no network, is the likely reason that
			// no module is found.
			if !bytes.Contains(out, []byte("no matching versions")) {
				lastErr = fmt.Errorf("go list -m %s: %s", query, briefOutput(out, err))
			}
			continue
		}

		var info struct {
			Path    string
			Version string
			Error   *struct{ Err string }
		}
		if err := json.Unmarshal(out, &info); err != nil {
			lastErr = fmt.Errorf("go list -m %s: %v", query, err)
			continue
		}
		if info.Error != nil {
			if !strings.Contains(info.Error.Err, "no matching versions") {
				lastErr = fmt.Errorf("go list -m %s: %s", query, briefOutput([]byte(info.Error.Err), nil))
			}
			continue
		}
		if info.Version == "" || !isPathPrefix(info.Path, importPath) {
			continue
		}
		return info.Path, info.Version, nil
	}

	notFound := fmt.Sprintf("no module providing %s was found; tried %s", importPath, strings.Join(candidates, ", "))
	if lastErr != nil {
		return "", "", fmt.Errorf("%s; %w", notFound, lastErr)
	}
	return "", "", fmt.Errorf("%s", notFound)
}

// maxBriefOutput is the most bytes of a command's output briefOutput keeps.
const maxBriefOutput = 300

// briefOutput returns what a failed command printed on a single line, cut
// short when it is long, or err when it printed nothing. It describes why the
// fallback of goGet failed in an error that already holds the full output of
// the first attempt.
func briefOutput(out []byte, err error) string {
	msg := strings.Join(strings.Fields(string(out)), " ")
	if msg == "" {
		if err == nil {
			return "no output"
		}
		return err.Error()
	}
	if len(msg) > maxBriefOutput {
		cut := maxBriefOutput
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "..."
	}
	return msg
}

// moduleRoot returns the directory of the go.mod file that governs dir: dir
// itself or its closest parent containing one. It returns dir when there is
// none, and an empty dir, the current working directory, as it is.
func moduleRoot(dir string) string {
	if dir == "" {
		return dir
	}
	for d := filepath.Clean(dir); ; {
		if fi, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && !fi.IsDir() {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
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
