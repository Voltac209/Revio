// Package diff reads the per-file diffs ("patches") GitHub returns for a pull
// request, and works out which lines a review comment can be attached to.
// GitHub only accepts comments on lines that appear in the diff.
package diff

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Sides of a diff, as GitHub names them.
const (
	Right = "RIGHT" // the new version of the file: added and unchanged lines
	Left  = "LEFT"  // the old version: deleted and unchanged lines
)

// Patch is the set of lines shown in one file's diff.
type Patch struct {
	right map[int]bool // new-file line numbers shown in the diff
	left  map[int]bool // old-file line numbers shown in the diff
	added []int        // new-file line numbers of added lines, in order
}

// hunkHeader matches lines like "@@ -10,7 +10,8 @@ func main() {".
var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ErrBadPatch means the patch text isn't a valid unified diff.
var ErrBadPatch = errors.New("bad patch")

// Parse reads one file's patch. An empty patch (e.g. a binary file, or a
// file too big for GitHub to show) gives a Patch with no lines.
func Parse(patch string) (*Patch, error) {
	p := &Patch{right: map[int]bool{}, left: map[int]bool{}}
	var oldLine, newLine int
	inHunk := false

	for i, line := range strings.Split(patch, "\n") {
		if m := hunkHeader.FindStringSubmatch(line); m != nil {
			oldLine, _ = strconv.Atoi(m[1])
			newLine, _ = strconv.Atoi(m[3])
			inHunk = true
			continue
		}
		if line == "" || strings.HasPrefix(line, `\`) {
			continue // blank trailing line, or "\ No newline at end of file"
		}
		if !inHunk {
			return nil, fmt.Errorf("%w: line %d comes before any @@ header", ErrBadPatch, i+1)
		}
		switch line[0] {
		case '+':
			p.right[newLine] = true
			p.added = append(p.added, newLine)
			newLine++
		case '-':
			p.left[oldLine] = true
			oldLine++
		case ' ':
			p.right[newLine] = true
			p.left[oldLine] = true
			newLine++
			oldLine++
		default:
			return nil, fmt.Errorf("%w: line %d starts with %q", ErrBadPatch, i+1, line[0])
		}
	}
	return p, nil
}

// CanComment reports whether GitHub will accept a comment on this line.
func (p *Patch) CanComment(line int, side string) bool {
	switch side {
	case Right:
		return p.right[line]
	case Left:
		return p.left[line]
	}
	return false
}

// AddedLines returns the new-file line numbers of every added line.
func (p *Patch) AddedLines() []int {
	return append([]int(nil), p.added...)
}

// Numbered rewrites a patch so each line shows its new-file line number,
// which is the number a review comment must use. Deleted lines have no new
// number and are shown with "-". Example:
//
//	  12 | unchanged line
//	+ 13 | added line
//	-    | deleted line
func Numbered(patch string) string {
	var b strings.Builder
	var newLine int
	for _, line := range strings.Split(patch, "\n") {
		if m := hunkHeader.FindStringSubmatch(line); m != nil {
			newLine, _ = strconv.Atoi(m[3])
			b.WriteString(line + "\n")
			continue
		}
		if line == "" || strings.HasPrefix(line, `\`) {
			continue
		}
		switch line[0] {
		case '+':
			fmt.Fprintf(&b, "+ %4d | %s\n", newLine, line[1:])
			newLine++
		case '-':
			fmt.Fprintf(&b, "-      | %s\n", line[1:])
		default:
			fmt.Fprintf(&b, "  %4d | %s\n", newLine, line[min(1, len(line)):])
			newLine++
		}
	}
	return b.String()
}
