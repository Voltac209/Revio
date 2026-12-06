package review

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Voltac209/Revio/internal/githubapp"
	"github.com/Voltac209/Revio/internal/llm"
	"github.com/Voltac209/Revio/internal/sandbox"
)

// fakeSandbox records the folder it was given and returns a fixed result.
type fakeSandbox struct {
	res     sandbox.Result
	err     error
	sawFile string // contents of go.mod in the folder it was given
	dir     string
}

func (f *fakeSandbox) CheckGo(_ context.Context, dir string) (sandbox.Result, error) {
	f.dir = dir
	b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	f.sawFile = string(b)
	return f.res, f.err
}

// tarball makes a GitHub-style archive with one go.mod file.
func tarball(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := "module example.com/m\n"
	tw.WriteHeader(&tar.Header{Name: "o-r-abc/go.mod", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
	tw.Write([]byte(body))
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

var vetFailed = sandbox.Result{Checks: []sandbox.Check{
	{Name: "gofmt", Status: sandbox.Passed},
	{Name: "go vet", Status: sandbox.Failed, Output: "./main.go:11:2: fmt.Sprintf format %d has arg name of wrong type string"},
	{Name: "go test", Status: sandbox.Passed},
}}

func TestChecksRunAndAppearInReview(t *testing.T) {
	gh := openPR()
	gh.archive = tarball(t)
	sb := &fakeSandbox{res: vetFailed}
	model := &fakeLLM{replies: []llm.Reply{submit("vet found a bug",
		aiComment{Path: "main.go", Line: 11, Severity: "bug", Body: "go vet: wrong format verb."})}}
	r := aiReviewer(gh, model)
	r.Sandbox = sb
	if err := r.Handle(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if sb.sawFile != "module example.com/m\n" {
		t.Errorf("sandbox saw go.mod = %q", sb.sawFile)
	}
	if _, err := os.Stat(sb.dir); !os.IsNotExist(err) {
		t.Errorf("code folder %s was not removed", sb.dir)
	}
	prompt := model.sent[0][1].Content
	if !strings.Contains(prompt, "<check_results>") || !strings.Contains(prompt, "## go vet: failed") || !strings.Contains(prompt, "wrong type string") {
		t.Errorf("prompt missing check results:\n%s", prompt)
	}
	for _, want := range []string{"**Checks**", "✅ `gofmt`: passed", "❌ `go vet`: failed", "<details><summary>go vet output", Marker("abc123")} {
		if !strings.Contains(gh.body, want) {
			t.Errorf("review body missing %q:\n%s", want, gh.body)
		}
	}
}

func TestChecksProblemsDontBlockReview(t *testing.T) {
	cases := map[string]func(gh *fakeGitHub, sb *fakeSandbox){
		"download fails": func(gh *fakeGitHub, sb *fakeSandbox) { gh.archiveErr = errors.New("boom") },
		"repo too large": func(gh *fakeGitHub, sb *fakeSandbox) { gh.archiveErr = githubapp.ErrTooLarge },
		"docker broken": func(gh *fakeGitHub, sb *fakeSandbox) {
			gh.archive = tarball(t)
			sb.err = errors.New("docker: not found")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			gh, sb := openPR(), &fakeSandbox{}
			setup(gh, sb)
			r := &Reviewer{GitHub: gh, Sandbox: sb, Log: quietLog}
			if err := r.Handle(context.Background(), job); err != nil {
				t.Fatalf("Handle: %v", err)
			}
			if gh.posted != 1 || !strings.Contains(gh.body, "**Checks**") {
				t.Errorf("posted %d, body %q", gh.posted, gh.body)
			}
		})
	}
}

// TestCheckOutputCantPingPeople checks that @mentions printed by the PR's
// own tests don't become real mentions in the review.
func TestCheckOutputCantPingPeople(t *testing.T) {
	res := sandbox.Result{Checks: []sandbox.Check{{Name: "go test", Status: sandbox.Failed, Output: "FAIL @alice @some-org/everyone"}}}
	got := checksSection(res)
	if strings.Contains(got, "@alice") || strings.Contains(got, "@some-org") {
		t.Errorf("review would ping people:\n%s", got)
	}
}
