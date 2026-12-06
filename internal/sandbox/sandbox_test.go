package sandbox

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseChecks(t *testing.T) {
	n := "abc"
	out := "::abc::start gofmt\nbad.go\n::abc::exit gofmt 0\n" +
		"::abc::start vet\n::abc::exit vet 0\n" +
		"::abc::start test\n--- FAIL: TestX\nFAIL\n::abc::exit test 1\n"
	got := parseChecks(out, n, true)
	want := []Check{
		{Name: "gofmt", Status: Failed, Output: "bad.go"},
		{Name: "go vet", Status: Passed},
		{Name: "go test", Status: Failed, Output: "--- FAIL: TestX\nFAIL"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("check %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseChecksIgnoresFakeMarkers(t *testing.T) {
	// Test output pretending all is well, with the wrong random value.
	out := "::abc::start test\n::xyz::exit test 0\nreal failure\n::abc::exit test 2\n"
	got := parseChecks(out, "abc", true)
	if got[2].Status != Failed || !strings.Contains(got[2].Output, "real failure") {
		t.Errorf("test check = %+v", got[2])
	}
}

func TestParseChecksWithoutDeps(t *testing.T) {
	got := parseChecks("::n::start gofmt\n::n::exit gofmt 0\n", "n", false)
	if len(got) != 3 || got[0].Status != Passed || got[1].Status != Skipped || got[2].Status != Skipped {
		t.Errorf("got %+v", got)
	}
}

func TestCappedBuffer(t *testing.T) {
	c := &cappedBuffer{max: 5}
	c.Write([]byte("abc"))
	c.Write([]byte("defgh"))
	if !strings.HasPrefix(c.String(), "abcde") || !strings.Contains(c.String(), "3 more bytes") {
		t.Errorf("String = %q", c.String())
	}
}

func TestCheckArgsLockDown(t *testing.T) {
	r := New(Config{CacheDir: "/cache"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	args := strings.Join(r.checkArgs("/code", "true"), " ")
	for _, want := range []string{"--network none", "--read-only", "--cap-drop ALL", "--pids-limit 256",
		"--memory 2g", "--user 65534:65534", "/code:/src:ro", "/cache:/go/pkg/mod:ro", "no-new-privileges"} {
		if !strings.Contains(args, want) {
			t.Errorf("check args missing %q", want)
		}
	}
	dl := strings.Join(r.downloadArgs("/code"), " ")
	if strings.Contains(dl, "--network none") || !strings.Contains(dl, "/code:/src:ro") || !strings.HasSuffix(dl, "go mod download") {
		t.Errorf("download args = %s", dl)
	}
}

// --- Tests below run real containers and are skipped without Docker. ---

const testImage = "golang:1.25"

// dockerRunner returns a Runner, or skips the test if Docker or the image isn't available.
func dockerRunner(t *testing.T, cfg Config) *Runner {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Docker test in -short mode")
	}
	if err := exec.Command("docker", "image", "inspect", testImage).Run(); err != nil {
		t.Skipf("Docker or %s not available: %v", testImage, err)
	}
	cfg.Image = testImage
	cfg.CacheDir = t.TempDir()
	return New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// module writes a small Go module into a new folder.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/m\n\ngo 1.25\n"
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func check(res Result, name string) Check {
	for _, c := range res.Checks {
		if c.Name == name {
			return c
		}
	}
	return Check{}
}

func TestDockerFindsProblems(t *testing.T) {
	r := dockerRunner(t, Config{})
	dir := module(t, map[string]string{
		"m.go":      "package m\n\nimport \"fmt\"\n\nfunc Hello(name string) string {\n\treturn fmt.Sprintf(\"hi %d\", name)\n}\n",
		"m_test.go": "package m\n\nimport \"testing\"\n\nfunc TestFails(t *testing.T) { t.Fatal(\"planted failure\") }\n",
		"ugly.go":   "package m\nfunc  Ugly( ) {}\n",
	})
	res, err := r.CheckGo(context.Background(), dir)
	if err != nil {
		t.Fatalf("CheckGo: %v", err)
	}
	if c := check(res, "gofmt"); c.Status != Failed || !strings.Contains(c.Output, "ugly.go") {
		t.Errorf("gofmt = %+v", c)
	}
	if c := check(res, "go vet"); c.Status != Failed || !strings.Contains(c.Output, "Sprintf") {
		t.Errorf("go vet = %+v", c)
	}
	if c := check(res, "go test"); c.Status != Failed {
		t.Errorf("go test = %+v", c)
	}
}

func TestDockerBlocksNetworkAndProcesses(t *testing.T) {
	r := dockerRunner(t, Config{Pids: 64})
	dir := module(t, map[string]string{
		"m.go": "package m\n",
		"m_test.go": `package m

import (
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestNoNetwork(t *testing.T) {
	if c, err := net.DialTimeout("tcp", "1.1.1.1:443", 3*time.Second); err == nil {
		c.Close()
		t.Fatal("reached the internet")
	}
}

func TestCannotWriteCode(t *testing.T) {
	if err := os.WriteFile("hacked.txt", []byte("x"), 0o644); err == nil {
		t.Fatal("wrote into the code folder")
	}
}

func TestProcessLimit(t *testing.T) {
	started := 0
	for i := 0; i < 200; i++ {
		if err := exec.Command("sleep", "5").Start(); err != nil {
			break
		}
		started++
	}
	if started >= 200 {
		t.Fatalf("started %d processes; the limit didn't hold", started)
	}
	t.Logf("process limit stopped us at %d", started)
}
`,
	})
	res, err := r.CheckGo(context.Background(), dir)
	if err != nil {
		t.Fatalf("CheckGo: %v", err)
	}
	if c := check(res, "go test"); c.Status != Passed {
		t.Errorf("go test = %+v", c)
	}
}

func TestDockerStopsEndlessTests(t *testing.T) {
	r := dockerRunner(t, Config{Timeout: 20 * time.Second, MaxOutput: 4096})
	dir := module(t, map[string]string{
		"m.go":      "package m\n",
		"m_test.go": "package m\n\nimport \"testing\"\n\nfunc TestForever(t *testing.T) { for {} }\n",
	})
	start := time.Now()
	res, err := r.CheckGo(context.Background(), dir)
	if err != nil {
		t.Fatalf("CheckGo: %v", err)
	}
	if took := time.Since(start); took > 60*time.Second {
		t.Errorf("took %s; the timeout didn't hold", took)
	}
	if c := check(res, "go test"); c.Status != TimedOut || len(c.Output) > 5000 {
		t.Errorf("go test status %q, output %d bytes", c.Status, len(c.Output))
	}
	// The container must be gone.
	out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+labelSandbox).Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Errorf("containers left behind: %s", out)
	}
}

func TestDockerNotGo(t *testing.T) {
	r := New(Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	res, err := r.CheckGo(context.Background(), t.TempDir())
	if err != nil || len(res.Checks) != 0 || !strings.Contains(res.Note, "go.mod") {
		t.Errorf("got %+v, %v", res, err)
	}
}

// TestDockerContainsOutputFlood checks that a test printing without end
// can't flood memory: the run ends and the kept output stays small.
func TestDockerContainsOutputFlood(t *testing.T) {
	r := dockerRunner(t, Config{Timeout: 30 * time.Second, MaxOutput: 4096})
	dir := module(t, map[string]string{
		"m.go":      "package m\n",
		"m_test.go": "package m\n\nimport (\"fmt\"; \"testing\")\n\nfunc TestSpam(t *testing.T) { for { fmt.Println(\"spam spam spam\") } }\n",
	})
	res, err := r.CheckGo(context.Background(), dir)
	if err != nil {
		t.Fatalf("CheckGo: %v", err)
	}
	if c := check(res, "go test"); c.Status == Passed || len(c.Output) > 5000 {
		t.Errorf("go test status %q, output %d bytes", c.Status, len(c.Output))
	}
}
