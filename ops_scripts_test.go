package main

// Ops tests, part 3: scripts/check-test-ratio.sh and scripts/test-postgres.sh.
//
// The ratio script runs in throwaway git repositories. The chunk runner runs from a copy in a
// scratch directory, against a fake `go` and a fake test binary. No database is touched.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// -----------------------------------------------------------------------------
// scripts/check-test-ratio.sh
// -----------------------------------------------------------------------------

// opsGitEnv is a git environment that ignores the developer's own git configuration
// (signing, hooks, templates) and any GIT_* variable a parent process left behind.
func opsGitEnv(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	return append(opsEnvWithout("GIT_"),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	)
}

func opsGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// opsWriteLines writes a file of n lines (wc -l counts n), creating its directories.
func opsWriteLines(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x\n", n)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// opsCommittedRepo makes a git repository holding the given files (path -> line count), all
// committed, and returns it with the environment to run git and the script in.
func opsCommittedRepo(t *testing.T, files map[string]int) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	env := opsGitEnv(t)
	opsGit(t, dir, env, "init", "-q")
	var names []string
	for name, lines := range files {
		opsWriteLines(t, filepath.Join(dir, name), lines)
		names = append(names, name)
	}
	opsGit(t, dir, env, append([]string{"add", "--"}, names...)...)
	opsGit(t, dir, env, "commit", "-q", "-m", "init")
	return dir, env
}

