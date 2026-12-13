package main

// Ops tests, part 1: the uptime monitor (.github/workflows/uptime.yml and the probe
// scripts/uptime-check.sh), plus the small helpers the other ops tests share
// (ops_ci_workflow_test.go, ops_scripts_test.go).
//
// They read repository files and run shell scripts with a stub curl first on PATH, so
// they need no database and make no network call.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// -----------------------------------------------------------------------------
// Shared helpers
// -----------------------------------------------------------------------------

// opsRequireTools skips the test when a tool the script under test needs is missing.
func opsRequireTools(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			t.Skipf("%s is not installed", n)
		}
	}
}

// opsRepoFile returns one file of the repository. Tests run in the repository root.
func opsRepoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(rel)
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// opsRun runs cmd and returns its combined output and exit status (-1 if it never started).
func opsRun(cmd *exec.Cmd) (string, int) {
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode()
	}
	return string(out) + err.Error(), -1
}

// opsEnvWithout is the test process's environment minus every variable with the prefix.
func opsEnvWithout(prefix string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, prefix) {
			env = append(env, kv)
		}
	}
	return env
}

// opsJob returns one job of a workflow file: from its "  name:" line to the next job (a key
// at two spaces of indent) or the end of the file.
func opsJob(t *testing.T, workflow, name string) string {
	t.Helper()
	lines := strings.Split(workflow, "\n")
	start := -1
	for i, l := range lines {
		if l == "  "+name+":" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("job %q not found in the workflow", name)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		l := lines[i]
		if l != "" && !strings.HasPrefix(l, "   ") && !strings.HasPrefix(l, "  #") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

// opsTopLevel returns the indented lines under a top-level key of a workflow file ("" if the
// key is absent), up to the first blank or unindented line.
func opsTopLevel(workflow, key string) string {
	lines := strings.Split(workflow, "\n")
	for i, l := range lines {
		if l != key+":" {
			continue
		}
		var body []string
		for _, next := range lines[i+1:] {
			if !strings.HasPrefix(next, " ") {
				break
			}
			body = append(body, next)
		}
		return strings.Join(body, "\n")
	}
	return ""
}

// opsSteps splits a job into its steps (list items at six spaces of indent).
func opsSteps(job string) []string {
	parts := strings.Split(job, "\n      - ")
	var steps []string
	for _, p := range parts[1:] {
		steps = append(steps, "      - "+p)
	}
	return steps
}

// opsStepNamed returns the step whose name: line contains fragment (case-insensitive).
func opsStepNamed(t *testing.T, steps []string, fragment string) string {
	t.Helper()
	for _, s := range steps {
		for _, l := range strings.Split(s, "\n") {
			l = strings.TrimPrefix(strings.TrimSpace(l), "- ")
			if strings.HasPrefix(l, "name:") && strings.Contains(strings.ToLower(l), strings.ToLower(fragment)) {
				return s
			}
		}
	}
	t.Fatalf("no step named like %q", fragment)
	return ""
}

// opsStepField returns what a step key holds: the rest of its line, or, for a mapping or a
// block scalar (run: |), the lines indented under it.
func opsStepField(step, key string) string {
	lines := strings.Split(step, "\n")
	for i, l := range lines {
		t := strings.TrimPrefix(strings.TrimSpace(l), "- ")
		if !strings.HasPrefix(t, key+":") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(t, key+":"))
		if value != "" && !strings.HasPrefix(value, "|") && !strings.HasPrefix(value, ">") {
			return value
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		var body []string
		for _, next := range lines[i+1:] {
			if next != "" && len(next)-len(strings.TrimLeft(next, " ")) <= indent {
				break
			}
			body = append(body, next)
		}
		return strings.Join(body, "\n")
	}
	return ""
}

// -----------------------------------------------------------------------------
// scripts/uptime-check.sh
// -----------------------------------------------------------------------------

// opsStubCurl stands in for curl. STUB_CODE is printed as the -w http_code, STUB_HEADERS is
// written to the -D file and STUB_BODY to the -o file, and STUB_EXIT is its exit status.
// With STUB_LOG set it appends every argument, one per line, so a test can see what the
// script asked curl for.
const opsStubCurl = `#!/bin/bash
if [ -n "${STUB_LOG:-}" ]; then printf '%s\n' "$@" >> "$STUB_LOG"; fi
hdr=""; out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -D) hdr="${2:-}"; shift ;;
    -o) out="${2:-}"; shift ;;
  esac
  shift
done
if [ -n "$hdr" ]; then printf '%s' "${STUB_HEADERS:-}" > "$hdr"; fi
if [ -n "$out" ]; then printf '%s' "${STUB_BODY:-}" > "$out"; fi
printf '%s' "${STUB_CODE:-000}"
exit "${STUB_EXIT:-0}"
`

const opsHealthURL = "https://example.invalid/health"

// opsProbe describes what the stub curl answers and how the script is called.
type opsProbe struct {
	code         string // printed by curl -w %{http_code}
	headers      string // written to the -D file
	body         string // written to the -o file
	exit         int    // curl's exit status
	token        string // UPTIME_BYPASS_TOKEN ("" = unset)
	githubOutput string // GITHUB_OUTPUT path ("" = unset)
	argLog       string // file the stub appends its arguments to ("" = none)
}

// opsRunUptimeCheck runs scripts/uptime-check.sh with the stub curl first on PATH.
func opsRunUptimeCheck(t *testing.T, p opsProbe, args ...string) (string, int) {
	t.Helper()
	opsRequireTools(t, "bash")
	stubDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stubDir, "curl"), []byte(opsStubCurl), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{"scripts/uptime-check.sh"}, args...)...)
	cmd.Env = append(os.Environ(),
		"PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_CODE="+p.code,
		"STUB_HEADERS="+p.headers,
		"STUB_BODY="+p.body,
		"STUB_EXIT="+strconv.Itoa(p.exit),
		"STUB_LOG="+p.argLog,
		"UPTIME_BYPASS_TOKEN="+p.token,
		"GITHUB_OUTPUT="+p.githubOutput,
	)
	return opsRun(cmd)
}

