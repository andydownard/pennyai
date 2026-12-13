package main

// Ops tests, part 2: .github/workflows/ci.yml.
//
// The workflow is read as plain text (strings.Contains and a few helpers from
// ops_uptime_test.go); go.mod must not gain a YAML dependency for this. Nothing here can
// prove the jobs go green on a GitHub runner; they prove the jobs exist and are wired as the
// Pre-Merge Checklist and the Dockerfile expect.

import (
	"strings"
	"testing"
)

func opsCIWorkflow(t *testing.T) string {
	t.Helper()
	return opsRepoFile(t, ".github/workflows/ci.yml")
}

// Tests failed locally on Node 26 (FIX_LIST row 56). Every Node package (both frontends and
// the marketing site) pins Node 20 with an .nvmrc, the same version CI uses.
func TestNodeVersionIsPinnedTo20(t *testing.T) {
	for _, dir := range []string{"frontend", "frontend-brand", "marketing"} {
		if got := strings.TrimSpace(opsRepoFile(t, dir+"/.nvmrc")); got != "20" {
			t.Errorf("%s/.nvmrc = %q, want 20", dir, got)
		}
	}
	wf := opsCIWorkflow(t)
	if strings.Count(wf, "node-version:") != strings.Count(wf, "node-version: '20'") {
		t.Error("a CI job uses a Node version other than 20, out of step with .nvmrc")
	}
}

// The Pre-Merge Checklist makes `npx playwright test` a gate, so CI runs it, against a
// PostgreSQL service, from the frontend directory, and keeps the results when it fails.
func TestCIWorkflow_RunsPlaywright(t *testing.T) {
	wf := opsCIWorkflow(t)
	for _, want := range []string{"npx playwright test", "playwright install"} {
		if !strings.Contains(wf, want) {
			t.Errorf("ci.yml does not contain %q", want)
		}
	}
	if strings.Contains(wf, "continue-on-error") {
		t.Error("a flaky Playwright run must be fixed (raise webServer.timeout), not marked continue-on-error")
	}

	e2e := opsJob(t, wf, "e2e")
	for _, want := range []string{
		"postgres:16",
		"PGHOST: localhost", // createdb, dropdb and the server's pgx all read PG* variables
		"PGUSER: postgres",
		"PGPASSWORD: postgres",
		"CI: true", // playwright.config.ts then starts its own server instead of reusing one
		"go-version-file: go.mod",
		"node-version: '20'",
		"npx playwright install --with-deps chromium",
	} {
		if !strings.Contains(e2e, want) {
			t.Errorf("e2e job lacks %q", want)
		}
	}

	steps := opsSteps(e2e)
	var run, install bool
	for _, s := range steps {
		cmd := opsStepField(s, "run")
		switch {
		case cmd == "npx playwright test":
			run = true
			if wd := opsStepField(s, "working-directory"); wd != "frontend" {
				t.Errorf("npx playwright test runs in %q, want frontend", wd)
			}
		case cmd == "npm ci":
			install = true
			if wd := opsStepField(s, "working-directory"); wd != "frontend" {
				t.Errorf("npm ci runs in %q, want frontend", wd)
			}
		}
	}
	if !run || !install {
		t.Errorf("e2e job needs an npm ci step and an npx playwright test step (found npm ci=%v, playwright=%v)", install, run)
	}

	var uploaded bool
	for _, s := range steps {
		if !strings.Contains(s, "uses: actions/upload-artifact@v4") {
			continue
		}
		uploaded = true
		if cond := opsStepField(s, "if"); !strings.Contains(cond, "failure()") {
			t.Errorf("results are uploaded on %q, want failure()", cond)
		}
		if !strings.Contains(s, "path: frontend/test-results") {
			t.Error("the upload does not pick up frontend/test-results")
		}
	}
	if !uploaded {
		t.Error("e2e job does not upload frontend/test-results when it fails (actions/upload-artifact@v4)")
	}
}

