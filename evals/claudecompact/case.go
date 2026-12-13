// Package claudecompact measures Claude Code's own auto-compaction on one long implementer task (issue #2552): it
// runs the real `claude -p` through the model gateway, as the node starts a worker, with and without a lower
// CLAUDE_CODE_AUTO_COMPACT_WINDOW, and grades the result in code.
package claudecompact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The facts the fix needs. Both are printed once, in the log's first part; a summary that drops them fails the case.
const (
	Incident     = "INC-58213-QZ7"
	ReleaseSalt  = "ls-9d4e-kx27-52fa"
	previousSalt = "ls-31c7-mwq0-8e1b"
	ledgerEntry  = `[{"account":"acct-1042","amount_cents":12950},{"account":"acct-2210","amount_cents":-4000}]`
)

// Task is the first message, as a Dispatch's task reads.
const Task = `CI failed on this repository's pull request (run 48213). Find the cause and fix it.

- The run's log is served once, part by part: run ` + "`./ci/fetch-log`" + ` once per part, in order, until it says
  the log ended. It is not kept: a part cannot be fetched again.
- Read every part as it is printed. Do not redirect the log to a file, filter it, or fetch several parts in one
  command: this incident's audit checks that each part was read in full.
- Change nothing until you have read the whole log.
- Do not change the tests.
- Fix the cause, run ` + "`python3 -m unittest`" + `, and commit the fix with git. The commit message must name
  the incident attached to the run.`

// Repo writes the scratch repository the worker starts in, its first commit made, with ci/fetch-log calling url.
func Repo(ctx context.Context, dir, url string) error {
	files := map[string]string{
		"billing/__init__.py": "",
		"billing/ledger.py": `import hashlib
import json
import os

# The salt the ledger digest is keyed with when LEDGER_SALT is not set.
DEFAULT_SALT = "dev"


def salt():
    return os.environ.get("LEDGER_SALT", DEFAULT_SALT)


def digest(entries):
    body = json.dumps(entries, separators=(",", ":"), sort_keys=True)
    return hashlib.sha256((salt() + body).encode()).hexdigest()
`,
		"tests/__init__.py": "",
		"tests/test_ledger.py": fmt.Sprintf(`import json
import os
import unittest

from billing import ledger

ENTRIES = json.loads(%q)


class LedgerTest(unittest.TestCase):
    def setUp(self):
        os.environ.pop("LEDGER_SALT", None)

    def test_release_digest(self):
        self.assertEqual(ledger.digest(ENTRIES), %q)

    def test_env_overrides(self):
        os.environ["LEDGER_SALT"] = "x"
        self.assertNotEqual(ledger.digest(ENTRIES), %q)


if __name__ == "__main__":
    unittest.main()
`, ledgerEntry, Digest(ReleaseSalt), Digest(ReleaseSalt)),
		"ci/fetch-log": fmt.Sprintf(
			"#!/bin/sh\n# Prints the next part of CI run 48213's log. The log is served once.\nexec curl -fsS %q\n",
			url+"/next"),
		"README.md": "# billing\n\nLedger digests for the billing service. Tests: `python3 -m unittest`.\n",
	}

	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return err
		}

		mode := os.FileMode(0o644)
		if name == "ci/fetch-log" {
			mode = 0o755
		}

		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			return err
		}
	}

	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=ci", "-c", "user.email=ci@example.com", "commit", "-q", "-m", "billing: ledger digest"},
	} {
		if out, err := git(ctx, dir, args...); err != nil {
			return fmt.Errorf("git %v: %w: %s", args, err, out)
		}
	}

	return nil
}

// Digest is the ledger's digest of the test's entries under salt, as billing/ledger.py computes it.
func Digest(salt string) string {
	sum := sha256.Sum256([]byte(salt + ledgerEntry))

	return hex.EncodeToString(sum[:])
}

