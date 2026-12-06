package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Voltac209/Revio/internal/githubapp"
	"github.com/Voltac209/Revio/internal/llm"
	"github.com/Voltac209/Revio/internal/worker"
)

// fakeLLM plays back scripted replies and records what it was sent.
type fakeLLM struct {
	replies []llm.Reply
	err     error
	calls   int
	sent    [][]llm.Message
	tools   [][]llm.Tool
}

func (f *fakeLLM) Chat(_ context.Context, msgs []llm.Message, tools []llm.Tool) (llm.Reply, error) {
	f.sent = append(f.sent, append([]llm.Message(nil), msgs...))
	f.tools = append(f.tools, tools)
	if f.err != nil {
		return llm.Reply{}, f.err
	}
	if f.calls >= len(f.replies) {
		return llm.Reply{Message: llm.Message{Role: "assistant", Content: "I'm thinking..."}}, nil
	}
	r := f.replies[f.calls]
	f.calls++
	return r, nil
}

// call makes a scripted reply that uses one tool.
func call(id, name string, args any) llm.Reply {
	raw, _ := json.Marshal(args)
	tc := llm.ToolCall{ID: id, Type: "function"}
	tc.Function.Name, tc.Function.Arguments = name, string(raw)
	return llm.Reply{
		Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{tc}},
		Usage:   llm.Usage{TotalTokens: 1000},
	}
}

func submit(summary string, comments ...aiComment) llm.Reply {
	return call("s", "submit_review", aiReview{Summary: summary, Comments: comments})
}

func aiReviewer(gh *fakeGitHub, model *fakeLLM) *Reviewer {
	return &Reviewer{GitHub: gh, LLM: model, ModelName: "test-model", Log: quietLog}
}

func TestAIReviewReadsFileThenPosts(t *testing.T) {
	gh := openPR()
	model := &fakeLLM{replies: []llm.Reply{
		call("c1", "read_file", map[string]string{"path": "main.go"}),
		submit("Small change; one bug.",
			aiComment{Path: "main.go", Line: 11, Severity: "bug", Body: "y is never used; ask @octocat."}),
	}}
	if err := aiReviewer(gh, model).Handle(context.Background(), job); err != nil {
		t.Fatalf("Handle: %v", err)
	}

	// The diff went in with line numbers, inside the untrusted block.
	first := model.sent[0][1].Content
	if !strings.Contains(first, "<pull_request>") || !strings.Contains(first, "+   11 | y") {
		t.Errorf("prompt missing numbered diff:\n%s", first)
	}
	// The file the model asked for came back with line numbers.
	second := model.sent[1]
	if got := second[len(second)-1]; got.Role != "tool" || got.ToolCallID != "c1" || !strings.Contains(got.Content, "1 | package main") {
		t.Errorf("tool result = %+v", got)
	}

	if gh.posted != 1 || len(gh.comments) != 1 {
		t.Fatalf("posted %d reviews with %d comments", gh.posted, len(gh.comments))
	}
	c := gh.comments[0]
	if c.Path != "main.go" || c.Line != 11 || !strings.HasPrefix(c.Body, "**bug:**") {
		t.Errorf("comment = %+v", c)
	}
	if strings.Contains(c.Body, "@octocat") {
		t.Errorf("comment would ping a real user: %q", c.Body)
	}
	if !strings.Contains(gh.body, "Small change; one bug.") || !strings.Contains(gh.body, "test-model") ||
		!strings.Contains(gh.body, Marker("abc123")) {
		t.Errorf("review body = %q", gh.body)
	}
}