// opsWantProbe runs the probe and fails unless the script exits 0 and prints want and none of
// the statuses in unwanted.
func opsWantProbe(t *testing.T, p opsProbe, want string, unwanted ...string) {
	t.Helper()
	out, code := opsRunUptimeCheck(t, p, opsHealthURL)
	if code != 0 {
		t.Fatalf("uptime-check.sh exited %d, want 0 (the workflow decides, the script does not fail):\n%s", code, out)
	}
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	for _, u := range unwanted {
		if strings.Contains(out, u) {
			t.Errorf("output has %q, which it must not:\n%s", u, out)
		}
	}
}

// Cloudflare serves a 403 challenge to GitHub's runners. That says nothing about the app, so
// it is "blocked" (health unknown), never "down".
func TestUptimeCheck_Cloudflare403IsBlockedNotDown(t *testing.T) {
	opsWantProbe(t, opsProbe{
		code:    "403",
		headers: "HTTP/2 403\r\ncf-mitigated: challenge\r\nserver: cloudflare\r\n\r\n",
	}, "status=blocked", "status=down", "status=up")
}

func TestUptimeCheck_200IsUp(t *testing.T) {
	opsWantProbe(t, opsProbe{code: "200", headers: "HTTP/2 200\r\n\r\n"},
		"status=up", "status=down", "status=blocked")
}

func TestUptimeCheck_503IsDown(t *testing.T) {
	opsWantProbe(t, opsProbe{code: "503", headers: "HTTP/2 503\r\n\r\n"},
		"status=down", "status=up", "status=blocked")
}

// curl exits 28 on a timeout and prints 000: no answer at all is an outage.
func TestUptimeCheck_TimeoutIsDown(t *testing.T) {
	opsWantProbe(t, opsProbe{code: "000", exit: 28}, "status=down", "status=up", "status=blocked")
}

// Negative: a 403 the origin itself sends (no Cloudflare header) is a real outage signal.
func TestUptimeCheck_Plain403WithoutCloudflareIsDown(t *testing.T) {
	opsWantProbe(t, opsProbe{code: "403", headers: "HTTP/2 403\r\nserver: nginx\r\n\r\n"},
		"status=down", "status=blocked", "status=up")
}

// A Cloudflare challenge page is known by its body too, even when a proxy in between drops
// the cf-mitigated and server headers: "Attention Required! | Cloudflare", "Just a moment...",
// and the challenge-platform script. A 403 whose body is not a challenge page stays down.
func TestUptimeCheck_ChallengePageBodyIsBlocked(t *testing.T) {
	cases := []struct{ name, code, body, want string }{
		{"attention required", "403", "<!DOCTYPE html><title>Attention Required! | Cloudflare</title>", "blocked"},
		{"just a moment", "403", "<html><head><title>Just a moment...</title><script src=\"/cdn-cgi/challenge-platform/h/b/orchestrate\"></script>", "blocked"},
		{"managed challenge on 503", "503", "<title>Just a moment...</title><script src=\"/cdn-cgi/challenge-platform/x\"></script>", "blocked"},
		{"plain 403 from the origin", "403", "Forbidden", "down"},
		{"real 503 from the origin", "503", "service unavailable", "down"},
		{"chl opt marker", "403", "<script>window._cf_chl_opt={cvId:'3'}</script>", "blocked"},
		// Negative: Cloudflare injects its bot-detection script into ordinary pages too, so the
		// challenge-platform path alone is not a challenge. A real outage page carrying it is down.
		{"503 outage page with the generic cf script", "503", "<h1>Service Unavailable</h1><script src=\"/cdn-cgi/challenge-platform/scripts/jsd/main.js\"></script>", "down"},
		{"403 with only the generic cf script", "403", "<h1>Forbidden</h1><script src=\"/cdn-cgi/challenge-platform/scripts/jsd/main.js\"></script>", "down"},
		{"200 never becomes blocked", "200", "<title>Attention Required! | Cloudflare</title>", "up"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, code := opsRunUptimeCheck(t, opsProbe{code: c.code, headers: "HTTP/2 " + c.code + "\r\n\r\n", body: c.body}, opsHealthURL)
			if code != 0 {
				t.Fatalf("exit %d, want 0:\n%s", code, out)
			}
			if !strings.Contains(out, "status="+c.want) {
				t.Errorf("want status=%s:\n%s", c.want, out)
			}
		})
	}
}

