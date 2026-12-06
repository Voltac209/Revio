// Package sandbox runs a pull request's own checks (format, vet, tests) on
// its code inside a locked-down Docker container, so untrusted code can't
// reach the network, the host's files or more than its share of the machine.
package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config sets the container image and the limits for each run.
type Config struct {
	Docker          string        // docker command (default "docker")
	Image           string        // image with the Go toolchain (default golang:1.25)
	CacheDir        string        // host folder for downloaded Go modules, shared between runs
	Memory          string        // memory cap, including /tmp, e.g. "2g" (default)
	CPUs            string        // CPU cap, e.g. "1" (default)
	Pids            int           // most processes at once (default 256)
	Timeout         time.Duration // most time for all checks (default 3m)
	DownloadTimeout time.Duration // most time to download modules (default 2m)
	MaxOutput       int           // most output bytes kept per run (default 1 MB)
}

// withDefaults fills in any setting left empty.
func (c Config) withDefaults() Config {
	if c.Docker == "" {
		c.Docker = "docker"
	}
	if c.Image == "" {
		c.Image = "golang:1.25"
	}
	if c.CacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			base = os.TempDir()
		}
		c.CacheDir = filepath.Join(base, "revio", "gomod")
	}
	if c.Memory == "" {
		c.Memory = "2g"
	}
	if c.CPUs == "" {
		c.CPUs = "1"
	}
	if c.Pids <= 0 {
		c.Pids = 256
	}
	if c.Timeout <= 0 {
		c.Timeout = 3 * time.Minute
	}
	if c.DownloadTimeout <= 0 {
		c.DownloadTimeout = 2 * time.Minute
	}
	if c.MaxOutput <= 0 {
		c.MaxOutput = 1 << 20
	}
	return c
}

// Check states.
const (
	Passed   = "passed"
	Failed   = "failed"
	TimedOut = "timed out"
	Skipped  = "skipped"
)

// Check is the result of one command, e.g. "go vet".
type Check struct {
	Name   string // gofmt, go vet, go test
	Status string // Passed, Failed, TimedOut or Skipped
	Output string // what it printed (possibly shortened)
}

// Result is everything one sandbox run found.
type Result struct {
	Checks []Check
	Note   string // why checks were skipped or cut short, if they were
}

// Runner runs checks in containers.
type Runner struct {
	cfg Config
	log *slog.Logger
}

// New makes a Runner.
func New(cfg Config, log *slog.Logger) *Runner {
	return &Runner{cfg: cfg.withDefaults(), log: log}
}

// labels mark Revio's containers so leftovers can be found and removed.
const (
	labelSandbox = "revio.sandbox"
	labelExpires = "revio.expires"
)

// CheckGo runs gofmt, go vet and go test on the Go module in dir.
// Problems running Docker are returned as errors; problems in the code
// show up as failed checks.
func (r *Runner) CheckGo(ctx context.Context, dir string) (Result, error) {
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return Result{Note: "No go.mod at the repository root; checks only run for Go modules."}, nil
	}
	if err := os.MkdirAll(r.cfg.CacheDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("sandbox cache: %w", err)
	}
	// Let the unprivileged user in the container read the code.
	if err := os.Chmod(dir, 0o755); err != nil {
		return Result{}, err
	}

	// Step 1: download dependencies, with network but without running any of the PR's code.
	var note string
	dl, err := r.run(ctx, r.downloadArgs(dir), r.cfg.DownloadTimeout)
	if err != nil {
		return Result{}, err
	}
	depsOK := dl.exitCode == 0 && !dl.timedOut
	if !depsOK {
		note = "Dependencies could not be downloaded, so go vet and go test were skipped."
		r.log.Info("sandbox dependency download failed", "exit", dl.exitCode, "timed_out", dl.timedOut, "output", firstLines(dl.output, 5))
	}

	// Step 2: run the checks with no network.
	nonce := newNonce()
	out, err := r.run(ctx, r.checkArgs(dir, checkScript(nonce, depsOK)), r.cfg.Timeout)
	if err != nil {
		return Result{}, err
	}
	checks := parseChecks(out.output, nonce, depsOK)
	if out.timedOut {
		note = strings.TrimSpace(note + fmt.Sprintf(" Checks were stopped after %s.", r.cfg.Timeout))
		for i := range checks {
			if checks[i].Status == "" {
				checks[i].Status = TimedOut
			}
		}
	}
	for i := range checks {
		if checks[i].Status == "" {
			checks[i].Status = Failed // the container died mid-check (e.g. out of memory)
		}
	}
	return Result{Checks: checks, Note: note}, nil
}

