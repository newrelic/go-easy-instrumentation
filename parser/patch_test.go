package parser

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	godiffpatch "github.com/sourcegraph/go-diff-patch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkNewLineNumbers checks that each hunk of patch gives the line its new side starts at in
// updated: the context and inserted lines of the hunk must be the lines of updated from there on.
func checkNewLineNumbers(t *testing.T, patch, updated string) {
	t.Helper()
	newLines := strings.Split(updated, "\n")
	lines := strings.Split(patch, "\n")
	hunks := 0
	for i := 0; i < len(lines); i++ {
		m := hunkHeader.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		hunks++
		start, err := strconv.Atoi(m[3])
		require.NoError(t, err)
		at := start - 1
		for j := i + 1; j < len(lines) && !strings.HasPrefix(lines[j], "@@") && !strings.HasPrefix(lines[j], "--- "); j++ {
			l := lines[j]
			if l == "" || strings.HasPrefix(l, "-") || strings.HasPrefix(l, `\`) {
				continue
			}
			require.Less(t, at, len(newLines), "hunk %q runs past the end of the new file", lines[i])
			require.Equal(t, newLines[at], l[1:], "hunk %q does not start at its line in the new file", lines[i])
			at++
		}
	}
	require.Greater(t, hunks, 1, "the test needs several hunks")
}

func TestFixHunkHeaders(t *testing.T) {
	var original, updated strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&original, "line %d\n", i)
		fmt.Fprintf(&updated, "line %d\n", i)
		switch i {
		case 5, 9, 30: // edits close together are joined into one hunk, with the lines between them
			fmt.Fprintf(&updated, "added after %d\n", i)
			fmt.Fprintf(&updated, "also added after %d\n", i)
		case 45:
			fmt.Fprintf(&updated, "added after %d\n", i)
		}
	}

	patch := godiffpatch.GeneratePatch("f.go", original.String(), updated.String())
	fixed := fixHunkHeaders(patch)
	checkNewLineNumbers(t, fixed, updated.String())

	// only the new line numbers change
	assert.Equal(t, strings.Count(patch, "\n"), strings.Count(fixed, "\n"))
	assert.Equal(t, fixHunkHeaders(fixed), fixed)
	assert.Equal(t, "", fixHunkHeaders(""))
}