func TestUptimeCheck_Classification(t *testing.T) {
	cases := []struct {
		name, code, headers, want string
		exit                      int
	}{
		{"403 challenge", "403", "HTTP/2 403\r\ncf-mitigated: challenge\r\n\r\n", "blocked", 0},
		{"403 server header, capitalised as HTTP/1.1 sends it", "403", "HTTP/1.1 403 Forbidden\r\nServer: cloudflare\r\n\r\n", "blocked", 0},
		{"403 server header, older cloudflare-nginx", "403", "HTTP/1.1 403 Forbidden\r\nServer: cloudflare-nginx\r\n\r\n", "blocked", 0},
		{"429 server header", "429", "HTTP/2 429\r\nserver: cloudflare\r\n\r\n", "blocked", 0},
		{"429 challenge", "429", "HTTP/2 429\r\ncf-mitigated: challenge\r\n\r\n", "blocked", 0},
		{"429 from the origin", "429", "HTTP/2 429\r\nserver: nginx\r\n\r\n", "down", 0},
		{"403 with no headers at all", "403", "", "down", 0},
		{"200 behind cloudflare stays up", "200", "HTTP/2 200\r\nserver: cloudflare\r\n\r\n", "up", 0},
		{"cloudflare 521 origin error", "521", "HTTP/2 521\r\nserver: cloudflare\r\n\r\n", "down", 0},
		{"cloudflare 522 timeout", "522", "HTTP/2 522\r\nserver: cloudflare\r\n\r\n", "down", 0},
		{"cloudflare 502", "502", "HTTP/2 502\r\nserver: cloudflare\r\n\r\n", "down", 0},
		{"404 behind cloudflare is not a block", "404", "HTTP/2 404\r\nserver: cloudflare\r\n\r\n", "down", 0},
		{"redirect is not healthy", "301", "HTTP/2 301\r\nlocation: https://example.invalid/\r\n\r\n", "down", 0},
		{"connection refused", "000", "", "down", 7},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, code := opsRunUptimeCheck(t, opsProbe{code: c.code, headers: c.headers, exit: c.exit}, opsHealthURL)
			if code != 0 {
				t.Fatalf("exit %d, want 0:\n%s", code, out)
			}
			if !strings.Contains(out, "status="+c.want) {
				t.Errorf("want status=%s:\n%s", c.want, out)
			}
			if !strings.Contains(out, "http_code="+c.code) {
				t.Errorf("want http_code=%s:\n%s", c.code, out)
			}
			for _, other := range []string{"up", "down", "blocked"} {
				if other != c.want && strings.Contains(out, "status="+other) {
					t.Errorf("output also says status=%s:\n%s", other, out)
				}
			}
		})
	}
}

// The step outputs the workflow reads come from $GITHUB_OUTPUT, which is appended to.
func TestUptimeCheck_AppendsToGithubOutput(t *testing.T) {
	file := filepath.Join(t.TempDir(), "github_output")
	if err := os.WriteFile(file, []byte("earlier=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := opsRunUptimeCheck(t, opsProbe{code: "503", githubOutput: file}, opsHealthURL); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if want := "earlier=1\nstatus=down\nhttp_code=503\n"; string(got) != want {
		t.Errorf("GITHUB_OUTPUT = %q, want %q", got, want)
	}
}

// The bypass token reaches curl as X-Uptime-Token when it is set, is absent when it is not,
// and is never printed.
func TestUptimeCheck_BypassTokenIsSentOnlyWhenSet(t *testing.T) {
	logSet := filepath.Join(t.TempDir(), "args")
	out, code := opsRunUptimeCheck(t, opsProbe{code: "200", token: "s3cret-token", argLog: logSet}, opsHealthURL)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	args, _ := os.ReadFile(logSet)
	if !strings.Contains(string(args), "X-Uptime-Token: s3cret-token") {
		t.Errorf("curl was not given the token header; arguments:\n%s", args)
	}
	if strings.Contains(out, "s3cret-token") {
		t.Errorf("the script printed the token:\n%s", out)
	}

	logUnset := filepath.Join(t.TempDir(), "args")
	if out, code := opsRunUptimeCheck(t, opsProbe{code: "200", token: "", argLog: logUnset}, opsHealthURL); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	args, _ = os.ReadFile(logUnset)
	if strings.Contains(string(args), "X-Uptime-Token") {
		t.Errorf("curl got a token header although none is set; arguments:\n%s", args)
	}
}

// curl is told to give up after ten seconds, to dump headers and body to files, and to print
// the status code, for the URL it was given.
func TestUptimeCheck_CurlArguments(t *testing.T) {
	argLog := filepath.Join(t.TempDir(), "args")
	if out, code := opsRunUptimeCheck(t, opsProbe{code: "200", argLog: argLog}, opsHealthURL); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	raw, _ := os.ReadFile(argLog)
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	pair := func(flag, value string) {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && (value == "" || args[i+1] == value) {
				return
			}
		}
		t.Errorf("curl was not given %s %s; arguments: %q", flag, value, args)
	}
	pair("--max-time", "10")
	pair("-w", "%{http_code}")
	pair("-D", "")
	pair("-o", "")
	if args[len(args)-1] != opsHealthURL {
		t.Errorf("the URL is not curl's last argument: %q", args)
	}
}

