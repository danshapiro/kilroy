package engine

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danshapiro/kilroy/internal/attractor/model"
	"github.com/danshapiro/kilroy/internal/attractor/runtime"
)

func TestIncludeInStageArchive(t *testing.T) {
	tests := []struct {
		name string
		rel  string
		want bool
	}{
		// Excluded: stage archives at root or nested depths.
		{name: "root stage.tgz", rel: "stage.tgz", want: false},
		{name: "root stage.tgz.tmp", rel: "stage.tgz.tmp", want: false},
		{name: "dot-slash stage.tgz", rel: "./stage.tgz", want: false},
		{name: "attempt nested stage.tgz", rel: "attempt_1/stage.tgz", want: false},
		{name: "attempt nested stage.tgz.tmp", rel: "attempt_1/stage.tgz.tmp", want: false},

		// Excluded: prior visit directories and anything inside them.
		{name: "visit_1 dir", rel: "visit_1", want: false},
		{name: "visit_1 stage.tgz", rel: "visit_1/stage.tgz", want: false},
		{name: "visit_12 response.md", rel: "visit_12/response.md", want: false},
		{name: "dot-slash visit_3 events.json", rel: "./visit_3/events.json", want: false},

		// Excluded: sensitive codex state paths.
		{name: "codex-home dir", rel: "codex-home", want: false},
		{name: "codex-home auth.json", rel: "codex-home/auth.json", want: false},
		{name: "codex-home-retry auth.json", rel: "codex-home-retry-1/auth.json", want: false},
		{name: "nested .codex auth.json", rel: ".codex/auth.json", want: false},

		// Included: current-visit files and non-visit_N files starting with visit_.
		{name: "response.md", rel: "response.md", want: true},
		{name: "events.json", rel: "events.json", want: true},
		{name: "visit_notes.md", rel: "visit_notes.md", want: true},
		{name: "visit_ without digits", rel: "visit_", want: true},
		{name: "visit_1a non-numeric suffix", rel: "visit_1a", want: true},
		{name: "visit_1.txt non-numeric suffix", rel: "visit_1.txt", want: true},

		// Included: current-visit retry attempt directories and their artifacts.
		{name: "attempt_1 dir", rel: "attempt_1", want: true},
		{name: "attempt_1 response.md", rel: "attempt_1/response.md", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := includeInStageArchive(tc.rel, nil)
			if got != tc.want {
				t.Fatalf("includeInStageArchive(%q) = %v, want %v", tc.rel, got, tc.want)
			}
		})
	}
}

func TestIncludeInRunArchive(t *testing.T) {
	tests := []struct {
		name string
		rel  string
		want bool
	}{
		// Excluded: run archives at root or nested depths.
		{name: "root run.tgz", rel: "run.tgz", want: false},
		{name: "root run.tgz.tmp", rel: "run.tgz.tmp", want: false},
		{name: "dot-slash run.tgz", rel: "./run.tgz", want: false},
		{name: "nested run.tgz", rel: "sub/run.tgz", want: false},

		// Excluded: stage archives at any depth.
		{name: "root stage.tgz", rel: "stage.tgz", want: false},
		{name: "stage stage.tgz", rel: "a/stage.tgz", want: false},
		{name: "stage stage.tgz.tmp", rel: "a/stage.tgz.tmp", want: false},
		{name: "prior visit stage.tgz", rel: "a/visit_1/stage.tgz", want: false},
		{name: "prior visit stage.tgz.tmp", rel: "a/visit_1/stage.tgz.tmp", want: false},
		{name: "attempt stage.tgz", rel: "a/attempt_1/stage.tgz", want: false},

		// Excluded: worktree and sensitive codex state.
		{name: "worktree dir", rel: "worktree", want: false},
		{name: "worktree file", rel: "worktree/README.md", want: false},
		{name: "dot-slash worktree file", rel: "./worktree/main.go", want: false},
		{name: "codex-home auth.json", rel: "codex-home/auth.json", want: false},
		{name: "stage codex-home auth.json", rel: "a/codex-home/auth.json", want: false},

		// Included: stage raw files including prior visits and attempts.
		{name: "stage response.md", rel: "a/response.md", want: true},
		{name: "prior visit response.md", rel: "a/visit_1/response.md", want: true},
		{name: "attempt response.md", rel: "a/attempt_1/response.md", want: true},
		{name: "final.json", rel: "final.json", want: true},
		{name: "checkpoint.json", rel: "checkpoint.json", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := includeInRunArchive(tc.rel, nil)
			if got != tc.want {
				t.Fatalf("includeInRunArchive(%q) = %v, want %v", tc.rel, got, tc.want)
			}
		})
	}
}

