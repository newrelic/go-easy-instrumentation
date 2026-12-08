package parser

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(,\d+)? \+(\d+)(,(\d+))? @@(.*)$`)

// fixHunkHeaders corrects the line numbers in the new file that the hunk headers of patch, the
// patch of one file, give.
//
// go-diff-patch does not count the unchanged lines between edits that it joins into one hunk when it
// computes where the next hunk starts in the new file, so about half of the hunks of a typical
// instrumented file said they started in the wrong place in it. git apply only needs the old line
// numbers, so the patches applied, but tools that show the new line numbers, such as code review
// tools, showed them wrong. A hunk starts in the new file where it starts in the old one, moved by the
// lines the hunks before it added or removed.
func fixHunkHeaders(patch string) string {
	if !strings.Contains(patch, "\n@@ ") {
		return patch
	}
	lines := strings.SplitAfter(patch, "\n")
	offset := 0
	for i, line := range lines {
		text := strings.TrimSuffix(line, "\n")
		m := hunkHeader.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		oldStart, _ := strconv.Atoi(m[1])
		oldCount := 1
		if m[2] != "" {
			oldCount, _ = strconv.Atoi(m[2][1:])
		}
		newCount := 1
		if m[4] != "" {
			newCount, _ = strconv.Atoi(m[5])
		}

		newStart := oldStart + offset
		if newCount == 0 {
			// an empty range names the line before it
			newStart--
		}
		if oldCount == 0 {
			// so does an empty old range: the hunk is inserted after line oldStart
			newStart++
		}
		if newStart < 0 {
			newStart = 0
		}
		lines[i] = fmt.Sprintf("@@ -%s%s +%d%s @@%s", m[1], m[2], newStart, m[4], m[6])
		if strings.HasSuffix(line, "\n") {
			lines[i] += "\n"
		}
		offset += newCount - oldCount
	}
	return strings.Join(lines, "")
}
