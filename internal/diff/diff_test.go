package diff

import (
	"errors"
	"slices"
	"testing"
)

const samplePatch = `@@ -1,4 +1,5 @@
 package main
-import "fmt"
+import (
+	"fmt"
+)
 
 func main() {
@@ -20,3 +21,3 @@ func helper() {
 	a := 1
-	b := 2
+	b := 3
\ No newline at end of file`

func TestParse(t *testing.T) {
	p, err := Parse(samplePatch)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := p.AddedLines(), []int{2, 3, 4, 22}; !slices.Equal(got, want) {
		t.Errorf("AddedLines = %v, want %v", got, want)
	}
	tests := []struct {
		line int
		side string
		want bool
	}{
		{1, Right, true},  // unchanged "package main"
		{2, Right, true},  // added
		{5, Right, true},  // unchanged blank line
		{6, Right, true},  // unchanged "func main"
		{7, Right, false}, // between hunks: not in the diff
		{21, Right, true}, // second hunk, unchanged
		{22, Right, true}, // second hunk, added
		{2, Left, true},   // deleted import
		{21, Left, true},  // deleted "b := 2"
		{3, Left, true},   // unchanged blank line, old numbering
		{10, Left, false}, // not in the diff
		{2, "MIDDLE", false},
	}
	for _, tt := range tests {
		if got := p.CanComment(tt.line, tt.side); got != tt.want {
			t.Errorf("CanComment(%d, %s) = %v, want %v", tt.line, tt.side, got, tt.want)
		}
	}
}

func TestParseEmptyPatch(t *testing.T) {
	p, err := Parse("")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(p.AddedLines()) != 0 || p.CanComment(1, Right) {
		t.Error("empty patch should have no lines")
	}
}

func TestParseNewFile(t *testing.T) {
	p, err := Parse("@@ -0,0 +1,2 @@\n+hello\n+world")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := p.AddedLines(); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("AddedLines = %v, want [1 2]", got)
	}
}

func TestParseBadPatch(t *testing.T) {
	for _, patch := range []string{"+no header first", "@@ -1 +1 @@\n*weird line"} {
		if _, err := Parse(patch); !errors.Is(err, ErrBadPatch) {
			t.Errorf("Parse(%q) = %v, want ErrBadPatch", patch, err)
		}
	}
}

func TestNumbered(t *testing.T) {
	got := Numbered("@@ -1,2 +1,2 @@\n a\n-b\n+c")
	want := "@@ -1,2 +1,2 @@\n     1 | a\n-      | b\n+    2 | c\n"
	if got != want {
		t.Errorf("Numbered =\n%s\nwant\n%s", got, want)
	}
}
