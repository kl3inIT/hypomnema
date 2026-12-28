package clientcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// documentsPython is the Python of an environment built from the documents
// lock. Where HYPOMNEMA_NEED_DOCUMENTS=required (CI, which builds it), its
// absence fails the test instead of skipping it.
func documentsPython(t *testing.T) string {
	t.Helper()

	if python := os.Getenv("HYPOMNEMA_DOCUMENTS_PYTHON"); python != "" {
		return python
	}

	if os.Getenv("HYPOMNEMA_NEED_DOCUMENTS") == "required" {
		t.Fatal("the documents environment is missing: set HYPOMNEMA_DOCUMENTS_PYTHON")
	}

	t.Skip("set HYPOMNEMA_DOCUMENTS_PYTHON to the python of internal/shared/agenttool/documents (uv sync)")

	return ""
}

func runPython(t *testing.T, python, dir string, args ...string) (stdout, stderr string) {
	t.Helper()

	var out, errOut strings.Builder

	cmd := exec.CommandContext(t.Context(), python, args...) //nolint:gosec // the test's own interpreter and arguments
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &out, &errOut
	require.NoError(t, cmd.Run(), errOut.String())

	return out.String(), errOut.String()
}

// one.pdf has one page with a reviewer's note; shared.pdf has three pages with
// one content stream and that note between them, as some producers write
// repeated pages.
const pdfFixtures = `
from pypdf import PdfWriter
from pypdf.generic import NameObject
from reportlab.pdfgen import canvas

page = canvas.Canvas("one.pdf", pagesize=(300, 300))
page.drawString(20, 200, "ORIGINAL")
page.textAnnotation("NOTE")
page.save()

writer = PdfWriter(clone_from="one.pdf")
first = writer.pages[0]
for _ in range(2):
    blank = writer.add_blank_page(300, 300)
    for key in ("/Contents", "/Resources", "/Annots"):
        blank[NameObject(key)] = first.raw_get(key)
writer.write("shared.pdf")

page = canvas.Canvas("plain.pdf", pagesize=(300, 300))
for word in ("FIRST", "SECOND"):
    page.drawString(20, 200, word)
    page.showPage()
page.save()

page = canvas.Canvas("mark.pdf", pagesize=(300, 300))
page.drawString(20, 50, "MARK")
page.save()
`

// The words of each page in the order its content draws them.
const pdfPageWords = `
import json, sys
from pypdf import PdfReader
print(json.dumps([p.extract_text().split() for p in PdfReader(sys.argv[1]).pages]))
`

const pdfPageNotes = `
import json, sys
from pypdf import PdfReader
print(json.dumps([[a.get_object().get("/Contents") for a in p.get("/Annots", [])]
                  for p in PdfReader(sys.argv[1]).pages]))
`

// The stamp script draws over or under the pages asked for and leaves the
// others as they were, also those that share a stamped page's content. The
// notes on every page keep their words.
func TestThePdfStampScriptStampsOnlyTheChosenPages(t *testing.T) {
	t.Parallel()

	python := documentsPython(t)
	script, err := filepath.Abs("skills/pdf/scripts/pdf_stamp.py")
	require.NoError(t, err)

	dir := t.TempDir()
	runPython(t, python, dir, "-c", pdfFixtures)

	for name, c := range map[string]struct {
		input, pages string
		under        bool
		want         string
	}{
		"over":               {"one.pdf", "1", false, `[["ORIGINAL", "STAMP"]]`},
		"under":              {"one.pdf", "1", true, `[["STAMP", "ORIGINAL"]]`},
		"over shared pages":  {"shared.pdf", "2", false, `[["ORIGINAL"], ["ORIGINAL", "STAMP"], ["ORIGINAL"]]`},
		"under shared pages": {"shared.pdf", "2", true, `[["ORIGINAL"], ["STAMP", "ORIGINAL"], ["ORIGINAL"]]`},
		"all shared pages": {"shared.pdf", "1-", false,
			`[["ORIGINAL", "STAMP"], ["ORIGINAL", "STAMP"], ["ORIGINAL", "STAMP"]]`},
	} {
		out := filepath.Join(dir, name+".pdf")
		args := []string{script, c.input, "-o", out, "--text", "STAMP", "--x", "20", "--y", "50", "--pages", c.pages}

		if c.under {
			args = append(args, "--under")
		}

		runPython(t, python, dir, args...)

		words, _ := runPython(t, python, dir, "-c", pdfPageWords, out)
		assert.JSONEq(t, c.want, words, name)

		wantNotes := `[["NOTE"]]`
		if c.input == "shared.pdf" {
			wantNotes = `[["NOTE"], ["NOTE"], ["NOTE"]]`
		}

		notes, _ := runPython(t, python, dir, "-c", pdfPageNotes, out)
		assert.JSONEq(t, wantNotes, notes, name)
	}
}

// The watermark script marks every page once, also pages that share one content
// stream, and the notes keep their words.
func TestThePdfWatermarkScriptMarksEveryPageOnce(t *testing.T) {
	t.Parallel()

	python := documentsPython(t)
	script, err := filepath.Abs("skills/pdf/scripts/pdf_watermark.py")
	require.NoError(t, err)

	dir := t.TempDir()
	runPython(t, python, dir, "-c", pdfFixtures)

	for name, c := range map[string]struct {
		input           string
		under           bool
		want, wantNotes string
	}{
		"over ordinary pages":      {"plain.pdf", false, `[["FIRST", "MARK"], ["SECOND", "MARK"]]`, `[[], []]`},
		"under ordinary pages":     {"plain.pdf", true, `[["MARK", "FIRST"], ["MARK", "SECOND"]]`, `[[], []]`},
		"over a page with a note":  {"one.pdf", false, `[["ORIGINAL", "MARK"]]`, `[["NOTE"]]`},
		"under a page with a note": {"one.pdf", true, `[["MARK", "ORIGINAL"]]`, `[["NOTE"]]`},
		"over shared pages": {"shared.pdf", false,
			`[["ORIGINAL", "MARK"], ["ORIGINAL", "MARK"], ["ORIGINAL", "MARK"]]`, `[["NOTE"], ["NOTE"], ["NOTE"]]`},
		"under shared pages": {"shared.pdf", true,
			`[["MARK", "ORIGINAL"], ["MARK", "ORIGINAL"], ["MARK", "ORIGINAL"]]`, `[["NOTE"], ["NOTE"], ["NOTE"]]`},
	} {
		out := filepath.Join(dir, name+".pdf")
		args := []string{script, c.input, "--stamp", "mark.pdf", "-o", out}

		if c.under {
			args = append(args, "--under")
		}

		runPython(t, python, dir, args...)

		words, _ := runPython(t, python, dir, "-c", pdfPageWords, out)
		assert.JSONEq(t, c.want, words, name)

		notes, _ := runPython(t, python, dir, "-c", pdfPageNotes, out)
		assert.JSONEq(t, c.wantNotes, notes, name)
	}
}

// The merge script's bookmarks use no call pypdf has deprecated.
func TestThePdfMergeScriptAddsBookmarksWithoutWarnings(t *testing.T) {
	t.Parallel()

	python := documentsPython(t)
	script, err := filepath.Abs("skills/pdf/scripts/pdf_merge.py")
	require.NoError(t, err)

	dir := t.TempDir()
	runPython(t, python, dir, "-c", pdfFixtures)

	_, stderr := runPython(t, python, dir, "-W", "error::DeprecationWarning", script,
		"one.pdf", "shared.pdf", "-o", "merged.pdf", "--bookmarks")
	assert.Empty(t, stderr)
}
