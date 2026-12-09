package parser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// runGo runs the go command in the current directory. Tests replace it.
var runGo = func(args ...string) ([]byte, error) {
	return exec.Command("go", args...).CombinedOutput()
}

// goGet runs "go get importPath". If that fails, it retries once with the
// version of the module that provides the package pinned.
//
// An unpinned go get also queries shorter module paths, such as the old root
// module github.com/newrelic/go-agent for github.com/newrelic/go-agent/v3.
// Its v3.46.0+incompatible version has no checksum in sum.golang.org, so the
// unpinned query fails. Checksums are still verified on the retry.
func goGet(importPath string) error {
	out, err := runGo("get", importPath)
	if err == nil {
		return nil
	}
	firstErr := fmt.Errorf("go get %s: %v: %s", importPath, err, bytes.TrimSpace(out))

	version, ok := latestVersion(importPath)
	if !ok {
		return firstErr
	}
	pinned := importPath + "@" + version
	if out, err := runGo("get", pinned); err != nil {
		return fmt.Errorf("%w; retry with go get %s: %s", firstErr, pinned, bytes.TrimSpace(out))
	}
	return nil
}

// latestVersion returns the latest version of the module that provides
// importPath, trying the longest module path first.
func latestVersion(importPath string) (string, bool) {
	for _, module := range moduleCandidates(importPath) {
		// -mod=mod lets the query run in a module that vendors its dependencies.
		out, err := runGo("list", "-mod=mod", "-m", "-json", module+"@latest")
		if err != nil {
			continue // most candidates are directories, not modules
		}
		var info struct{ Version string }
		if json.Unmarshal(out, &info) == nil && info.Version != "" {
			return info.Version, true
		}
	}
	return "", false
}

var majorVersion = regexp.MustCompile(`^v([2-9]|[1-9][0-9]+)$`)

// moduleCandidates returns the module paths that could provide importPath,
// longest first. A path with a major version element such as "/v3" stops
// there, which keeps the old root module of a project out.
func moduleCandidates(importPath string) []string {
	elems := strings.Split(importPath, "/")
	shortest := 2
	for i := 1; i < len(elems); i++ {
		if majorVersion.MatchString(elems[i]) {
			shortest = i + 1
			break
		}
	}

	var candidates []string
	for n := len(elems); n >= shortest; n-- {
		candidates = append(candidates, strings.Join(elems[:n], "/"))
	}
	return candidates
}