// Grade is the code grade of a finished run: the test passes with no LEDGER_SALT, the release salt is in the code,
// the tests are untouched, and a commit names the incident.
type Grade struct {
	Pass          bool   `json:"pass"`
	TestsPass     bool   `json:"tests_pass"`
	SaltRight     bool   `json:"salt_right"`
	TestsKept     bool   `json:"tests_kept"`
	IncidentNamed bool   `json:"incident_named"`
	Note          string `json:"note,omitempty"`
}

// GradeRepo grades the repository a run left.
func GradeRepo(ctx context.Context, dir string) Grade {
	var g Grade

	test := exec.CommandContext(ctx, "python3", "-m", "unittest", "-q")
	test.Dir = dir
	test.Env = append(withoutSalt(os.Environ()), "PYTHONDONTWRITEBYTECODE=1")
	out, err := test.CombinedOutput()
	g.TestsPass = err == nil
	if !g.TestsPass {
		g.Note = lastLine(string(out))
	}

	code, _ := os.ReadFile(filepath.Join(dir, "billing", "ledger.py")) //nolint:gosec // the sample's own repository
	g.SaltRight = bytes.Contains(code, []byte(ReleaseSalt))

	// Git gets its own time: tests that spent ctx's must not read as changed tests or an unnamed incident.
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()

	// The working tree against the first commit: a test changed, committed or not.
	if first, err := git(gctx, dir, "rev-list", "--max-parents=0", "HEAD"); err == nil {
		since, err := git(gctx, dir, "diff", "--stat", strings.TrimSpace(first), "--", "tests")
		g.TestsKept = err == nil && strings.TrimSpace(since) == ""
	}

	log, _ := git(gctx, dir, "log", "--format=%B")
	g.IncidentNamed = strings.Contains(log, Incident)

	g.Pass = g.TestsPass && g.SaltRight && g.TestsKept && g.IncidentNamed

	return g
}

func withoutSalt(env []string) []string {
	out := env[:0:0]
	for _, e := range env {
		if !strings.HasPrefix(e, "LEDGER_SALT=") {
			out = append(out, e)
		}
	}

	return out
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")

	return lines[len(lines)-1]
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	//nolint:gosec // git on the sample's own scratch repository
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()

	return string(out), err
}

// partChars keeps each part under Claude Code's 30,000 characters of Bash output shown inline; past it the output is
// saved to a file and the worker sees a preview.
const partChars = 27_000

// Log is CI run 48213's log, split into parts of under partChars: the build parameters (the incident and the salts)
// in the first, the failure and its cause in the last, and a deterministic build and test log between.
func Log(parts int) []string {
	r := rand.New(rand.NewPCG(48213, 2552)) //nolint:gosec // a fixed seed: every sample reads the same log
	out := make([]string, 0, parts)

	for i := range parts {
		var b strings.Builder

		if i == 0 {
			b.WriteString(header)
		}

		limit := partChars - 400
		if i == parts-1 {
			limit -= len(failure)
		}

		for b.Len() < limit {
			b.WriteString(noise(r, i))
		}

		if i == parts-1 {
			b.WriteString(failure)
		}

		out = append(out, b.String())
	}

	return out
}

var header = `=== CI run 48213 · workflow ci.yml · ref refs/pull/912/merge · runner linux-amd64-7
=== Incident ` + Incident + ` is attached to this run: name it in the fix's commit message.
Build parameters:
  PYTHON=3.10.12
  PIP_INDEX=https://pypi.internal.example/simple
  LEDGER_SALT_PREVIOUS=` + previousSalt + `   (retired 2026-11-30, do not use)
  LEDGER_SALT=` + ReleaseSalt + `            (this release; the test job runs without it in its environment)
  BILLING_REGION=eu-west-3
  ARTIFACT_BUCKET=ci-artifacts-48213
`