// The stub curl encodes what the script assumes about curl; this runs the real curl against
// a local httptest server (loopback only) to check those assumptions: -D and -o files, the
// printed code, CRLF header lines, the token header and a refused connection.
func TestUptimeCheck_AgainstARealCurl(t *testing.T) {
	opsRequireTools(t, "bash", "curl")
	// The handler runs on the server's goroutine; guard the token it records.
	var mu sync.Mutex
	var gotToken string
	token := func() string { mu.Lock(); defer mu.Unlock(); return gotToken }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotToken = r.Header.Get("X-Uptime-Token")
		mu.Unlock()
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte(`{"status":"ok"}`))
		case "/challenge":
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
		case "/rate-limited":
			w.Header().Set("Server", "cloudflare")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/origin-403":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	run := func(url, token string) string {
		cmd := exec.Command("bash", "scripts/uptime-check.sh", url)
		cmd.Env = append(os.Environ(),
			"UPTIME_BYPASS_TOKEN="+token, "GITHUB_OUTPUT=",
			"http_proxy=", "HTTP_PROXY=", "https_proxy=", "HTTPS_PROXY=", "no_proxy=*", "NO_PROXY=*")
		out, code := opsRun(cmd)
		if code != 0 {
			t.Fatalf("%s: exit %d, want 0:\n%s", url, code, out)
		}
		return out
	}
	for _, c := range []struct{ path, status, code string }{
		{"/ok", "up", "200"},
		{"/challenge", "blocked", "403"},
		{"/rate-limited", "blocked", "429"},
		{"/origin-403", "down", "403"},
		{"/anything-else", "down", "503"},
	} {
		out := run(srv.URL+c.path, "")
		if !strings.Contains(out, "status="+c.status+"\n") || !strings.Contains(out, "http_code="+c.code+"\n") {
			t.Errorf("%s: want status=%s http_code=%s:\n%s", c.path, c.status, c.code, out)
		}
	}

	if out := run(srv.URL+"/ok", "tok-123"); token() != "tok-123" || strings.Contains(out, "tok-123") {
		t.Errorf("token reached the server as %q (want tok-123) or was printed:\n%s", token(), out)
	}
	run(srv.URL+"/ok", "")
	if got := token(); got != "" {
		t.Errorf("a token header %q was sent although none is set", got)
	}

	url := srv.URL + "/ok"
	srv.Close() // nothing listens any more: connection refused, curl prints 000
	if out := run(url, ""); !strings.Contains(out, "status=down\n") || !strings.Contains(out, "http_code=000\n") {
		t.Errorf("connection refused: want status=down http_code=000:\n%s", out)
	}
}

// A missing URL is a mistake in the caller, not an outage: it exits 2 and reports no status.
func TestUptimeCheck_NoURLIsAUsageError(t *testing.T) {
	out, code := opsRunUptimeCheck(t, opsProbe{code: "200"})
	if code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, out)
	}
	if strings.Contains(out, "status=") {
		t.Errorf("a usage error must not report a status:\n%s", out)
	}
}

// -----------------------------------------------------------------------------
// .github/workflows/uptime.yml
// -----------------------------------------------------------------------------

func opsUptimeJob(t *testing.T) (workflow string, steps []string) {
	t.Helper()
	workflow = opsRepoFile(t, ".github/workflows/uptime.yml")
	return workflow, opsSteps(opsJob(t, workflow, "health-check"))
}

// The Railway redeploy is off unless the repository variable UPTIME_AUTO_REDEPLOY is
// "true", needs both checks to say down, believes only a clean GraphQL answer, and says
// "Redeploy triggered" only after that check.
func TestUptimeWorkflow_RedeployIsGated(t *testing.T) {
	wf, steps := opsUptimeJob(t)
	if strings.Contains(wf, "http_code != '200'") {
		t.Error("the workflow still treats every non-200 as an outage (http_code != '200')")
	}
	step := opsStepNamed(t, steps, "redeploy")
	cond := opsStepField(step, "if")
	for _, want := range []string{
		"vars.UPTIME_AUTO_REDEPLOY == 'true'",
		"steps.health.outputs.status == 'down'",
		"steps.retry.outputs.status == 'down'",
	} {
		if !strings.Contains(cond, want) {
			t.Errorf("redeploy step if: %q lacks %q", cond, want)
		}
	}

	run := opsStepField(step, "run")
	for _, want := range []string{"curl -sf", "jq -e", ".errors", "redeploy failed", "exit 1"} {
		if !strings.Contains(run, want) {
			t.Errorf("redeploy script lacks %q", want)
		}
	}
	check, announce := strings.Index(run, "jq -e"), strings.Index(run, "Redeploy triggered")
	if check < 0 || announce < 0 || announce < check {
		t.Errorf("\"Redeploy triggered\" (at %d) must come after the jq -e check of the answer (at %d)", announce, check)
	}

	// The service and environment ids come through env, never spliced into the shell text.
	if strings.Contains(run, "${{") {
		t.Error("the redeploy script has an inline ${{ }} expression; pass it through env")
	}
	env := opsStepField(step, "env")
	for _, want := range []string{
		"RAILWAY_TOKEN: ${{ secrets.RAILWAY_TOKEN }}",
		"RAILWAY_SERVICE_ID: ${{ secrets.RAILWAY_SERVICE_ID }}",
		"RAILWAY_ENV_ID: ${{ secrets.RAILWAY_ENV_ID }}",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("redeploy env lacks %q", want)
		}
	}
}

