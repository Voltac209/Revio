package webhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrInvalidPayload means the body isn't valid JSON or is missing fields we need.
var ErrInvalidPayload = errors.New("invalid payload")

// Payload is what Revio needs to know from a webhook body.
type Payload struct {
	Action string         // e.g. "opened"; empty for events without an action
	Review *ReviewRequest // set only when this event should trigger a review
}

// ReviewRequest identifies the exact pull request commit to review.
type ReviewRequest struct {
	InstallationID int64  // which install of our GitHub App sent this
	RepoID         int64  // GitHub's permanent ID for the repository
	RepoFullName   string // e.g. "Voltac209/Revio"
	PRNumber       int
	HeadSHA        string    // the latest commit on the PR
	UpdatedAt      time.Time // when GitHub last updated the PR; decides which commit is newest
}

// reviewActions are the pull request actions that need a new review:
// a PR was opened, reopened, or got new commits ("synchronize").
var reviewActions = map[string]bool{
	"opened":      true,
	"reopened":    true,
	"synchronize": true,
}

// rawEvent holds only the fields we read from GitHub's JSON.
type rawEvent struct {
	Action       string `json:"action"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Repository *struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest *struct {
		Number    int       `json:"number"`
		UpdatedAt time.Time `json:"updated_at"`
		Head      struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
}

// Parse reads a webhook body. eventType is the X-GitHub-Event header,
// e.g. "pull_request". It returns an error if the body isn't valid JSON,
// or if it's a PR event that should be reviewed but is missing details.
func Parse(eventType string, body []byte) (Payload, error) {
	var raw rawEvent
	if err := json.Unmarshal(body, &raw); err != nil {
		return Payload{}, fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	p := Payload{Action: raw.Action}

	if eventType != "pull_request" || !reviewActions[raw.Action] {
		return p, nil // saved, but nothing to review
	}

	switch {
	case raw.Installation == nil || raw.Installation.ID == 0:
		return Payload{}, fmt.Errorf("%w: missing installation id", ErrInvalidPayload)
	case raw.Repository == nil || raw.Repository.ID == 0 || raw.Repository.FullName == "":
		return Payload{}, fmt.Errorf("%w: missing repository", ErrInvalidPayload)
	case raw.PullRequest == nil || raw.PullRequest.Number == 0 || raw.PullRequest.Head.SHA == "":
		return Payload{}, fmt.Errorf("%w: missing pull request number or head sha", ErrInvalidPayload)
	}

	p.Review = &ReviewRequest{
		InstallationID: raw.Installation.ID,
		RepoID:         raw.Repository.ID,
		RepoFullName:   raw.Repository.FullName,
		PRNumber:       raw.PullRequest.Number,
		HeadSHA:        raw.PullRequest.Head.SHA,
		UpdatedAt:      raw.PullRequest.UpdatedAt,
	}
	return p, nil
}
