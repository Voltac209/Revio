package review

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/Voltac209/Revio/internal/githubapp"
	"github.com/Voltac209/Revio/internal/store"
	"github.com/Voltac209/Revio/internal/worker"
)

// fakeGitHub records what the reviewer asked for and posted.
type fakeGitHub struct {
	archive    []byte
	archiveErr error
	pr         githubapp.PullRequest
	files      []githubapp.File
	reviewed   bool
	getErr     error

	posted   int
	body     string
	comments []githubapp.Comment
}

func (f *fakeGitHub) GetPullRequest(context.Context, githubapp.PR) (githubapp.PullRequest, error) {
	return f.pr, f.getErr
}
func (f *fakeGitHub) ListFiles(context.Context, githubapp.PR) ([]githubapp.File, error) {
	return f.files, nil
}
func (f *fakeGitHub) HasReview(_ context.Context, _ githubapp.PR, marker string) (bool, error) {
	return f.reviewed && strings.Contains(f.body, marker), nil
}
func (f *fakeGitHub) GetFileContent(_ context.Context, _ githubapp.PR, path, _ string) (string, error) {
	if path == "main.go" {
		return "package main\n\nfunc main() {}\n", nil
	}
	return "", githubapp.ErrNotFound
}
func (f *fakeGitHub) DownloadCode(context.Context, githubapp.PR, string, int64) ([]byte, error) {
	return f.archive, f.archiveErr
}
func (f *fakeGitHub) CreateReview(_ context.Context, _ githubapp.PR, _ string, body string, comments []githubapp.Comment) error {
	f.posted++
	f.body, f.comments, f.reviewed = body, comments, true
	return nil
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

var job = store.Job{ID: 1, InstallationID: 42, RepoFullName: "o/r", PRNumber: 3, HeadSHA: "abc123"}

func openPR() *fakeGitHub {
	return &fakeGitHub{
		pr: githubapp.PullRequest{State: "open", HeadSHA: "abc123"},
		files: []githubapp.File{
			{Path: "image.png", Patch: ""},                            // binary: no lines
			{Path: "old.go", Patch: "@@ -1,2 +1,1 @@\n a\n-b"},        // only a deletion
			{Path: "main.go", Patch: "@@ -10,2 +10,3 @@\n x\n+y\n z"}, // added line 11
		},
	}
}

func TestPostsTestReviewOnAddedLine(t *testing.T) {
	gh := openPR()
	if err := (&Reviewer{GitHub: gh, Log: quietLog}).Handle(context.Background(), job); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.posted != 1 {
		t.Fatalf("posted %d reviews, want 1", gh.posted)
	}
	if !strings.Contains(gh.body, Marker("abc123")) {
		t.Errorf("review body has no marker: %q", gh.body)
	}
	if len(gh.comments) != 1 || gh.comments[0].Path != "main.go" || gh.comments[0].Line != 11 {
		t.Errorf("comments = %+v, want one on main.go line 11", gh.comments)
	}
}

// TestRunningTwicePostsOnce checks a retried job doesn't post a second review.
func TestRunningTwicePostsOnce(t *testing.T) {
	gh := openPR()
	r := &Reviewer{GitHub: gh, Log: quietLog}
	for range 2 {
		if err := r.Handle(context.Background(), job); err != nil {
			t.Fatal(err)
		}
	}
	if gh.posted != 1 {
		t.Errorf("posted %d reviews, want 1", gh.posted)
	}
}

func TestSkipsClosedOrOutdated(t *testing.T) {
	closed := openPR()
	closed.pr.State = "closed"
	moved := openPR()
	moved.pr.HeadSHA = "newer"
	for name, gh := range map[string]*fakeGitHub{"closed": closed, "newer commit": moved} {
		if err := (&Reviewer{GitHub: gh, Log: quietLog}).Handle(context.Background(), job); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if gh.posted != 0 {
			t.Errorf("%s: posted a review, want none", name)
		}
	}
}

func TestNoAddedLinesStillPostsSummary(t *testing.T) {
	gh := openPR()
	gh.files = gh.files[:2] // no file with an added line
	if err := (&Reviewer{GitHub: gh, Log: quietLog}).Handle(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if gh.posted != 1 || len(gh.comments) != 0 {
		t.Errorf("posted %d with %d comments; want 1 summary, no comments", gh.posted, len(gh.comments))
	}
}

func TestPermanentAndTemporaryErrors(t *testing.T) {
	gone := openPR()
	gone.getErr = githubapp.ErrNotFound
	err := (&Reviewer{GitHub: gone, Log: quietLog}).Handle(context.Background(), job)
	if !errors.Is(err, githubapp.ErrNotFound) || !worker.IsPermanent(err) {
		t.Errorf("not found: got %v, want a permanent error", err)
	}

	flaky := openPR()
	flaky.getErr = errors.New("connection reset")
	err = (&Reviewer{GitHub: flaky, Log: quietLog}).Handle(context.Background(), job)
	if err == nil || worker.IsPermanent(err) {
		t.Errorf("network error: got %v, want a retryable error", err)
	}

	bad := job
	bad.RepoFullName = "no-slash"
	if err := (&Reviewer{GitHub: openPR(), Log: quietLog}).Handle(context.Background(), bad); !worker.IsPermanent(err) {
		t.Errorf("bad repo name: got %v, want a permanent error", err)
	}
}
