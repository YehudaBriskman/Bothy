package install

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The installed Alloy config is copied verbatim into every mode with `logs`.
// A stray line at the top level (a comment that lost its `//`) makes Alloy
// refuse the whole file, so the container never turns healthy and the install
// rolls back - found only on a real VM (lab acceptance, #544). This is not an
// Alloy parser: it holds the top level to comments, block headers and closing
// braces, and the braces to balance.
var alloyTopLevel = regexp.MustCompile(`^(//.*|[a-z_]+(\.[a-z_]+)*( "[^"]*")? \{|\})$`)

func TestInstalledAlloyConfigTopLevelIsWellFormed(t *testing.T) {
	files, err := filepath.Glob("stack/*/files/alloy/alloy/config.alloy")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join("..", "..", "..", "stack", "installed", "alloy", "config.alloy"))
	if len(files) < 2 {
		t.Fatalf("expected the source and at least one generated copy, found %v", files)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		depth := 0
		for i, line := range strings.Split(string(b), "\n") {
			s := strings.TrimSpace(line)
			if s == "" {
				continue
			}
			if depth == 0 && !alloyTopLevel.MatchString(s) {
				t.Errorf("%s:%d: not a comment, block header or brace at the top level: %q", f, i+1, s)
			}
			if !strings.HasPrefix(s, "//") {
				depth += strings.Count(s, "{") - strings.Count(s, "}")
			}
			if depth < 0 {
				t.Errorf("%s:%d: unbalanced closing brace", f, i+1)
				depth = 0
			}
		}
		if depth != 0 {
			t.Errorf("%s: %d unclosed brace(s)", f, depth)
		}
	}
}