// deterministicPayload returns a fixed-size pseudo-random byte slice seeded by
// visit so gzip cannot trivially compress away repeated content across visits.
func deterministicPayload(visit int, size int) []byte {
	out := make([]byte, size)
	state := uint64(visit)*6364136223846793005 + 1442695040888963407
	for i := range out {
		state = state*6364136223846793005 + 1442695040888963407
		out[i] = byte(state >> 56)
	}
	return out
}

func readTarGzFile(t *testing.T, tarPath string, target string) (string, bool) {
	t.Helper()
	f, err := os.Open(tarPath)
	if err != nil {
		t.Fatalf("open tar %s: %v", tarPath, err)
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader %s: %v", tarPath, err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return "", false
		}
		if err != nil {
			t.Fatalf("tar read %s: %v", tarPath, err)
		}
		if h.Name == target {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatalf("tar read entry %s in %s: %v", target, tarPath, err)
			}
			return string(b), true
		}
	}
}

func assertCleanStageArchiveEntries(t *testing.T, tarPath string, entries []string) {
	t.Helper()
	for _, entry := range entries {
		norm := filepath.ToSlash(strings.TrimSpace(entry))
		if isPriorVisitPath(norm) || strings.Contains(norm, "/visit_") {
			t.Fatalf("%s unexpectedly contains prior visit entry %q (all entries: %v)", tarPath, entry, entries)
		}
		if strings.HasSuffix(norm, ".tgz") || strings.HasSuffix(norm, ".tgz.tmp") {
			t.Fatalf("%s unexpectedly contains nested archive entry %q (all entries: %v)", tarPath, entry, entries)
		}
	}
}

func TestWriteTarGz_MultiVisitNoExponentialGrowth(t *testing.T) {
	stageDir := t.TempDir()
	const visits = 6
	const payloadBytes = 8192

	sizes := make([]int64, 0, visits)
	for v := 1; v <= visits; v++ {
		if v > 1 {
			archivePriorVisitDir(stageDir)
		}
		if err := os.WriteFile(filepath.Join(stageDir, "response.md"), []byte(fmt.Sprintf("visit %d response", v)), 0o644); err != nil {
			t.Fatalf("write response.md visit %d: %v", v, err)
		}
		if err := os.WriteFile(filepath.Join(stageDir, "payload.bin"), deterministicPayload(v, payloadBytes), 0o644); err != nil {
			t.Fatalf("write payload.bin visit %d: %v", v, err)
		}
		// Include an attempt_1 retry dir on the final visit to confirm current-visit retries stay archived.
		if v == visits {
			attemptDir := filepath.Join(stageDir, "attempt_1")
			if err := os.MkdirAll(attemptDir, 0o755); err != nil {
				t.Fatalf("mkdir attempt_1: %v", err)
			}
			if err := os.WriteFile(filepath.Join(attemptDir, "response.md"), []byte("retry attempt"), 0o644); err != nil {
				t.Fatalf("write attempt_1/response.md: %v", err)
			}
		}

		stageTar := filepath.Join(stageDir, "stage.tgz")
		if err := writeTarGz(stageTar, stageDir, includeInStageArchive); err != nil {
			t.Fatalf("writeTarGz visit %d: %v", v, err)
		}
		info, err := os.Stat(stageTar)
		if err != nil {
			t.Fatalf("stat stage.tgz visit %d: %v", v, err)
		}
		sizes = append(sizes, info.Size())
	}

	// Verify every archived visit_k/stage.tgz and the final stage.tgz.
	for v := 1; v <= visits; v++ {
		var tarPath string
		if v < visits {
			tarPath = filepath.Join(stageDir, fmt.Sprintf("visit_%d", v), "stage.tgz")
		} else {
			tarPath = filepath.Join(stageDir, "stage.tgz")
		}

		entries := listTarGzEntries(t, tarPath)
		assertCleanStageArchiveEntries(t, tarPath, entries)

		gotResp, ok := readTarGzFile(t, tarPath, "response.md")
		if !ok {
			t.Fatalf("%s missing response.md (entries: %v)", tarPath, entries)
		}
		wantResp := fmt.Sprintf("visit %d response", v)
		if gotResp != wantResp {
			t.Fatalf("%s response.md = %q, want %q", tarPath, gotResp, wantResp)
		}

		if v == visits {
			gotRetry, ok := readTarGzFile(t, tarPath, "attempt_1/response.md")
			if !ok || gotRetry != "retry attempt" {
				t.Fatalf("%s missing current-visit attempt_1/response.md: ok=%v got=%q", tarPath, ok, gotRetry)
			}
		}
	}

	// Archive size must stay flat/bounded across visits (O(1) per visit, not O(2^N) or O(N^2)).
	minSize, maxSize := sizes[0], sizes[0]
	for _, s := range sizes[1:] {
		if s < minSize {
			minSize = s
		}
		if s > maxSize {
			maxSize = s
		}
	}
	if maxSize > minSize*2 {
		t.Fatalf("stage.tgz grew disproportionately across %d visits: sizes=%v (min=%d max=%d)", visits, sizes, minSize, maxSize)
	}
}