// The Dockerfile builds frontend-brand (tsc, then vite build), so CI does too: a brand
// portal type error must fail the pull request, not the Railway build.
func TestCIWorkflow_BuildsBrandPortal(t *testing.T) {
	wf := opsCIWorkflow(t)
	if !strings.Contains(wf, "frontend-brand") {
		t.Fatal("ci.yml never mentions frontend-brand")
	}
	job := opsJob(t, wf, "frontend-brand")
	for _, want := range []string{
		"working-directory: frontend-brand",
		"node-version: '20'",
		"cache: 'npm'",
		"cache-dependency-path: frontend-brand/package-lock.json",
	} {
		if !strings.Contains(job, want) {
			t.Errorf("frontend-brand job lacks %q", want)
		}
	}
	var install, build bool
	for _, s := range opsSteps(job) {
		switch opsStepField(s, "run") {
		case "npm ci":
			install = true
		case "npm run build":
			build = true
		}
	}
	if !install || !build {
		t.Errorf("frontend-brand job needs npm ci and npm run build under its working directory (npm ci=%v, npm run build=%v)", install, build)
	}
}

// The marketing site has its own type check and vitest suite (legal pages, copy rules), and
// lanes change its pages, yet no CI job ran them (FIX_LIST row 56, the package the portal
// fix left out). It builds and tests on Node 20 like the other packages.
func TestCIWorkflow_TestsMarketingSite(t *testing.T) {
	job := opsJob(t, opsCIWorkflow(t), "marketing")
	for _, want := range []string{
		"working-directory: marketing",
		"node-version: '20'",
		"cache: 'npm'",
		"cache-dependency-path: marketing/package-lock.json",
	} {
		if !strings.Contains(job, want) {
			t.Errorf("marketing job lacks %q", want)
		}
	}
	var install, build, test bool
	for _, s := range opsSteps(job) {
		switch opsStepField(s, "run") {
		case "npm ci":
			install = true
		case "npm run build":
			build = true
		case "npx vitest run":
			test = true
		}
	}
	if !install || !build || !test {
		t.Errorf("marketing job needs npm ci, npm run build and npx vitest run (npm ci=%v, build=%v, vitest=%v)", install, build, test)
	}
}

// The jobs run npm install scripts and test binaries with the workflow token, so the token
// can only read, and checkout does not leave it in the work tree.
func TestCIWorkflow_TokenIsReadOnly(t *testing.T) {
	wf := opsCIWorkflow(t)

	top := opsTopLevel(wf, "permissions")
	if !strings.Contains(top, "  contents: read") {
		t.Errorf("no top-level permissions block with contents: read (found %q)", top)
	}
	if strings.Contains(wf, "contents: write") || strings.Contains(wf, "write-all") {
		t.Error("ci.yml grants write access")
	}

	// Every checkout step, in every job, drops the token after cloning.
	checkouts := 0
	for _, s := range opsSteps(wf) {
		if !strings.Contains(s, "uses: actions/checkout@v4") {
			continue
		}
		checkouts++
		if !strings.Contains(s, "persist-credentials: false") {
			t.Errorf("a checkout step is not followed by persist-credentials: false:\n%s", s)
		}
	}
	if checkouts < 4 { // test, frontend, frontend-brand, e2e
		t.Errorf("found %d checkout steps, want at least 4", checkouts)
	}
}

// Negative guard: widening CI must not lose a gate that is there today.
func TestCIWorkflow_KeepsExistingGates(t *testing.T) {
	wf := opsCIWorkflow(t)
	for _, want := range []string{
		"go test -count=1 -race",
		"set -o pipefail",
		"go vet ./...",
		"check-test-ratio.sh --ci",
		"npx vitest run",
		"npx tsc --noEmit",
		"npx vite build",
		"go build ./...",
		"TEST_DATABASE_URL: postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable",
	} {
		if !strings.Contains(wf, want) {
			t.Errorf("ci.yml lost %q", want)
		}
	}
}

// brand-portal.spec.ts drives the portal at /brand/, which the server reads from
// static-brand/. The e2e job builds the portal before Playwright runs, so that spec runs in
// CI instead of skipping (decision 2026-12-13).
func TestCIWorkflow_E2EBuildsBrandPortal(t *testing.T) {
	built, ranPlaywright := false, false
	for _, s := range opsSteps(opsJob(t, opsCIWorkflow(t), "e2e")) {
		cmd := opsStepField(s, "run")
		if cmd == "npx playwright test" {
			ranPlaywright = true
			if !built {
				t.Error("the e2e job runs Playwright before it builds the brand portal")
			}
		}
		if opsStepField(s, "working-directory") == "frontend-brand" && strings.Contains(cmd, "npm ci") && strings.Contains(cmd, "npm run build") {
			built = true
		}
	}
	if !built || !ranPlaywright {
		t.Errorf("the e2e job needs a frontend-brand step that runs npm ci and npm run build before npx playwright test (built=%v, playwright=%v)", built, ranPlaywright)
	}
}