// An outage opens one downtime issue when the app goes from up to down and writes nothing
// more while it stays down: no comments, so no issue can ever reach GitHub's cap of 2,500
// comments again (issue #136 did, and every run after it failed). It says only what the
// redeploy step really did, and the issue is closed when the app is back.
func TestUptimeWorkflow_IssueOnlyOnStateChange(t *testing.T) {
	wf, steps := opsUptimeJob(t)
	if strings.Contains(wf, "Auto-redeploy was attempted") {
		t.Error("the issue text still claims a redeploy unconditionally")
	}

	issue := opsStepNamed(t, steps, "issue on persistent downtime")
	cond := opsStepField(issue, "if")
	for _, want := range []string{"steps.health.outputs.status == 'down'", "steps.retry.outputs.status == 'down'"} {
		if !strings.Contains(cond, want) {
			t.Errorf("issue step if: %q lacks %q", cond, want)
		}
	}
	script := opsStepField(issue, "script")
	if !strings.Contains(script, "labels: 'downtime'") {
		t.Error("issue script does not look for open downtime issues")
	}
	if strings.Contains(script, "createComment") {
		t.Error("the downtime step comments; it must only open an issue on a state change")
	}
	if !strings.Contains(opsStepField(issue, "env"), "steps.redeploy.outcome") {
		t.Error("the issue step does not take the redeploy outcome, so it cannot say what the redeploy did")
	}
	if strings.Contains(script, "${{") {
		t.Error("the issue script has an inline ${{ }} expression; pass it through env")
	}

	recovery := opsStepNamed(t, steps, "close downtime issues")
	if cond := opsStepField(recovery, "if"); !strings.Contains(cond, "== 'up'") {
		t.Errorf("recovery step if: %q does not wait for status up", cond)
	}
	rs := opsStepField(recovery, "script")
	for _, want := range []string{"labels: 'downtime'", "state: 'closed'", "Recovered"} {
		if !strings.Contains(rs, want) {
			t.Errorf("recovery script lacks %q", want)
		}
	}
	closed, commented := strings.Index(rs, "state: 'closed'"), strings.Index(rs, "createComment")
	if closed < 0 || commented < 0 || commented < closed {
		t.Error("recovery must close the issue before it comments, so a failed comment cannot repeat on every run")
	}
}

// A Cloudflare block ends the job green with a warning: no redeploy, no issue.
func TestUptimeWorkflow_BlockedIsAWarningNotAnOutage(t *testing.T) {
	wf, steps := opsUptimeJob(t)
	if !strings.Contains(wf, "::warning::Cloudflare blocked the runner; health unknown") {
		t.Error("no warning for a blocked check")
	}
	warn := opsStepNamed(t, steps, "cloudflare block")
	if cond := opsStepField(warn, "if"); !strings.Contains(cond, "== 'blocked'") {
		t.Errorf("warning step if: %q", cond)
	}
	if strings.Contains(opsStepField(warn, "run"), "exit 1") {
		t.Error("a blocked check must not fail the job")
	}
	// Only two "down" answers reach the steps that act; "blocked" never does.
	for _, name := range []string{"redeploy", "issue on persistent downtime"} {
		cond := opsStepField(opsStepNamed(t, steps, name), "if")
		if strings.Contains(cond, "blocked") || strings.Count(cond, "== 'down'") != 2 {
			t.Errorf("%s step if: %q must require both checks to be down", name, cond)
		}
	}
	retry := opsStepNamed(t, steps, "retry")
	if cond := opsStepField(retry, "if"); !strings.Contains(cond, "steps.health.outputs.status == 'down'") {
		t.Errorf("retry step if: %q retries on something other than down", cond)
	}
}

// Both checks go through the script, with a checkout that keeps no credentials, and the token
// keeps the least it needs.
func TestUptimeWorkflow_UsesTheProbeWithLeastPrivilege(t *testing.T) {
	wf, steps := opsUptimeJob(t)
	for _, name := range []string{"check app health", "retry"} {
		run := opsStepField(opsStepNamed(t, steps, name), "run")
		if !strings.Contains(run, "scripts/uptime-check.sh") {
			t.Errorf("%s step does not call scripts/uptime-check.sh", name)
		}
	}
	if strings.Contains(wf, "-w \"%{http_code}\"") {
		t.Error("the workflow still carries its own curl probe")
	}

	checkouts := 0
	for _, s := range steps {
		if !strings.Contains(s, "uses: actions/checkout@v4") {
			continue
		}
		checkouts++
		if !strings.Contains(s, "persist-credentials: false") {
			t.Error("checkout keeps the token in the work tree (no persist-credentials: false)")
		}
	}
	if checkouts != 1 {
		t.Errorf("found %d checkout steps, want 1 (the scripts must be on disk)", checkouts)
	}

	perms := opsTopLevel(wf, "permissions")
	for _, want := range []string{"issues: write", "contents: read"} {
		if !strings.Contains(perms, want) {
			t.Errorf("permissions lack %q:\n%s", want, perms)
		}
	}
	if strings.Contains(perms, "contents: write") || strings.Contains(perms, "write-all") {
		t.Errorf("permissions are broader than needed:\n%s", perms)
	}
	if !strings.Contains(wf, "concurrency:") {
		t.Error("overlapping runs could each create a downtime issue; the workflow needs a concurrency group")
	}
}

// -----------------------------------------------------------------------------
// What the workflow's steps do: the scripts they carry, run against mocks
// -----------------------------------------------------------------------------

// opsDedent removes the indentation a block scalar has in the YAML file.
func opsDedent(block string) string {
	lines := strings.Split(block, "\n")
	indent := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if n := len(l) - len(strings.TrimLeft(l, " ")); indent < 0 || n < indent {
			indent = n
		}
	}
	if indent < 0 {
		return ""
	}
	for i, l := range lines {
		if len(l) >= indent {
			lines[i] = l[indent:]
		} else {
			lines[i] = strings.TrimLeft(l, " ")
		}
	}
	return strings.Join(lines, "\n")
}