type failNTimesHandler struct {
	reasons   []string
	callCount int
}

func (h *failNTimesHandler) Execute(_ context.Context, _ *Execution, _ *model.Node) (runtime.Outcome, error) {
	h.callCount++
	if h.callCount <= len(h.reasons) {
		return runtime.Outcome{
			Status:        runtime.StatusFail,
			FailureReason: h.reasons[h.callCount-1],
		}, nil
	}
	return runtime.Outcome{Status: runtime.StatusSuccess}, nil
}

func TestRun_MultiVisitStageAndRunArchivesWithCXDB(t *testing.T) {
	repo := t.TempDir()
	runCmd(t, repo, "git", "init")
	runCmd(t, repo, "git", "config", "user.name", "tester")
	runCmd(t, repo, "git", "config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repo, "git", "add", "-A")
	runCmd(t, repo, "git", "commit", "-m", "init")

	g, _, err := Prepare([]byte(`
digraph G {
  start  [shape=Mdiamond]
  work   [shape=diamond, type="visit_tracking"]
  verify [shape=diamond, type="fail_n_times"]
  exit   [shape=Msquare]
  start -> work -> verify
  verify -> exit [condition="outcome=success"]
  verify -> work
}
`))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	const totalVisits = 4
	workHandler := &visitTrackingHandler{}
	verifyHandler := &failNTimesHandler{
		reasons: []string{"lint failed", "unit tests failed", "integration tests failed"},
	}

	logsRoot := t.TempDir()
	srv := newCXDBTestServer(t)
	eng := newTestEngineWithCXDB(t, srv)

	opts := RunOptions{RepoPath: repo, RunID: eng.Options.RunID, LogsRoot: logsRoot}
	if err := opts.applyDefaults(); err != nil {
		t.Fatalf("applyDefaults: %v", err)
	}
	eng.Graph = g
	eng.Options = opts
	eng.DotSource = []byte("")
	eng.LogsRoot = opts.LogsRoot
	eng.WorktreeDir = opts.WorktreeDir
	eng.Context = runtime.NewContext()
	eng.Registry = NewDefaultRegistry()
	eng.Interviewer = &AutoApproveInterviewer{}
	eng.AgentBackend = &SimulatedAgentBackend{}
	eng.RunBranch = "attractor/run/" + opts.RunID
	eng.Registry.Register("visit_tracking", workHandler)
	eng.Registry.Register("fail_n_times", verifyHandler)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := eng.run(ctx); err != nil {
		t.Fatalf("eng.run: %v", err)
	}

	if workHandler.callCount != totalVisits {
		t.Fatalf("work handler calls = %d, want %d", workHandler.callCount, totalVisits)
	}

	workDir := filepath.Join(logsRoot, "work")
	for v := 1; v <= totalVisits; v++ {
		var tarPath string
		if v < totalVisits {
			tarPath = filepath.Join(workDir, fmt.Sprintf("visit_%d", v), "stage.tgz")
		} else {
			tarPath = filepath.Join(workDir, "stage.tgz")
		}
		if _, err := os.Stat(tarPath); err != nil {
			t.Fatalf("expected %s to exist: %v", tarPath, err)
		}

		entries := listTarGzEntries(t, tarPath)
		assertCleanStageArchiveEntries(t, tarPath, entries)

		gotResp, ok := readTarGzFile(t, tarPath, "response.md")
		if !ok {
			t.Fatalf("%s missing response.md (entries: %v)", tarPath, entries)
		}
		wantResp := fmt.Sprintf("response from visit %d", v)
		if gotResp != wantResp {
			t.Fatalf("%s response.md = %q, want %q", tarPath, gotResp, wantResp)
		}
	}

	runTar := filepath.Join(logsRoot, "run.tgz")
	if _, err := os.Stat(runTar); err != nil {
		t.Fatalf("expected run.tgz to exist: %v", err)
	}
	runEntries := listTarGzEntries(t, runTar)
	runEntrySet := make(map[string]bool, len(runEntries))
	for _, entry := range runEntries {
		norm := filepath.ToSlash(strings.TrimSpace(entry))
		runEntrySet[norm] = true
		if isStageArchiveFile(norm) || isRunArchiveFile(norm) {
			t.Fatalf("run.tgz unexpectedly contains nested archive entry %q", entry)
		}
	}

	// Verify run.tgz contains the raw response.md files from every visit.
	for v := 1; v < totalVisits; v++ {
		want := fmt.Sprintf("work/visit_%d/response.md", v)
		if !runEntrySet[want] {
			t.Fatalf("run.tgz missing %q (entries: %v)", want, runEntries)
		}
	}
	if !runEntrySet["work/response.md"] {
		t.Fatalf("run.tgz missing %q (entries: %v)", "work/response.md", runEntries)
	}
}
