// Package review turns a review job into a review posted on GitHub. With a
// language model set it posts an AI review; without one, a fixed test review.
package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Voltac209/Revio/internal/diff"
	"github.com/Voltac209/Revio/internal/githubapp"
	"github.com/Voltac209/Revio/internal/sandbox"
	"github.com/Voltac209/Revio/internal/store"
	"github.com/Voltac209/Revio/internal/worker"
)

// GitHub is what the reviewer needs from GitHub. Tests pass a fake.
type GitHub interface {
	GetPullRequest(ctx context.Context, pr githubapp.PR) (githubapp.PullRequest, error)
	ListFiles(ctx context.Context, pr githubapp.PR) ([]githubapp.File, error)
	HasReview(ctx context.Context, pr githubapp.PR, marker string) (bool, error)
	GetFileContent(ctx context.Context, pr githubapp.PR, path, ref string) (string, error)
	DownloadCode(ctx context.Context, pr githubapp.PR, ref string, maxBytes int64) ([]byte, error)
	CreateReview(ctx context.Context, pr githubapp.PR, commitSHA, body string, comments []githubapp.Comment) error
}

// Reviewer reviews pull requests.
type Reviewer struct {
	GitHub    GitHub
	LLM       LLM    // nil: post a fixed test review instead of an AI one
	ModelName string // shown at the bottom of AI reviews
	Limits    Limits
	Sandbox   Sandbox // nil: don't run the repository's checks
	Log       *slog.Logger
}

// Marker is hidden text put in every review Revio posts, naming the commit
// it's for. Finding it means that commit was already reviewed.
func Marker(commitSHA string) string {
	return fmt.Sprintf("<!-- revio:commit:%s -->", commitSHA)
}

// Handle reviews the commit named in the job. It's safe to run more than
// once: it posts nothing if the PR was closed, has moved on to a newer
// commit, or already has Revio's review for this commit.
func (r *Reviewer) Handle(ctx context.Context, job store.Job) error {
	owner, repo, err := githubapp.SplitRepo(job.RepoFullName)
	if err != nil {
		return worker.Permanent(err)
	}
	pr := githubapp.PR{InstallationID: job.InstallationID, Owner: owner, Repo: repo, Number: job.PRNumber}
	log := r.Log.With("job_id", job.ID, "repo", job.RepoFullName, "pr", job.PRNumber, "commit", short(job.HeadSHA))

	current, err := r.GitHub.GetPullRequest(ctx, pr)
	if err != nil {
		return classify(err)
	}
	if current.State != "open" {
		log.Info("pull request is closed; nothing to review")
		return nil
	}
	if current.HeadSHA != job.HeadSHA {
		log.Info("pull request has newer commits; skipping this one", "latest", short(current.HeadSHA))
		return nil
	}

	marker := Marker(job.HeadSHA)
	done, err := r.GitHub.HasReview(ctx, pr, marker)
	if err != nil {
		return classify(err)
	}
	if done {
		log.Info("review already posted for this commit")
		return nil
	}

	files, err := r.GitHub.ListFiles(ctx, pr)
	if err != nil {
		return classify(err)
	}
	var checks sandbox.Result
	if r.Sandbox != nil {
		checks = r.runChecks(ctx, pr, job.HeadSHA)
		log.Info("checks finished", "summary", checkSummary(checks))
	}

	var body string
	var comments []githubapp.Comment
	if r.LLM != nil {
		body, comments, err = r.runAI(ctx, pr, current.Title, job.HeadSHA, files, checks)
		if err != nil {
			return err
		}
	} else {
		comments = testComments(files)
		body = "**Revio** is set up and can see this pull request. " +
			"This is a test review; automated code review isn't switched on yet.\n" + checksSection(checks)
	}
	body += "\n" + marker
	if err := r.GitHub.CreateReview(ctx, pr, job.HeadSHA, body, comments); err != nil {
		return classify(err)
	}
	log.Info("review posted", "files", len(files), "comments", len(comments))
	return nil
}

// testComments puts one fixed comment on the first added line of the first
// file that has one. Lines are checked against the diff so GitHub accepts them.
func testComments(files []githubapp.File) []githubapp.Comment {
	for _, f := range files {
		p, err := diff.Parse(f.Patch)
		if err != nil {
			continue
		}
		for _, line := range p.AddedLines() {
			if p.CanComment(line, diff.Right) {
				return []githubapp.Comment{{
					Path: f.Path,
					Line: line,
					Body: "👋 Revio test comment: this line was added in this pull request.",
				}}
			}
		}
	}
	return nil
}

// classify marks GitHub errors that retrying can't fix, so the job stops
// straight away instead of using up its retries.
func classify(err error) error {
	if errors.Is(err, githubapp.ErrNotFound) || errors.Is(err, githubapp.ErrRejected) {
		return worker.Permanent(err)
	}
	return err
}

// short shortens a commit SHA for logs.
func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// checkSummary lists each check and its status for the logs, e.g. "gofmt=passed go vet=failed".
func checkSummary(res sandbox.Result) string {
	var parts []string
	for _, c := range res.Checks {
		parts = append(parts, c.Name+"="+c.Status)
	}
	if len(parts) == 0 {
		return res.Note
	}
	return strings.Join(parts, " ")
}