// commonArgs are the limits every container gets.
func (r *Runner) commonArgs(timeout time.Duration) []string {
	expires := time.Now().Add(timeout + time.Minute).Unix()
	return []string{
		"run", "--rm", "-i",
		"--name", "revio-sandbox-" + newNonce()[:12],
		"--label", labelSandbox + "=1",
		"--label", labelExpires + "=" + strconv.FormatInt(expires, 10),
		"--memory", r.cfg.Memory, "--memory-swap", r.cfg.Memory, // no extra swap
		"--cpus", r.cfg.CPUs,
		"--pids-limit", strconv.Itoa(r.cfg.Pids), // stops fork bombs
		"--read-only",                       // only /tmp is writable
		"--tmpfs", "/tmp:rw,exec,size=512m", // scratch space, capped
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--log-driver", "none", // Docker keeps no copy of the output
		"-e", "HOME=/tmp", "-e", "GOCACHE=/tmp/gocache", "-e", "GOTOOLCHAIN=local",
		"-e", "CGO_ENABLED=0",
		"-e", "GOFLAGS=-p=2", // compile two packages at a time, to stay under the memory cap
		"-w", "/src",
	}
}

// downloadArgs fetch the module's dependencies into the shared cache.
// This step has network access but only runs "go mod download", which
// reads go.mod and never runs the PR's code.
func (r *Runner) downloadArgs(dir string) []string {
	args := r.commonArgs(r.cfg.DownloadTimeout)
	args = append(args,
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", dir+":/src:ro",
		"-v", r.cfg.CacheDir+":/go/pkg/mod",
		r.cfg.Image, "go", "mod", "download")
	return args
}

// checkArgs run the checks with no network, as an unprivileged user,
// with the code and module cache read-only.
func (r *Runner) checkArgs(dir, script string) []string {
	args := r.commonArgs(r.cfg.Timeout)
	args = append(args,
		"--network", "none",
		"--user", "65534:65534", // "nobody"
		"-e", "GOPROXY=off",
		"-v", dir+":/src:ro",
		"-v", r.cfg.CacheDir+":/go/pkg/mod:ro",
		r.cfg.Image, "sh", "-c", script)
	return args
}

// checkScript runs each check and prints markers around its output. The
// markers carry a random value so code under test can't easily fake them.
func checkScript(nonce string, withDeps bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "run() { n=$1; shift; echo '::%s::start' \"$n\"; \"$@\" 2>&1; echo '::%s::exit' \"$n\" $?; }\n", nonce, nonce)
	b.WriteString("run gofmt gofmt -l .\n")
	if withDeps {
		b.WriteString("run vet go vet ./...\n")
		b.WriteString("run test go test -count=1 ./...\n")
	}
	return b.String()
}

// checkNames maps script names to the names shown in reviews.
var checkNames = map[string]string{"gofmt": "gofmt", "vet": "go vet", "test": "go test"}

// parseChecks splits the run's output into one Check per command.
func parseChecks(output, nonce string, withDeps bool) []Check {
	order := []string{"gofmt"}
	if withDeps {
		order = append(order, "vet", "test")
	}
	byName := map[string]*Check{}
	var checks []Check
	for _, n := range order {
		checks = append(checks, Check{Name: checkNames[n]})
	}
	if !withDeps {
		checks = append(checks, Check{Name: "go vet", Status: Skipped}, Check{Name: "go test", Status: Skipped})
	}
	// Point at the final slice (appending above may have moved it).
	for i, n := range order {
		byName[n] = &checks[i]
	}

	start, exit := "::"+nonce+"::start ", "::"+nonce+"::exit "
	var cur *Check
	var buf strings.Builder
	sc := bufio.NewScanner(strings.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, start):
			cur, buf = byName[strings.TrimPrefix(line, start)], strings.Builder{}
		case strings.HasPrefix(line, exit) && cur != nil:
			fields := strings.Fields(strings.TrimPrefix(line, exit))
			code := -1
			if len(fields) == 2 {
				code, _ = strconv.Atoi(fields[1])
			}
			cur.Output = strings.TrimSpace(buf.String())
			cur.Status = Passed
			// gofmt -l exits 0 even when it lists unformatted files.
			if code != 0 || (cur.Name == "gofmt" && cur.Output != "") {
				cur.Status = Failed
			}
			cur = nil
		case cur != nil:
			buf.WriteString(line + "\n")
		}
	}
	if cur != nil { // cut off mid-check
		cur.Output = strings.TrimSpace(buf.String())
	}
	return checks
}

