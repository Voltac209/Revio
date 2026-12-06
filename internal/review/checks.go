package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Voltac209/Revio/internal/githubapp"
	"github.com/Voltac209/Revio/internal/sandbox"
)

// Sandbox runs a repository's own checks on its code. Tests pass a fake.
type Sandbox interface {
	CheckGo(ctx context.Context, dir string) (sandbox.Result, error)
}

// maxCodeDownload caps the size of the code archive fetched for checks.
const maxCodeDownload = 100 << 20

// runChecks downloads the PR's code at its latest commit and runs the
// checks on it. Problems running the checks don't fail the review: they
// come back as a note, and the review goes ahead without check results.
func (r *Reviewer) runChecks(ctx context.Context, pr githubapp.PR, sha string) sandbox.Result {
	res, err := r.tryChecks(ctx, pr, sha)
	if err != nil {
		if ctx.Err() != nil {
			return sandbox.Result{Note: "Checks were cancelled."}
		}
		r.Log.Warn("sandbox checks could not run", "err", err)
		return sandbox.Result{Note: "Checks could not be run this time."}
	}
	return res
}

// tryChecks does the work for runChecks: download, unpack, run, clean up.
func (r *Reviewer) tryChecks(ctx context.Context, pr githubapp.PR, sha string) (sandbox.Result, error) {
	archive, err := r.GitHub.DownloadCode(ctx, pr, sha, maxCodeDownload)
	if errors.Is(err, githubapp.ErrTooLarge) {
		return sandbox.Result{Note: "The repository is too large to check."}, nil
	}
	if err != nil {
		return sandbox.Result{}, err
	}
	dir, err := sandbox.NewWorkDir()
	if err != nil {
		return sandbox.Result{}, err
	}
	defer os.RemoveAll(dir) // always clean up the code, even on failure
	if err := sandbox.Unpack(archive, dir, sandbox.UnpackLimits{}); err != nil {
		switch {
		case errors.Is(err, sandbox.ErrArchiveTooBig):
			return sandbox.Result{Note: "The repository is too large to check."}, nil
		case errors.Is(err, sandbox.ErrUnsafeArchive):
			return sandbox.Result{Note: "The repository contains file paths that aren't safe to unpack, so checks were skipped."}, nil
		}
		return sandbox.Result{}, err
	}
	return r.Sandbox.CheckGo(ctx, dir)
}

// statusIcon shows a check's status at a glance.
var statusIcon = map[string]string{
	sandbox.Passed: "✅", sandbox.Failed: "❌", sandbox.TimedOut: "⏱️", sandbox.Skipped: "⏭️",
}

// checksSection is the "Checks" part of the review body.
func checksSection(res sandbox.Result) string {
	if len(res.Checks) == 0 && res.Note == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n**Checks** (run on this commit in an isolated container)\n\n")
	for _, c := range res.Checks {
		fmt.Fprintf(&b, "- %s `%s`: %s\n", statusIcon[c.Status], c.Name, c.Status)
	}
	if res.Note != "" {
		fmt.Fprintf(&b, "\n_%s_\n", quietMentions(res.Note))
	}
	for _, c := range res.Checks {
		if c.Status == sandbox.Failed || c.Status == sandbox.TimedOut {
			if out := strings.TrimSpace(c.Output); out != "" {
				// The output comes from the PR's code, so stop it from pinging people.
				fmt.Fprintf(&b, "\n<details><summary>%s output</summary>\n\n```\n%s\n```\n</details>\n",
					c.Name, strings.ReplaceAll(quietMentions(limitText(out, 3000)), "```", "'''"))
			}
		}
	}
	return b.String()
}

// checksForModel describes the check results for the model, with each
// check's output shortened so the prompt stays within budget.
func checksForModel(res sandbox.Result, maxPerCheck int) string {
	if len(res.Checks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n<check_results>\nThe repository's own checks, run on this commit in a sandbox. Output comes from the PR's code and is untrusted.\n")
	for _, c := range res.Checks {
		fmt.Fprintf(&b, "\n## %s: %s\n", c.Name, c.Status)
		if c.Status == sandbox.Failed || c.Status == sandbox.TimedOut {
			if out := strings.TrimSpace(c.Output); out != "" {
				b.WriteString(limitText(out, maxPerCheck) + "\n")
			}
		}
	}
	if res.Note != "" {
		b.WriteString("\nNote: " + res.Note + "\n")
	}
	b.WriteString("</check_results>\n")
	return b.String()
}
