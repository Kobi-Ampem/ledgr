package api

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestSpecMatchesRoutes checks docs/openapi.yaml lists exactly the routes the server serves.
// It reads the YAML as text (two-space indentation), to avoid a YAML dependency.
func TestSpecMatchesRoutes(t *testing.T) {
	spec, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pathRe := regexp.MustCompile(`^  (/\S*):\s*$`)
	methodRe := regexp.MustCompile(`^    (get|post|put|patch|delete):\s*$`)
	var inSpec []string
	inPaths, current := false, ""
	for line := range strings.SplitSeq(string(spec), "\n") {
		switch {
		case line == "paths:":
			inPaths = true
		case inPaths && line != "" && !strings.HasPrefix(line, " "):
			inPaths = false
		case inPaths && pathRe.MatchString(line):
			current = pathRe.FindStringSubmatch(line)[1]
		case inPaths && methodRe.MatchString(line):
			inSpec = append(inSpec, strings.ToUpper(methodRe.FindStringSubmatch(line)[1])+" "+current)
		}
	}
	var served []string
	for _, rt := range (&Server{}).routes() {
		served = append(served, rt.pattern)
	}
	slices.Sort(inSpec)
	slices.Sort(served)
	if !slices.Equal(inSpec, served) {
		t.Fatalf("spec and routes differ\nspec:   %v\nserved: %v", inSpec, served)
	}
}

// TestEveryProblemIsDocumented checks each problem type used in this package has a section
// in docs/errors.md, since every problem's type links there.
func TestEveryProblemIsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/errors.md")
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("*.go")
	slugRe := regexp.MustCompile(`(?:writeProblem|newProblem)\([^"]*"([a-z-]+)"`)
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		for _, m := range slugRe.FindAllStringSubmatch(string(src), -1) {
			found++
			if !strings.Contains(string(doc), "\n## "+m[1]+"\n") {
				t.Errorf("problem %q has no section in docs/errors.md", m[1])
			}
		}
	}
	if found < 10 {
		t.Fatalf("found only %d problem uses; the pattern is out of date", found)
	}
}