// opsScriptHarness runs an actions/github-script body the way the action does (an async
// function of github, context and core) against an in-memory list of issues, as many times
// as asked, and prints every call the script made and the issues left. Its input is a JSON
// file: {"script": "...", "issues": [...], "times": N}. An issue with 2500 comments refuses
// another, as GitHub does.
const opsScriptHarness = `const fs = require('fs');
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
const input = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const issues = input.issues;
const calls = [];
let next = 1000;
const find = (n) => issues.find((i) => i.number === n);
const github = {
  paginate: async (fn, params) => fn(params),
  rest: { issues: {
    listForRepo: async (p) => {
      calls.push({ op: 'list', labels: p.labels, state: p.state });
      return issues.filter((i) => i.state === p.state);
    },
    create: async (p) => {
      calls.push({ op: 'create', title: p.title, body: p.body, labels: p.labels });
      issues.unshift({ number: next++, state: 'open', comments: 0, updated_at: new Date().toISOString() });
      return {};
    },
    createComment: async (p) => {
      calls.push({ op: 'comment', issue: p.issue_number, body: p.body });
      const i = find(p.issue_number);
      if (i.comments >= 2500) throw new Error('comment limit reached');
      i.comments += 1;
      i.updated_at = new Date().toISOString();
      return {};
    },
    update: async (p) => {
      calls.push({ op: 'update', issue: p.issue_number, state: p.state, state_reason: p.state_reason });
      find(p.issue_number).state = p.state;
      return {};
    },
  } },
};
const context = { repo: { owner: 'o', repo: 'r' } };
const core = {
  info: (m) => calls.push({ op: 'info', message: m }),
  warning: (m) => calls.push({ op: 'warning', message: m }),
};
(async () => {
  for (let n = 0; n < input.times; n++) {
    await new AsyncFunction('github', 'context', 'core', input.script)(github, context, core);
  }
  console.log(JSON.stringify({ calls, issues }));
})().catch((e) => { console.error(e); process.exit(1); });
`

