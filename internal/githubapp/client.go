package githubapp

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	gogh "github.com/google/go-github/v90/github"
	"golang.org/x/time/rate"
)

// Config is what the App needs to sign in to GitHub.
type Config struct {
	AppID   int64
	Key     *rsa.PrivateKey
	BaseURL string       // GitHub API address; default https://api.github.com/
	HTTP    *http.Client // default: 30s timeout

	// Requests per second per installation, and how many may go at once.
	// Default 1/s with bursts of 20: well under GitHub's 5,000 an hour.
	RatePerSecond float64
	Burst         int
}

// App is a GitHub client signed in as Revio's GitHub App.
type App struct {
	cfg     Config
	tokens  *tokenCache
	breaker *breaker

	mu      sync.Mutex
	clients map[int64]*gogh.Client // one per installation, each with its own rate limit
	files   map[fileKey]string     // file contents by repo, commit and path

	download *http.Client // fetches code archives from GitHub's signed download links
	bot      string       // the app's own account, e.g. "revio-dev-voltac[bot]"; empty until known
}

// fileKey names one file at one commit. A commit's files never change,
// so a cached copy never goes out of date.
type fileKey struct{ owner, repo, ref, path string }

// maxCachedFiles caps the file cache; when full, it's emptied and starts again.
const maxCachedFiles = 500