// runResult is what one container run produced.
type runResult struct {
	output   string
	exitCode int
	timedOut bool
}

// run starts one container and waits for it, up to timeout. On timeout or
// cancel, the container itself is killed, not just the docker command.
func (r *Runner) run(ctx context.Context, args []string, timeout time.Duration) (runResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := containerName(args)

	cmd := exec.CommandContext(ctx, r.cfg.Docker, args...)
	out := &cappedBuffer{max: r.cfg.MaxOutput}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Cancel = func() error {
		kill := exec.Command(r.cfg.Docker, "rm", "-f", name)
		_ = kill.Run()
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 15 * time.Second

	err := cmd.Run()
	res := runResult{output: out.String(), timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case res.timedOut:
		res.exitCode = -1
	case ctx.Err() != nil:
		return res, ctx.Err() // the job was cancelled
	case errors.As(err, &exitErr):
		res.exitCode = exitErr.ExitCode()
		// 125-127 are Docker's own errors (bad image, can't start), not the code's.
		if res.exitCode >= 125 && res.exitCode <= 127 && !strings.Contains(res.output, "::") {
			return res, fmt.Errorf("sandbox: docker failed (exit %d): %s", res.exitCode, firstLines(res.output, 3))
		}
	default:
		return res, fmt.Errorf("sandbox: run docker: %w", err)
	}
	return res, nil
}

// Sweep removes Revio containers that outlived their time limit, e.g.
// because a worker crashed mid-run. It returns how many it removed.
func (r *Runner) Sweep(ctx context.Context) (int, error) {
	out, err := exec.CommandContext(ctx, r.cfg.Docker, "ps", "-a",
		"--filter", "label="+labelSandbox,
		"--format", `{{.ID}} {{.Label "`+labelExpires+`"}}`).Output()
	if err != nil {
		return 0, fmt.Errorf("sandbox sweep: %w", err)
	}
	var stale []string
	now := time.Now().Unix()
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if exp, err := strconv.ParseInt(f[1], 10, 64); err == nil && exp < now {
			stale = append(stale, f[0])
		}
	}
	if len(stale) == 0 {
		return 0, nil
	}
	if err := exec.CommandContext(ctx, r.cfg.Docker, append([]string{"rm", "-f"}, stale...)...).Run(); err != nil {
		return 0, fmt.Errorf("sandbox sweep: %w", err)
	}
	return len(stale), nil
}

// containerName finds the --name value in docker run arguments.
func containerName(args []string) string {
	for i, a := range args {
		if a == "--name" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// cappedBuffer keeps the first max bytes written and quietly drops the rest,
// so a run that prints gigabytes can't fill memory.
type cappedBuffer struct {
	buf     bytes.Buffer
	max     int
	dropped int
}

// Write keeps what fits and counts the rest as dropped. It never fails,
// so the program writing output is never blocked.
func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	if room > 0 {
		if len(p) <= room {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:room])
			c.dropped += len(p) - room
		}
	} else {
		c.dropped += len(p)
	}
	return len(p), nil
}

// String returns the kept output, noting how much was dropped.
func (c *cappedBuffer) String() string {
	if c.dropped > 0 {
		return c.buf.String() + fmt.Sprintf("\n… (%d more bytes of output dropped)\n", c.dropped)
	}
	return c.buf.String()
}

// newNonce returns a random hex string.
func newNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// firstLines returns the first n lines of s.
func firstLines(s string, n int) string {
	lines := strings.SplitN(strings.TrimSpace(s), "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// workDirPrefix names the temporary folders that hold a PR's code.
const workDirPrefix = "revio-sandbox-"

// NewWorkDir makes an empty temporary folder for one run's code.
// The caller removes it when done.
func NewWorkDir() (string, error) {
	return os.MkdirTemp("", workDirPrefix+"*")
}

// SweepWorkDirs removes code folders older than maxAge, left behind if a
// worker crashed mid-run. It returns how many it removed.
func SweepWorkDirs(maxAge time.Duration) int {
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), workDirPrefix+"*"))
	removed := 0
	for _, m := range matches {
		info, err := os.Stat(m)
		if err == nil && time.Since(info.ModTime()) > maxAge && os.RemoveAll(m) == nil {
			removed++
		}
	}
	return removed
}