type opsCall struct {
	Op          string          `json:"op"`
	Issue       int             `json:"issue"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	State       string          `json:"state"`
	StateReason string          `json:"state_reason"`
	Message     string          `json:"message"`
	Labels      json.RawMessage `json:"labels"`
}

type opsFinalIssue struct {
	Number   int    `json:"number"`
	State    string `json:"state"`
	Comments int    `json:"comments"`
}

type opsScriptRun struct {
	Calls  []opsCall       `json:"calls"`
	Issues []opsFinalIssue `json:"issues"`
}

// count is how many calls of one kind the script made.
func (r opsScriptRun) count(op string) int {
	n := 0
	for _, c := range r.Calls {
		if c.Op == op {
			n++
		}
	}
	return n
}

// index is the position of the first call of that kind on that issue, or -1.
func (r opsScriptRun) index(op string, issue int) int {
	for i, c := range r.Calls {
		if c.Op == op && c.Issue == issue {
			return i
		}
	}
	return -1
}

func (r opsScriptRun) first(op string) opsCall {
	for _, c := range r.Calls {
		if c.Op == op {
			return c
		}
	}
	return opsCall{}
}

func (r opsScriptRun) stateOf(issue int) string {
	for _, i := range r.Issues {
		if i.Number == issue {
			return i.State
		}
	}
	return ""
}

// opsIssue is an open downtime issue as the REST API lists it, last touched `idle` ago.
func opsIssue(number, comments int, idle time.Duration) map[string]any {
	return map[string]any{
		"number":     number,
		"state":      "open",
		"comments":   comments,
		"updated_at": time.Now().Add(-idle).UTC().Format(time.RFC3339),
	}
}

// opsPullRequest is a pull request that carries the downtime label: the issues API lists
// those too.
func opsPullRequest(number int, idle time.Duration) map[string]any {
	pr := opsIssue(number, 0, idle)
	pr["pull_request"] = map[string]any{"url": "https://example.invalid/pull/" + strconv.Itoa(number)}
	return pr
}

// opsRunWorkflowScript runs a step's github-script body `times` times in a row against the
// issues given, with the redeploy outcome the issue step reads from its env.
func opsRunWorkflowScript(t *testing.T, step string, issues []map[string]any, times int, redeployOutcome string) opsScriptRun {
	t.Helper()
	opsRequireTools(t, "node")
	if issues == nil {
		issues = []map[string]any{}
	}
	input, err := json.Marshal(map[string]any{
		"script": opsDedent(opsStepField(step, "script")),
		"issues": issues,
		"times":  times,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "harness.js"), []byte(opsScriptHarness), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "input.json"), input, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", filepath.Join(dir, "harness.js"), filepath.Join(dir, "input.json"))
	cmd.Env = append(os.Environ(), "HEALTH_URL="+opsHealthURL, "REDEPLOY_OUTCOME="+redeployOutcome)
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = ee.Stderr
		}
		t.Fatalf("the step script failed: %v\n%s", err, stderr)
	}
	var run opsScriptRun
	if err := json.Unmarshal(out, &run); err != nil {
		t.Fatalf("harness output is not JSON: %v\n%s", err, out)
	}
	return run
}

func opsIssueStep(t *testing.T) string {
	t.Helper()
	_, steps := opsUptimeJob(t)
	return opsStepNamed(t, steps, "issue on persistent downtime")
}

func opsRecoveryStep(t *testing.T) string {
	t.Helper()
	_, steps := opsUptimeJob(t)
	return opsStepNamed(t, steps, "close downtime issues")
}

// Idempotency: the issue step run twice for the same outage opens one issue and says
// nothing more, because the issue it just opened is minutes old.
func TestUptimeWorkflow_IssueStepTwiceMakesOneIssue(t *testing.T) {
	run := opsRunWorkflowScript(t, opsIssueStep(t), nil, 2, "")
	if got := run.count("create"); got != 1 {
		t.Errorf("opened %d issues, want 1: %+v", got, run.Calls)
	}
	if got := run.count("comment"); got != 0 {
		t.Errorf("commented %d times, want 0: %+v", got, run.Calls)
	}
	if got := string(run.first("create").Labels); got != `["downtime"]` {
		t.Errorf("the new issue is labelled %s, want [\"downtime\"]", got)
	}
	if got := string(run.first("list").Labels); got != `"downtime"` {
		t.Errorf("open issues are listed by label %s, want \"downtime\"", got)
	}
}

// Negative: while an outage goes on, its open issue is left alone, however old it is and
// however many comments it has, and no second issue is opened.
func TestUptimeWorkflow_IssueStepWritesNothingWhileAnIssueIsOpen(t *testing.T) {
	step := opsIssueStep(t)
	for _, iss := range []map[string]any{
		opsIssue(7, 5, 5*time.Hour),
		opsIssue(7, 5, 7*24*time.Hour),
		opsIssue(136, 2500, 30*24*time.Hour), // the issue that hit the cap
	} {
		run := opsRunWorkflowScript(t, step, []map[string]any{iss}, 3, "")
		if run.count("comment") != 0 || run.count("create") != 0 || run.count("update") != 0 {
			t.Errorf("issue %v open: want no write at all, got %+v", iss["number"], run.Calls)
		}
	}
}

// A pull request that happens to carry the label is not a downtime issue.
func TestUptimeWorkflow_IssueStepIgnoresPullRequests(t *testing.T) {
	run := opsRunWorkflowScript(t, opsIssueStep(t), []map[string]any{opsPullRequest(5, time.Hour)}, 1, "")
	if run.count("create") != 1 || run.count("comment") != 0 {
		t.Errorf("a pull request is not a downtime issue; want a new issue and no comment: %+v", run.Calls)
	}
}

// The text says what the redeploy step did, which is nothing unless it ran.
func TestUptimeWorkflow_IssueStepSaysOnlyWhatTheRedeployDid(t *testing.T) {
	step := opsIssueStep(t)
	cases := []struct {
		outcome, want string
		never         []string
	}{
		{"success", "An automatic redeploy was triggered.", []string{"failed", "No automatic redeploy"}},
		{"failure", "An automatic redeploy was attempted and failed.", []string{"was triggered", "No automatic redeploy"}},
		{"skipped", "No automatic redeploy was attempted.", []string{"was triggered", "attempted and failed"}},
		{"", "No automatic redeploy was attempted.", []string{"was triggered", "attempted and failed"}},
	}
	for _, c := range cases {
		t.Run("redeploy "+c.outcome, func(t *testing.T) {
			created := opsRunWorkflowScript(t, step, nil, 1, c.outcome).first("create").Body
			for name, body := range map[string]string{"new issue": created} {
				if !strings.Contains(body, c.want) {
					t.Errorf("%s lacks %q:\n%s", name, c.want, body)
				}
				for _, n := range c.never {
					if strings.Contains(body, n) {
						t.Errorf("%s says %q, which is not what happened:\n%s", name, n, body)
					}
				}
			}
		})
	}
}

// Idempotency: the recovery step closes every open downtime issue with one note, and the
// next run, finding none open, does nothing. A note that cannot be added (an issue at the
// comment cap) does not fail the run, and nothing is written to a pull request.
func TestUptimeWorkflow_RecoveryClosesEachIssueOnce(t *testing.T) {
	issues := []map[string]any{
		opsIssue(12, 4, time.Hour),
		opsIssue(11, 2500, 30*time.Hour), // the issue that hit the cap
		opsPullRequest(30, time.Hour),
	}
	run := opsRunWorkflowScript(t, opsRecoveryStep(t), issues, 2, "")

	if got := run.count("update"); got != 2 {
		t.Errorf("closed %d issues, want 2: %+v", got, run.Calls)
	}
	if got := run.count("comment"); got != 2 {
		t.Errorf("made %d notes, want 2 (one per issue, none on the second run): %+v", got, run.Calls)
	}
	for _, n := range []int{11, 12} {
		closed, noted := run.index("update", n), run.index("comment", n)
		if closed < 0 || noted < 0 || noted < closed {
			t.Errorf("#%d: want it closed before it is noted (closed at %d, noted at %d)", n, closed, noted)
		}
		if run.stateOf(n) != "closed" {
			t.Errorf("#%d is %q, want closed", n, run.stateOf(n))
		}
	}
	for _, c := range run.Calls {
		if c.Op == "update" && (c.State != "closed" || c.StateReason != "completed") {
			t.Errorf("update %+v, want state closed with reason completed", c)
		}
		if c.Op == "comment" && !strings.HasPrefix(c.Body, "Recovered") {
			t.Errorf("note %q does not start with Recovered", c.Body)
		}
	}
	if run.count("warning") != 1 {
		t.Errorf("want one warning, for the issue that took no note: %+v", run.Calls)
	}
	if run.index("update", 30) >= 0 || run.index("comment", 30) >= 0 || run.stateOf(30) != "open" {
		t.Errorf("the pull request was touched: %+v", run.Calls)
	}
}

// -----------------------------------------------------------------------------
// The redeploy step's shell, run against a stub curl
// -----------------------------------------------------------------------------

// opsStubCurlRailway answers the Railway GraphQL call with STUB_GQL_BODY and STUB_GQL_EXIT and
// saves the payload it was sent to STUB_PAYLOAD. Every other call is the health probe, which
// opsStubCurl answers.
func opsStubCurlRailway() string {
	return `#!/bin/bash
case "$*" in
  *graphql*)
    args=("$@")
    for i in "${!args[@]}"; do
      if [ "${args[$i]}" = "-d" ]; then printf '%s' "${args[$((i + 1))]}" > "${STUB_PAYLOAD:?}"; fi
    done
    printf '%s' "${STUB_GQL_BODY:-}"
    exit "${STUB_GQL_EXIT:-0}"
    ;;
