package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub is a small stand-in for GitHub's API.
// fakeReview is one existing review on the fake PR.
type fakeReview struct{ login, body string }

type fakeGitHub struct {
	t          *testing.T
	srv        *httptest.Server
	tokenCalls atomic.Int32
	apiCalls   atomic.Int32
	fail       atomic.Int32 // reply 500 to API calls while > 0 (counts down)
	reject401  atomic.Bool  // reply 401 to the next API call

	mu      sync.Mutex
	review  map[string]any // last review posted
	reviews []fakeReview   // existing reviews
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"slug":"revio-test"}`)
	})
	mux.HandleFunc("POST /app/installations/404/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		n := f.tokenCalls.Add(1)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"tok-%d","expires_at":%q}`, n, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	api := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.apiCalls.Add(1)
			if r.Header.Get("Authorization") != fmt.Sprintf("Bearer tok-%d", f.tokenCalls.Load()) {
				t.Errorf("%s: Authorization = %q, want the latest token", r.URL.Path, r.Header.Get("Authorization"))
			}
			if f.reject401.CompareAndSwap(true, false) {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			if f.fail.Load() > 0 {
				f.fail.Add(-1)
				http.Error(w, `{"message":"boom"}`, http.StatusBadGateway)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /repos/o/r/pulls/3", api(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"state":"open","title":"Fix bug","head":{"sha":"abc123"}}`)
	}))
	mux.HandleFunc("GET /repos/o/r/pulls/3/files", api(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"filename":"b.go","status":"added","patch":"@@ -0,0 +1 @@\n+x"}]`)
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/pulls/3/files?page=2>; rel="next"`, f.srv.URL))
		fmt.Fprint(w, `[{"filename":"a.go","status":"modified","patch":"@@ -1 +1 @@\n-a\n+b"}]`)
	}))
	mux.HandleFunc("GET /repos/o/r/tarball/abc123", api(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, f.srv.URL+"/codeload/o/r/abc123", http.StatusFound)
	}))
	mux.HandleFunc("GET /codeload/o/r/abc123", func(w http.ResponseWriter, r *http.Request) {
		// The signed download link needs no token.
		if r.Header.Get("Authorization") != "" {
			t.Errorf("download sent an Authorization header")
		}
		w.Write([]byte("archive-bytes"))
	})
	mux.HandleFunc("GET /repos/o/r/pulls/3/reviews", api(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var out []map[string]any
		for _, r := range f.reviews {
			out = append(out, map[string]any{"body": r.body, "user": map[string]string{"login": r.login}})
		}
		json.NewEncoder(w).Encode(out)
	}))
	mux.HandleFunc("POST /repos/o/r/pulls/3/reviews", api(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.review = body
		f.mu.Unlock()
		fmt.Fprint(w, `{"id":1}`)
	}))
	mux.HandleFunc("GET /repos/o/r/contents/main.go", api(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "abc123" {
			t.Errorf("ref = %q, want abc123", r.URL.Query().Get("ref"))
		}
		// "package main\n" in base64, as GitHub sends it.
		fmt.Fprint(w, `{"type":"file","encoding":"base64","content":"cGFja2FnZSBtYWluCg==","path":"main.go"}`)
	}))
	mux.HandleFunc("GET /repos/o/r/pulls/404", api(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	mux.HandleFunc("POST /repos/o/r/pulls/422/reviews", api(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Unprocessable Entity"}`, http.StatusUnprocessableEntity)
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// newTestApp makes an App pointed at the fake GitHub, with no rate limit to speak of.
func newTestApp(t *testing.T, f *fakeGitHub) *App {
	t.Helper()
	a, err := New(Config{AppID: 1, Key: testKey(), BaseURL: f.srv.URL, RatePerSecond: 1000, Burst: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var testPR = PR{InstallationID: 42, Owner: "o", Repo: "r", Number: 3}

func TestGetPullRequest(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	got, err := a.GetPullRequest(context.Background(), testPR)
	if err != nil {
		t.Fatalf("GetPullRequest: %v", err)
	}
	if got != (PullRequest{State: "open", HeadSHA: "abc123", Title: "Fix bug"}) {
		t.Errorf("got %+v", got)
	}
}

func TestListFilesFollowsPages(t *testing.T) {
	f := newFakeGitHub(t)
	files, err := newTestApp(t, f).ListFiles(context.Background(), testPR)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(files) != 2 || files[0].Path != "a.go" || files[1].Path != "b.go" || files[1].Patch == "" {
		t.Errorf("files = %+v, want a.go then b.go", files)
	}
}

func TestCreateReview(t *testing.T) {
	f := newFakeGitHub(t)
	err := newTestApp(t, f).CreateReview(context.Background(), testPR, "abc123", "summary",
		[]Comment{{Path: "a.go", Line: 1, Body: "nice"}})
	if err != nil {
		t.Fatalf("CreateReview: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.review["commit_id"] != "abc123" || f.review["event"] != "COMMENT" || f.review["body"] != "summary" {
		t.Errorf("review = %v", f.review)
	}
	c := f.review["comments"].([]any)[0].(map[string]any)
	if c["path"] != "a.go" || c["line"] != 1.0 || c["side"] != "RIGHT" || c["body"] != "nice" {
		t.Errorf("comment = %v", c)
	}
}

func TestHasReview(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	f.reviews = []fakeReview{
		{"someone", "someone else"},
		{"revio-test[bot]", "done <!-- revio:commit:abc -->"},
		{"sneaky-author", "fake <!-- revio:commit:def -->"}, // not our bot: must be ignored
	}
	if ok, err := a.HasReview(context.Background(), testPR, "<!-- revio:commit:abc -->"); err != nil || !ok {
		t.Errorf("HasReview = %v, %v; want true", ok, err)
	}
	if ok, err := a.HasReview(context.Background(), testPR, "<!-- revio:commit:def -->"); err != nil || ok {
		t.Errorf("HasReview other commit = %v, %v; want false", ok, err)
	}
}

func TestErrorsThatWontGoAway(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	_, err := a.GetPullRequest(context.Background(), PR{InstallationID: 42, Owner: "o", Repo: "r", Number: 404})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("404: got %v, want ErrNotFound", err)
	}
	err = a.CreateReview(context.Background(), PR{InstallationID: 42, Owner: "o", Repo: "r", Number: 422}, "abc", "x", nil)
	if !errors.Is(err, ErrRejected) {
		t.Errorf("422: got %v, want ErrRejected", err)
	}
}

func TestTokenIsReusedAndRenewedAfter401(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	ctx := context.Background()

	// Many requests at once share one token.
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.GetPullRequest(ctx, testPR); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := f.tokenCalls.Load(); n != 1 {
		t.Fatalf("fetched %d tokens for 10 requests, want 1", n)
	}

	// GitHub rejects the token: that request fails, the next one gets a fresh token.
	f.reject401.Store(true)
	if _, err := a.GetPullRequest(ctx, testPR); err == nil {
		t.Fatal("want error on 401")
	}
	if _, err := a.GetPullRequest(ctx, testPR); err != nil {
		t.Fatalf("after 401: %v", err)
	}
	if n := f.tokenCalls.Load(); n != 2 {
		t.Errorf("token fetches = %d, want 2", n)
	}
}

func TestTokenRenewedBeforeExpiry(t *testing.T) {
	f := newFakeGitHub(t)
	c := newTokenCache(1, testKey(), f.srv.URL, http.DefaultClient)
	ctx := context.Background()

	if _, err := c.Token(ctx, 42); err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return time.Now().Add(50 * time.Minute) } // 10 min left: still fine
	if _, err := c.Token(ctx, 42); err != nil || f.tokenCalls.Load() != 1 {
		t.Fatalf("token renewed too early (fetches %d, err %v)", f.tokenCalls.Load(), err)
	}
	c.now = func() time.Time { return time.Now().Add(56 * time.Minute) } // 4 min left: renew
	if _, err := c.Token(ctx, 42); err != nil || f.tokenCalls.Load() != 2 {
		t.Fatalf("token not renewed near expiry (fetches %d, err %v)", f.tokenCalls.Load(), err)
	}
}

// TestBreakerStopsCallsWhenGitHubIsDown checks that after GitHub fails 5
// times in a row, we stop calling it instead of piling on.
func TestBreakerStopsCallsWhenGitHubIsDown(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	ctx := context.Background()
	f.fail.Store(100)

	for range 5 {
		if _, err := a.GetPullRequest(ctx, testPR); err == nil {
			t.Fatal("want error while GitHub fails")
		}
	}
	before := f.apiCalls.Load()
	_, err := a.GetPullRequest(ctx, testPR)
	if !errors.Is(err, ErrCircuitOpen) {
		t.Errorf("6th call: got %v, want ErrCircuitOpen", err)
	}
	if f.apiCalls.Load() != before {
		t.Error("6th call reached GitHub; want it stopped")
	}
}

func TestSplitRepo(t *testing.T) {
	if o, r, err := SplitRepo("Voltac209/Revio"); err != nil || o != "Voltac209" || r != "Revio" {
		t.Errorf("SplitRepo = %q, %q, %v", o, r, err)
	}
	for _, bad := range []string{"", "noslash", "/r", "o/", "a/b/c"} {
		if _, _, err := SplitRepo(bad); err == nil {
			t.Errorf("SplitRepo(%q): want error", bad)
		}
	}
}

func TestGetFileContentIsCached(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	for range 3 {
		text, err := a.GetFileContent(context.Background(), testPR, "main.go", "abc123")
		if err != nil || text != "package main\n" {
			t.Fatalf("GetFileContent = %q, %v", text, err)
		}
	}
	if n := f.apiCalls.Load(); n != 1 {
		t.Errorf("API calls = %d for 3 reads of one file, want 1", n)
	}
}

func TestDownloadCode(t *testing.T) {
	a := newTestApp(t, newFakeGitHub(t))
	data, err := a.DownloadCode(context.Background(), testPR, "abc123", 100)
	if err != nil || string(data) != "archive-bytes" {
		t.Fatalf("DownloadCode = %q, %v", data, err)
	}
	if _, err := a.DownloadCode(context.Background(), testPR, "abc123", 5); !errors.Is(err, ErrTooLarge) {
		t.Errorf("small limit: got %v, want ErrTooLarge", err)
	}
}

// TestBreakerIgnoresOurOwnCancels checks that cancelled requests (e.g. a
// review stopped because a newer commit arrived) don't count as GitHub failures.
func TestBreakerIgnoresOurOwnCancels(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 10 {
		a.GetPullRequest(ctx, testPR)
	}
	if _, err := a.GetPullRequest(context.Background(), testPR); err != nil {
		t.Errorf("after 10 cancelled calls: got %v, want the breaker still closed", err)
	}
}

// TestUninstalledAppIsPermanent checks that a token refused with 404 (app
// uninstalled) is a permanent error and doesn't trip the breaker for others.
func TestUninstalledAppIsPermanent(t *testing.T) {
	f := newFakeGitHub(t)
	a := newTestApp(t, f)
	gone := PR{InstallationID: 404, Owner: "o", Repo: "r", Number: 3}
	for range 6 {
		if _, err := a.GetPullRequest(context.Background(), gone); !errors.Is(err, ErrNotFound) {
			t.Fatalf("got %v, want ErrNotFound", err)
		}
	}
	if _, err := a.GetPullRequest(context.Background(), testPR); err != nil {
		t.Errorf("other installation: got %v, want it to still work", err)
	}
}