// New creates an App. It doesn't contact GitHub until the first request.
func New(cfg Config) (*App, error) {
	if cfg.AppID <= 0 || cfg.Key == nil {
		return nil, errors.New("github app: app ID and private key are required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.github.com/"
	}
	if !strings.HasSuffix(cfg.BaseURL, "/") {
		cfg.BaseURL += "/"
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.RatePerSecond <= 0 {
		cfg.RatePerSecond = 1
	}
	if cfg.Burst <= 0 {
		cfg.Burst = 20
	}
	return &App{
		cfg:     cfg,
		tokens:  newTokenCache(cfg.AppID, cfg.Key, cfg.BaseURL, cfg.HTTP),
		breaker: newBreaker(5, 30*time.Second),
		clients: map[int64]*gogh.Client{},
		files:   map[fileKey]string{},

		download: &http.Client{Timeout: 2 * time.Minute},
	}, nil
}

// client returns the API client for one installation, creating it the first time.
func (a *App) client(installationID int64) (*gogh.Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[installationID]; ok {
		return c, nil
	}
	base := a.cfg.HTTP.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	transport := &limitTransport{
		limiter: rate.NewLimiter(rate.Limit(a.cfg.RatePerSecond), a.cfg.Burst),
		next: &authTransport{tokens: a.tokens, installationID: installationID,
			next: &breakerTransport{breaker: a.breaker, next: base}},
	}
	c, err := gogh.NewClient(
		gogh.WithHTTPClient(&http.Client{Timeout: a.cfg.HTTP.Timeout}),
		gogh.WithTransport(transport),
		gogh.WithURLs(&a.cfg.BaseURL, nil),
		gogh.WithUserAgent("revio"),
	)
	if err != nil {
		return nil, fmt.Errorf("github client: %w", err)
	}
	a.clients[installationID] = c
	return c, nil
}

// PR names one pull request, and the installation allowed to access it.
type PR struct {
	InstallationID int64
	Owner, Repo    string
	Number         int
}

// SplitRepo turns "owner/name" into its two parts.
func SplitRepo(fullName string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(fullName, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("bad repository name %q", fullName)
	}
	return owner, repo, nil
}

// PullRequest is the part of a pull request the reviewer needs.
type PullRequest struct {
	State   string // "open" or "closed"
	HeadSHA string // the latest commit
	Title   string
}

// GetPullRequest fetches a pull request's current state.
func (a *App) GetPullRequest(ctx context.Context, pr PR) (PullRequest, error) {
	c, err := a.client(pr.InstallationID)
	if err != nil {
		return PullRequest{}, err
	}
	p, _, err := c.PullRequests.Get(ctx, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return PullRequest{}, wrap("get pull request", err)
	}
	return PullRequest{State: p.GetState(), HeadSHA: p.GetHead().GetSHA(), Title: p.GetTitle()}, nil
}

// File is one changed file in a pull request.
type File struct {
	Path   string
	Status string // added, modified, removed, renamed, …
	Patch  string // the diff; empty for binary or very large files
}

// maxFilePages caps ListFiles at GitHub's own limit of 3,000 files (100 a page).
const maxFilePages = 30

// ListFiles lists every changed file, following GitHub's pages.
func (a *App) ListFiles(ctx context.Context, pr PR) ([]File, error) {
	c, err := a.client(pr.InstallationID)
	if err != nil {
		return nil, err
	}
	var files []File
	opts := &gogh.ListOptions{PerPage: 100}
	for range maxFilePages {
		page, resp, err := c.PullRequests.ListFiles(ctx, pr.Owner, pr.Repo, pr.Number, opts)
		if err != nil {
			return nil, wrap("list files", err)
		}
		for _, f := range page {
			files = append(files, File{Path: f.GetFilename(), Status: f.GetStatus(), Patch: f.GetPatch()})
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return files, nil
}

// GetFileContent returns a file's text at a given commit. Results are
// cached, so asking for the same file twice costs one API call.
func (a *App) GetFileContent(ctx context.Context, pr PR, path, ref string) (string, error) {
	key := fileKey{pr.Owner, pr.Repo, ref, path}
	a.mu.Lock()
	text, ok := a.files[key]
	a.mu.Unlock()
	if ok {
		return text, nil
	}

	c, err := a.client(pr.InstallationID)
	if err != nil {
		return "", err
	}
	file, _, _, err := c.Repositories.GetContents(ctx, pr.Owner, pr.Repo, path, &gogh.RepositoryContentGetOptions{Ref: ref})
	if err != nil {
		return "", wrap("get file", err)
	}
	if file == nil {
		return "", fmt.Errorf("get file: %w: %s is a folder", ErrNotFound, path)
	}
	text, err = file.GetContent()
	if err != nil {
		return "", fmt.Errorf("get file: %w", err)
	}

	a.mu.Lock()
	if len(a.files) >= maxCachedFiles {
		a.files = map[fileKey]string{}
	}
	a.files[key] = text
	a.mu.Unlock()
	return text, nil
}

// ErrTooLarge means a download was bigger than allowed.
var ErrTooLarge = errors.New("download too large")

// DownloadCode returns the repository's files at a commit, as a gzipped
// tar archive, read fully into memory up to maxBytes.
func (a *App) DownloadCode(ctx context.Context, pr PR, ref string, maxBytes int64) ([]byte, error) {
	c, err := a.client(pr.InstallationID)
	if err != nil {
		return nil, err
	}
	// GitHub answers with a short-lived download link rather than the archive itself.
	link, _, err := c.Repositories.GetArchiveLink(ctx, pr.Owner, pr.Repo, gogh.Tarball, &gogh.RepositoryContentGetOptions{Ref: ref}, 1)
	if err != nil {
		return nil, wrap("get download link", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.download.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download code: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download code: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("download code: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("download code: %w (over %d bytes)", ErrTooLarge, maxBytes)
	}
	return data, nil
}

// Comment is one review comment on a line of the new version of a file.
type Comment struct {
	Path string
	Line int
	Body string
}

// CreateReview posts a review (a summary plus line comments) on the given
// commit. It's posted as a plain comment: it never approves or blocks a PR.
func (a *App) CreateReview(ctx context.Context, pr PR, commitSHA, body string, comments []Comment) error {
	c, err := a.client(pr.InstallationID)
	if err != nil {
		return err
	}
	req := &gogh.PullRequestReviewRequest{
		CommitID: gogh.Ptr(commitSHA),
		Body:     gogh.Ptr(body),
		Event:    gogh.Ptr("COMMENT"),
	}
	for _, cm := range comments {
		req.Comments = append(req.Comments, &gogh.DraftReviewComment{
			Path: gogh.Ptr(cm.Path),
			Line: gogh.Ptr(cm.Line),
			Side: gogh.Ptr("RIGHT"),
			Body: gogh.Ptr(cm.Body),
		})
	}
	if _, _, err := c.PullRequests.CreateReview(ctx, pr.Owner, pr.Repo, pr.Number, req); err != nil {
		return wrap("create review", err)
	}
	return nil
}

// botLogin returns the account the app posts as, e.g. "revio-dev-voltac[bot]".
// It's asked from GitHub once and then remembered.
func (a *App) botLogin(ctx context.Context) (string, error) {
	a.mu.Lock()
	login := a.bot
	a.mu.Unlock()
	if login != "" {
		return login, nil
	}
	slug, err := a.tokens.appSlug(ctx)
	if err != nil {
		return "", err
	}
	login = slug + "[bot]"
	a.mu.Lock()
	a.bot = login
	a.mu.Unlock()
	return login, nil
}

// HasReview reports whether the app itself already posted a review whose
// text contains marker. Used to avoid posting the same review twice.
// Reviews by anyone else are ignored, so nobody can fake the marker.
func (a *App) HasReview(ctx context.Context, pr PR, marker string) (bool, error) {
	bot, err := a.botLogin(ctx)
	if err != nil {
		return false, err
	}
	c, err := a.client(pr.InstallationID)
	if err != nil {
		return false, err
	}
	opts := &gogh.ListOptions{PerPage: 100}
	for range maxFilePages {
		reviews, resp, err := c.PullRequests.ListReviews(ctx, pr.Owner, pr.Repo, pr.Number, opts)
		if err != nil {
			return false, wrap("list reviews", err)
		}
		for _, r := range reviews {
			if r.GetUser().GetLogin() == bot && strings.Contains(r.GetBody(), marker) {
				return true, nil
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return false, nil
}

// ErrNotFound means the pull request or repository doesn't exist, or the
// app can no longer see it (e.g. it was uninstalled). Retrying won't help.
var ErrNotFound = errors.New("not found on GitHub")

// ErrRejected means GitHub refused the request as invalid (HTTP 422), e.g.
// a comment on a line that isn't in the diff. Retrying won't help.
var ErrRejected = errors.New("rejected by GitHub")

// wrap adds context to a GitHub error, marking ones that won't go away on retry.
func wrap(what string, err error) error {
	var er *gogh.ErrorResponse
	if errors.As(err, &er) && er.Response != nil {
		switch er.Response.StatusCode {
		case http.StatusNotFound:
			return fmt.Errorf("%s: %w: %v", what, ErrNotFound, err)
		case http.StatusUnprocessableEntity:
			return fmt.Errorf("%s: %w: %v", what, ErrRejected, err)
		}
	}
	return fmt.Errorf("%s: %w", what, err)
}