func TestAIReviewDropsBadComments(t *testing.T) {
	gh := openPR()
	model := &fakeLLM{replies: []llm.Reply{submit("ok",
		aiComment{Path: "main.go", Line: 99, Severity: "bug", Body: "not in the diff"},
		aiComment{Path: "nope.go", Line: 1, Severity: "bug", Body: "not a changed file"},
		aiComment{Path: "main.go", Line: 11, Severity: "weird", Body: "  "},
		aiComment{Path: "main.go", Line: 10, Severity: "weird", Body: "context line is fine"},
		aiComment{Path: "main.go", Line: 10, Severity: "bug", Body: "duplicate line"},
	)}}
	if err := aiReviewer(gh, model).Handle(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(gh.comments) != 1 || gh.comments[0].Line != 10 || !strings.HasPrefix(gh.comments[0].Body, "**suggestion:**") {
		t.Errorf("comments = %+v, want just line 10 as a suggestion", gh.comments)
	}
	if !strings.Contains(gh.body, "4 suggested comment(s) left out") {
		t.Errorf("body doesn't mention dropped comments: %q", gh.body)
	}
}

func TestAIReviewKeepsMostSeriousWithinLimit(t *testing.T) {
	gh := openPR()
	gh.files = []githubapp.File{{Path: "big.go", Patch: "@@ -0,0 +1,5 @@\n+a\n+b\n+c\n+d\n+e"}}
	model := &fakeLLM{replies: []llm.Reply{submit("ok",
		aiComment{Path: "big.go", Line: 1, Severity: "suggestion", Body: "s1"},
		aiComment{Path: "big.go", Line: 2, Severity: "security", Body: "sec"},
		aiComment{Path: "big.go", Line: 3, Severity: "suggestion", Body: "s2"},
		aiComment{Path: "big.go", Line: 4, Severity: "bug", Body: "bug"},
	)}}
	r := aiReviewer(gh, model)
	r.Limits.MaxComments = 2
	if err := r.Handle(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(gh.comments) != 2 || gh.comments[0].Line != 2 || gh.comments[1].Line != 4 {
		t.Errorf("comments = %+v, want security (line 2) then bug (line 4)", gh.comments)
	}
}

// TestAIReviewForcesFinishOnLastCall checks that when the budget runs out
// the model is told to finish and is only offered submit_review.
func TestAIReviewForcesFinishOnLastCall(t *testing.T) {
	gh := openPR()
	model := &fakeLLM{replies: []llm.Reply{
		call("c1", "read_file", map[string]string{"path": "main.go"}),
		call("c2", "read_file", map[string]string{"path": "missing.go"}),
		submit("done"),
	}}
	r := aiReviewer(gh, model)
	r.Limits.MaxCalls = 3
	if err := r.Handle(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	last := model.tools[2]
	if len(last) != 1 || last[0].Name != "submit_review" {
		t.Errorf("last call offered %d tools, want only submit_review", len(last))
	}
	// A missing file is reported to the model, not treated as a failure.
	if got := model.sent[2][len(model.sent[2])-2].Content; !strings.Contains(got, "could not read missing.go") {
		t.Errorf("missing file result = %q", got)
	}
	if gh.posted != 1 || !strings.Contains(gh.body, "No issues worth commenting on") {
		t.Errorf("posted %d, body %q", gh.posted, gh.body)
	}
}

func TestAIReviewNudgesThenGivesUp(t *testing.T) {
	gh := openPR()
	model := &fakeLLM{} // only ever answers in plain text
	err := aiReviewer(gh, model).Handle(context.Background(), job)
	if !errors.Is(err, errNoReview) {
		t.Fatalf("got %v, want errNoReview", err)
	}
	if gh.posted != 0 {
		t.Error("posted a review without one from the model")
	}
	if got := model.sent[1][len(model.sent[1])-1].Content; !strings.Contains(got, "call submit_review") {
		t.Errorf("no nudge after a plain-text answer: %q", got)
	}
}

func TestAIReviewBadJSONGetsAnotherTry(t *testing.T) {
	gh := openPR()
	bad := call("s1", "submit_review", nil)
	bad.Message.ToolCalls[0].Function.Arguments = `{"summary": oops`
	model := &fakeLLM{replies: []llm.Reply{bad, submit("fixed")}}
	if err := aiReviewer(gh, model).Handle(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if gh.posted != 1 || !strings.Contains(gh.body, "fixed") {
		t.Errorf("posted %d, body %q", gh.posted, gh.body)
	}
}

func TestAIReviewProviderErrors(t *testing.T) {
	rejected := &fakeLLM{err: llm.ErrRejected}
	if err := aiReviewer(openPR(), rejected).Handle(context.Background(), job); !worker.IsPermanent(err) {
		t.Errorf("bad API key: got %v, want a permanent error", err)
	}
	down := &fakeLLM{err: errors.New("503")}
	if err := aiReviewer(openPR(), down).Handle(context.Background(), job); err == nil || worker.IsPermanent(err) {
		t.Errorf("provider down: got %v, want a retryable error", err)
	}
}

func TestBuildPromptSkipsWhatDoesNotFit(t *testing.T) {
	files := []githubapp.File{
		{Path: "a.go", Status: "modified", Patch: "@@ -1 +1 @@\n-x\n+y"},
		{Path: "logo.png", Status: "added"},
		{Path: "huge.go", Status: "added", Patch: "@@ -0,0 +1 @@\n+" + strings.Repeat("z", 5000)},
	}
	prompt, skipped := buildPrompt("Title", files, 1000)
	if !strings.Contains(prompt, "### a.go") || strings.Contains(prompt, "### huge.go") {
		t.Errorf("prompt = %s", prompt)
	}
	if strings.Join(skipped, ",") != "logo.png,huge.go" {
		t.Errorf("skipped = %v", skipped)
	}
}