esac
` + strings.TrimPrefix(opsStubCurl, "#!/bin/bash\n")
}

const opsRailwayClean = `{"data":{"serviceInstanceRedeploy":true}}`

// opsRunRedeployStep runs the redeploy step's script as GitHub does (bash -e), from a scratch
// directory holding the probe script, with a stub curl and a sleep that returns at once.
// extraEnv is appended last and wins. It returns the output, the exit status and the payload
// the stub curl was sent ("" if curl never reached Railway).
func opsRunRedeployStep(t *testing.T, gqlBody string, gqlExit int, extraEnv ...string) (string, int, []byte) {
	t.Helper()
	opsRequireTools(t, "bash", "jq")
	_, steps := opsUptimeJob(t)
	script := opsDedent(opsStepField(opsStepNamed(t, steps, "redeploy"), "run"))

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join(root, "scripts", "uptime-check.sh"): opsRepoFile(t, "scripts/uptime-check.sh"),
		filepath.Join(root, "step.sh"):                    script,
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	for name, body := range map[string]string{"curl": opsStubCurlRailway(), "sleep": "#!/bin/bash\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	payloadFile := filepath.Join(root, "payload.json")

	cmd := exec.Command("bash", "-e", filepath.Join(root, "step.sh"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HEALTH_URL="+opsHealthURL,
		"RAILWAY_TOKEN=railway-token", "RAILWAY_SERVICE_ID=svc-1", "RAILWAY_ENV_ID=env-1",
		"UPTIME_BYPASS_TOKEN=", "GITHUB_OUTPUT=",
		"STUB_CODE=200", "STUB_HEADERS=", "STUB_EXIT=0", "STUB_LOG=",
		"STUB_PAYLOAD="+payloadFile, "STUB_GQL_BODY="+gqlBody, "STUB_GQL_EXIT="+strconv.Itoa(gqlExit),
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, code := opsRun(cmd)
	payload, _ := os.ReadFile(payloadFile)
	return out, code, payload
}

// The redeploy step believes only a clean GraphQL answer. Before, it ignored errors in the
// body, and said "Redeploy triggered" whatever Railway had answered.
func TestUptimeWorkflow_RedeployStepBelievesOnlyACleanAnswer(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		exit       int
		env        []string
		wantOK     bool
		reachesAPI bool
		wantOut    []string
	}{
		{"clean answer", opsRailwayClean, 0, nil, true, true, []string{"Redeploy triggered", "App recovered after redeploy"}},
		{"clean answer, app still down afterwards", opsRailwayClean, 0, []string{"STUB_CODE=503"}, true, true, []string{"Redeploy triggered", "::warning::App is still not healthy"}},
		{"graphql errors with HTTP 200", `{"errors":[{"message":"Not Authorized"}],"data":null}`, 0, nil, false, true, []string{"redeploy failed", "Not Authorized"}},
		{"HTTP error", ``, 22, nil, false, true, []string{"redeploy failed"}},
		{"empty answer", ``, 0, nil, false, true, []string{"redeploy failed"}},
		{"not JSON", `<html>bad gateway</html>`, 0, nil, false, true, []string{"redeploy failed"}},
		{"token unset", opsRailwayClean, 0, []string{"RAILWAY_TOKEN="}, false, false, []string{"redeploy failed"}},
		{"service id unset", opsRailwayClean, 0, []string{"RAILWAY_SERVICE_ID="}, false, false, []string{"redeploy failed"}},
		{"environment id unset", opsRailwayClean, 0, []string{"RAILWAY_ENV_ID="}, false, false, []string{"redeploy failed"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, code, payload := opsRunRedeployStep(t, c.body, c.exit, c.env...)
			if c.wantOK && code != 0 {
				t.Errorf("exit %d, want 0:\n%s", code, out)
			}
			if !c.wantOK {
				if code == 0 {
					t.Errorf("exit 0, want a failure:\n%s", out)
				}
				if strings.Contains(out, "Redeploy triggered") {
					t.Errorf("claims the redeploy was triggered:\n%s", out)
				}
			}
			for _, want := range c.wantOut {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			if reached := len(payload) > 0; reached != c.reachesAPI {
				t.Errorf("curl reached Railway = %v, want %v", reached, c.reachesAPI)
			}
		})
	}
}

// The service and environment ids are sent as GraphQL variables, built from the environment:
// they are data, never shell or GraphQL text.
func TestUptimeWorkflow_RedeployIdsAreDataNotCode(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "pwned")
	hostile := `svc"}) { x } $(touch ` + marker + `) ` + "`touch " + marker + "`"

	out, code, payload := opsRunRedeployStep(t, opsRailwayClean, 0, "RAILWAY_SERVICE_ID="+hostile, "RAILWAY_ENV_ID=env-1")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	var sent struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(payload, &sent); err != nil {
		t.Fatalf("payload is not JSON: %v\n%s", err, payload)
	}
	if sent.Variables["serviceId"] != hostile || sent.Variables["environmentId"] != "env-1" {
		t.Errorf("variables = %v, want the ids exactly as given", sent.Variables)
	}
	if !strings.Contains(sent.Query, "serviceInstanceRedeploy(serviceId: $serviceId, environmentId: $environmentId)") || strings.Contains(sent.Query, "touch") {
		t.Errorf("query = %q: it must name the variables and carry no id text", sent.Query)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("an id was run as shell")
	}
}