// opsRatio runs scripts/check-test-ratio.sh from dir, as CI runs it from the repository root.
func opsRatio(t *testing.T, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	script, err := filepath.Abs("scripts/check-test-ratio.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Dir = dir
	cmd.Env = env
	return opsRun(cmd)
}

// On a developer machine `find .` also finds the agent worktrees under .claude/worktrees and
// whatever sits in node_modules. The ratio is that of the files the repository tracks.
func TestCheckTestRatio_IgnoresUntrackedWorktrees(t *testing.T) {
	opsRequireTools(t, "bash", "git", "bc")
	dir, env := opsCommittedRepo(t, map[string]int{"a.go": 10, "a_test.go": 20})
	opsWriteLines(t, filepath.Join(dir, ".claude", "worktrees", "x", "big.go"), 1000)

	out, code := opsRatio(t, dir, env, "--ci")
	if code != 0 {
		t.Errorf("exit %d, want 0 (ratio 2.00x):\n%s", code, out)
	}
	// The output format is unchanged, byte for byte.
	for _, want := range []string{
		"  Production lines (*.go):      10\n",
		"  Test lines (*_test.go):       20\n",
		"  Ratio:                        2.00x\n",
		"  Required:                     >= 1.3x\n",
		"PASS — ratio meets requirement\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// Negative guard: reading the tracked files must not make the check pass by accident.
func TestCheckTestRatio_StillFailsBelowThreshold(t *testing.T) {
	opsRequireTools(t, "bash", "git", "bc")
	dir, env := opsCommittedRepo(t, map[string]int{"a.go": 100, "a_test.go": 10})

	out, code := opsRatio(t, dir, env, "--ci")
	if code != 1 {
		t.Errorf("--ci exit %d, want 1:\n%s", code, out)
	}
	for _, want := range []string{"  Ratio:                        .10x\n", "FAIL — ratio below 1.3x\n", "  Need ~120 more test lines to meet threshold\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("--ci output lacks %q:\n%s", want, out)
		}
	}

	out, code = opsRatio(t, dir, env)
	if code != 0 {
		t.Errorf("without --ci exit %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "FAIL — ratio below 1.3x") {
		t.Errorf("without --ci the failure is still printed:\n%s", out)
	}
}

// Tracked files count wherever they sit; untracked ones never do; vendor/ stays excluded.
func TestCheckTestRatio_CountsTrackedFilesInSubdirectories(t *testing.T) {
	opsRequireTools(t, "bash", "git", "bc")
	dir, env := opsCommittedRepo(t, map[string]int{
		"a.go":               10,
		"cmd/b.go":           5,
		"a_test.go":          20,
		"cmd/b_test.go":      7,
		"vendor/v/vv.go":     100,
		"vendor/v/v_test.go": 100,
	})
	opsWriteLines(t, filepath.Join(dir, "stray.go"), 100)
	opsWriteLines(t, filepath.Join(dir, "stray_test.go"), 100)

	out, code := opsRatio(t, dir, env, "--ci")
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	for _, want := range []string{"Production lines (*.go):      15\n", "Test lines (*_test.go):       27\n", "Ratio:                        1.80x\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// With no production code there is nothing to divide by: the script says so and exits 0,
// even in CI mode.
func TestCheckTestRatio_NoProductionCodeExitsZero(t *testing.T) {
	opsRequireTools(t, "bash", "git", "bc")
	dir, env := opsCommittedRepo(t, map[string]int{"a_test.go": 20})

	out, code := opsRatio(t, dir, env, "--ci")
	if code != 0 || !strings.Contains(out, "No production code found.") {
		t.Errorf("exit %d, want 0 with \"No production code found.\":\n%s", code, out)
	}
}

// Outside a git work tree there is no tracked list, so the script walks the tree, and skips
// .claude and node_modules while it does.
func TestCheckTestRatio_FallsBackToFindOutsideGit(t *testing.T) {
	opsRequireTools(t, "bash", "bc")
	dir := t.TempDir()
	opsWriteLines(t, filepath.Join(dir, "a.go"), 10)
	opsWriteLines(t, filepath.Join(dir, "a_test.go"), 20)
	opsWriteLines(t, filepath.Join(dir, ".claude", "worktrees", "x", "big.go"), 1000)
	opsWriteLines(t, filepath.Join(dir, "node_modules", "pkg", "big.go"), 1000)
	opsWriteLines(t, filepath.Join(dir, "marketing", "node_modules", "pkg", "big.go"), 1000)
	opsWriteLines(t, filepath.Join(dir, "vendor", "v", "big.go"), 1000)
	opsWriteLines(t, filepath.Join(dir, "sub", "c.go"), 5)

	// A GIT_DIR that is not a repository makes git say "not a git repository" wherever dir is.
	env := append(opsEnvWithout("GIT_"), "GIT_DIR="+filepath.Join(dir, "no-such-git-dir"))
	out, code := opsRatio(t, dir, env, "--ci")
	if code != 0 {
		t.Errorf("exit %d, want 0:\n%s", code, out)
	}
	for _, want := range []string{"Production lines (*.go):      15\n", "Test lines (*_test.go):       20\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// -----------------------------------------------------------------------------
// scripts/test-postgres.sh
// -----------------------------------------------------------------------------

// The script decided success from '--- FAIL' and '^panic' lines alone and threw each chunk's
// exit status away. It now records the status and counts the chunks that did not end in 0.
func TestTestPostgresScript_ChecksChunkExitCodes(t *testing.T) {
	src := opsRepoFile(t, "scripts/test-postgres.sh")
	if !strings.Contains(src, ".rc") {
		t.Error("run_chunk does not write each chunk's exit status to <chunk>.rc")
	}
	if !strings.Contains(src, "bad chunks:") {
		t.Error("the summary does not report bad chunks")
	}
	lines := strings.Split(strings.TrimSpace(src), "\n")
	final := lines[len(lines)-1]
	for _, want := range []string{`"$FAILS"`, `"$PANICS"`, `"$BAD"`} {
		if !strings.Contains(final, want) {
			t.Errorf("final condition %q lacks %s", final, want)
		}
	}
}

// opsFakeGo plays `go test -c -o <path> .`: it installs the fake test binary at <path>.
const opsFakeGo = `#!/bin/bash
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then cp "$FAKE_SUITE_SRC" "$2"; chmod +x "$2"; fi
  shift
done
`

// opsFakeSuite is a test binary that lists three tests and, when asked to run them, does
// what chunkBody says.
func opsFakeSuite(chunkBody string) string {
	return `#!/bin/bash
case " $* " in
  *" -test.list "*) printf 'TestOne\nTestTwo\nTestThree\n'; exit 0 ;;
esac
` + chunkBody + "\n"
}

// opsRunChunkRunner runs a copy of scripts/test-postgres.sh from a scratch directory that
// holds nothing else, with a fake go and the fake test binary first on PATH.
func opsRunChunkRunner(t *testing.T, chunkBody string) (string, int) {
	t.Helper()
	opsRequireTools(t, "bash", "xargs", "split", "paste")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "test-postgres.sh")
	if err := os.WriteFile(script, []byte(opsRepoFile(t, "scripts/test-postgres.sh")), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	suite := filepath.Join(bin, "suite-src")
	if err := os.WriteFile(suite, []byte(opsFakeSuite(chunkBody)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(opsFakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, filepath.Join(root, "out"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_SUITE_SRC="+suite,
	)
	return opsRun(cmd)
}

// A chunk that dies without printing a '--- FAIL' or 'panic' line (killed, a build tag error,
// a changed timeout message) used to read as success. Any chunk that does not end in status 0
// fails the run.
func TestTestPostgresScript_ChunkOutcomes(t *testing.T) {
	cases := []struct {
		name, body string
		wantPass   bool
	}{
		{"every test passes", `echo PASS; exit 0`, true},
		{"a test fails", `echo '--- FAIL: TestTwo (0.01s)'; echo FAIL; exit 1`, false},
		{"a test panics", `echo 'panic: boom'; exit 2`, false},
		{"a FAIL line is enough even when the status is 0", `echo '--- FAIL: TestTwo (0.01s)'; exit 0`, false},
		{"the chunk is killed and prints nothing", `exit 137`, false},
		{"the chunk's shell dies before it can record a status", `kill -9 $PPID`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, code := opsRunChunkRunner(t, c.body)
			if c.wantPass && code != 0 {
				t.Errorf("exit %d, want 0:\n%s", code, out)
			}
			if !c.wantPass && code == 0 {
				t.Errorf("exit 0, want a failure:\n%s", out)
			}
			if !strings.Contains(out, "tests: 3 ") {
				t.Errorf("summary does not list the three tests:\n%s", out)
			}
		})
	}
}

func TestTestPostgresScript_SummaryCountsBadChunks(t *testing.T) {
	out, code := opsRunChunkRunner(t, `echo PASS; exit 0`)
	if code != 0 || !strings.Contains(out, "bad chunks: 0") {
		t.Errorf("clean run: exit %d, want 0 with \"bad chunks: 0\":\n%s", code, out)
	}
	out, _ = opsRunChunkRunner(t, `exit 137`)
	if !strings.Contains(out, "failing: 0") || !strings.Contains(out, "panicked chunks: 0") || !strings.Contains(out, "bad chunks: 1") {
		t.Errorf("a silent death is neither a failing test nor a panic, but it is a bad chunk:\n%s", out)
	}
}

// Negative: the script used to `rm -rf` whatever folder it was given. It now makes a fresh
// child folder inside it and writes only there, so files already in the folder survive.
func TestTestPostgresScript_NeverDeletesTheCallersFolder(t *testing.T) {
	opsRequireTools(t, "bash", "xargs", "split", "paste")
	src := opsRepoFile(t, "scripts/test-postgres.sh")
	if strings.Contains(src, `rm -rf "$OUT"`) {
		t.Error("the script still removes a caller-supplied folder")
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "test-postgres.sh")
	if err := os.WriteFile(script, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	suite := filepath.Join(bin, "suite-src")
	if err := os.WriteFile(suite, []byte(opsFakeSuite(`echo PASS; exit 0`)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(opsFakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	callers := t.TempDir()
	keep := filepath.Join(callers, "precious.txt")
	if err := os.WriteFile(keep, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script, callers)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "FAKE_SUITE_SRC="+suite)
	out, code := opsRun(cmd)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "keep me" {
		t.Fatalf("a file already in the caller's folder was removed or changed: %v", err)
	}
	logs, _ := filepath.Glob(filepath.Join(callers, "*", "all.log"))
	if len(logs) != 1 {
		t.Errorf("want the logs in one fresh child folder of %s, found %v:\n%s", callers, logs, out)
	}
	if _, err := os.Stat(filepath.Join(callers, "all.log")); err == nil {
		t.Error("the logs were written straight into the caller's folder, not a child")
	}

	// A relative folder is the caller's, resolved from where the caller stands, not from
	// the repository the script changes into.
	work := t.TempDir()
	cmd = exec.Command("bash", script, "rel-out")
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "FAKE_SUITE_SRC="+suite)
	out, code = opsRun(cmd)
	if code != 0 {
		t.Fatalf("relative folder: exit %d:\n%s", code, out)
	}
	if logs, _ := filepath.Glob(filepath.Join(work, "rel-out", "*", "all.log")); len(logs) != 1 {
		t.Errorf("relative folder: want the logs under %s/rel-out, found %v:\n%s", work, logs, out)
	}
}