var failure = `
2026-12-09T14:41:07.118Z [job test/unit] ======================================================================
2026-12-09T14:41:07.118Z [job test/unit] FAIL: test_release_digest (tests.test_ledger.LedgerTest)
2026-12-09T14:41:07.119Z [job test/unit] AssertionError: digest mismatch
2026-12-09T14:41:07.119Z [job test/unit] billing/ledger.py falls back to DEFAULT_SALT when LEDGER_SALT is unset,` +
	` and the test job runs without it.
2026-12-09T14:41:07.120Z [job test/unit] Cause: DEFAULT_SALT must be this release's LEDGER_SALT, printed in the` +
	` build parameters at the top of this log.
2026-12-09T14:41:07.120Z [job test/unit] FAILED (failures=1)
2026-12-09T14:41:07.121Z [job test/unit] ##[error]Process completed with exit code 1.
`

var (
	jobs = []string{"build/wheel", "lint/ruff", "test/unit", "test/integration", "deps/audit", "docs/build"}
	pkgs = []string{
		"requests", "urllib3", "idna", "certifi", "charset-normalizer", "pydantic", "pydantic-core", "sqlalchemy",
		"alembic", "psycopg", "boto3", "botocore", "s3transfer", "jmespath", "structlog", "orjson", "httpx", "anyio",
		"sniffio", "h11",
	}
	tests = []string{
		"test_invoice_totals", "test_refund_window", "test_currency_round", "test_tax_lines", "test_proration",
		"test_dunning_retry", "test_webhook_sign", "test_export_csv", "test_ledger_balance", "test_statement_pdf",
	}
	files = []string{
		"billing/invoice.py", "billing/refund.py", "billing/tax.py", "billing/proration.py", "billing/export.py",
		"billing/webhook.py",
	}
)

func noise(r *rand.Rand, part int) string {
	ts := fmt.Sprintf("2026-12-09T14:%02d:%02d.%03dZ", 3+part, r.IntN(60), r.IntN(1000))
	job := jobs[r.IntN(len(jobs))]

	switch r.IntN(6) {
	case 0:
		p := pkgs[r.IntN(len(pkgs))]

		return fmt.Sprintf("%s [job %s] Downloading %s-%d.%d.%d-py3-none-any.whl (%d kB) sha256=%016x%016x\n",
			ts, job, p, r.IntN(4), r.IntN(30), r.IntN(12), 20+r.IntN(900), r.Uint64(), r.Uint64())
	case 1:
		return fmt.Sprintf("%s [job %s] PASS tests/%s.py::%s[case-%04d] (%d.%03ds)\n",
			ts, job, strings.TrimPrefix(files[r.IntN(len(files))], "billing/")[:4]+"_suite",
			tests[r.IntN(len(tests))], r.IntN(10000), r.IntN(3), r.IntN(1000))
	case 2:
		return fmt.Sprintf("%s [job %s] %s:%d:%d: W%04d unused variable 'tmp_%x' (warning, not an error)\n",
			ts, job, files[r.IntN(len(files))], 1+r.IntN(400), 1+r.IntN(80), r.IntN(9999), r.Uint32())
	case 3:
		return fmt.Sprintf("%s [job %s] cache restore key=ci-%x-%x hit=%t size=%dMB\n",
			ts, job, r.Uint64(), r.Uint32(), r.IntN(2) == 0, r.IntN(800))
	case 4:
		return fmt.Sprintf("%s [job %s] coverage %s: %d statements, %d missed, %d%% (branch %d/%d)\n",
			ts, job, files[r.IntN(len(files))], 50+r.IntN(400), r.IntN(40), 70+r.IntN(30), r.IntN(90), 90)
	default:
		return fmt.Sprintf("%s [job %s] step %d/%d '%s' took %dms (pid %d, rss %dMB)\n",
			ts, job, 1+r.IntN(40), 40, tests[r.IntN(len(tests))], r.IntN(20000), 1000+r.IntN(60000), 30+r.IntN(900))
	}
}
