// Command promptcheck verifies that a pull request changing Hypomnema's prompt surface carries an eval result in its
// Verification section (issue #2517, #945 piece 2). Comment-only diffs and edits to internal/controlplane/clientcli/bots.go
// outside FormatBotPrompt and its helpers are exempt.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"os/exec"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Result is the outcome of checking a repository diff against a pull request body.
type Result struct {
	OK      bool
	Touched []string
	Message string
}

var agenttoolPromptFiles = map[string]bool{
	"internal/shared/agenttool/catalog.go":     true,
	"internal/shared/agenttool/guide.go":       true,
	"internal/shared/agenttool/serverguide.go": true,
	"internal/shared/agenttool/switches.go":    true,
	"internal/shared/agenttool/memory.go":      true,
}

var botPromptDecls = map[string]bool{
	"FormatBotPrompt":       true,
	"formatGroupPrompt":     true,
	"formatDirectBotPrompt": true,
	"formatAccessPrompt":    true,
	"githubReach":           true,
	"botFileSearchRule":     true,
	"whoSpeaks":             true,
}

const botsFilePath = "internal/controlplane/clientcli/bots.go"

// isPromptSurfacePath reports whether repo-relative path p belongs to the prompt surface.
func isPromptSurfacePath(p string) bool {
	p = path.Clean(strings.TrimPrefix(p, "./"))
	if strings.HasSuffix(p, "_test.go") {
		return false
	}

	switch {
	case p == "internal/node/runner/prompt.go":
		return true
	case strings.HasPrefix(p, "deploy/profiles/"):
		return true
	case p == "deploy/coordinator/AGENTS.md":
		return true
	case strings.HasPrefix(p, "internal/controlplane/clientcli/skills/hypomnema-coordinator/"):
		return true
	case agenttoolPromptFiles[p]:
		return true
	case strings.HasPrefix(p, "internal/controlplane/agentapi/") && strings.HasSuffix(p, ".go"):
		return true
	case p == botsFilePath:
		return true
	default:
		return false
	}
}

// touchesPromptSurface reports whether changing repo-relative file p from base to head modifies the prompt surface
// (not comments only, and for bots.go only FormatBotPrompt and its helpers).
func touchesPromptSurface(p string, base, head []byte) bool {
	p = path.Clean(strings.TrimPrefix(p, "./"))
	if !isPromptSurfacePath(p) {
		return false
	}

	if bytes.Equal(base, head) {
		return false
	}

	if p == botsFilePath {
		return botPromptChanged(base, head)
	}

	switch strings.ToLower(path.Ext(p)) {
	case ".go":
		return !goCommentOnly(p, base, head)
	case ".yaml", ".yml":
		return !yamlCommentOnly(base, head)
	case ".md":
		return !markdownCommentOnly(base, head)
	default:
		return true
	}
}

type goTok struct {
	tok token.Token
	lit string
}

func scanGoTokens(filename string, src []byte) ([]goTok, bool) {
	fset := token.NewFileSet()
	file := fset.AddFile(filename, fset.Base(), len(src))

	var (
		s      scanner.Scanner
		hadErr bool
		tokens []goTok
	)

	s.Init(file, src, func(_ token.Position, _ string) { hadErr = true }, 0)

	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}

		tokens = append(tokens, goTok{tok: tok, lit: lit})
	}

	return tokens, !hadErr
}

func goCommentOnly(filename string, base, head []byte) bool {
	if len(base) == 0 || len(head) == 0 {
		return false
	}

	baseToks, okBase := scanGoTokens(filename, base)
	headToks, okHead := scanGoTokens(filename, head)
	if !okBase || !okHead {
		return false
	}

	return slices.Equal(baseToks, headToks)
}

func yamlCommentOnly(base, head []byte) bool {
	if len(base) == 0 || len(head) == 0 {
		return false
	}

	var baseVal, headVal any
	if err := yaml.Unmarshal(base, &baseVal); err != nil {
		return false
	}

	if err := yaml.Unmarshal(head, &headVal); err != nil {
		return false
	}

	return reflect.DeepEqual(baseVal, headVal)
}

var htmlCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)

// stripMarkdownComments removes HTML comments outside fenced code blocks and returns non-empty trimmed lines.
func stripMarkdownComments(src []byte) []string {
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")

	var (
		out      []string
		prose    strings.Builder
		inFence  bool
		fenceSeq string
	)

	flushProse := func() {
		if prose.Len() == 0 {
			return
		}

		cleaned := htmlCommentRE.ReplaceAllString(prose.String(), "")
		prose.Reset()

		for _, l := range strings.Split(cleaned, "\n") {
			trimmed := strings.TrimRight(l, " \t")
			if trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				flushProse()
				inFence = true
				fenceSeq = trimmed[:3]
				out = append(out, strings.TrimRight(line, " \t"))

				continue
			}

			prose.WriteString(line)
			prose.WriteByte('\n')
		} else {
			out = append(out, strings.TrimRight(line, " \t"))
			if strings.HasPrefix(trimmed, fenceSeq) {
				inFence = false
				fenceSeq = ""
			}
		}
	}

	flushProse()

	return out
}

func markdownCommentOnly(base, head []byte) bool {
	if len(base) == 0 || len(head) == 0 {
		return false
	}

	return slices.Equal(stripMarkdownComments(base), stripMarkdownComments(head))
}

func botPromptChanged(base, head []byte) bool {
	baseDecls, okBase := extractBotPromptDecls(base)
	headDecls, okHead := extractBotPromptDecls(head)
	if !okBase || !okHead {
		return true
	}

	return !reflect.DeepEqual(baseDecls, headDecls)
}

func extractBotPromptDecls(src []byte) (map[string]string, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, botsFilePath, src, 0)
	if err != nil {
		return nil, false
	}

	out := make(map[string]string)

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && botPromptDecls[d.Name.Name] {
				out[d.Name.Name] = formatASTNode(fset, d)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}

				for _, name := range vs.Names {
					if botPromptDecls[name.Name] {
						out[name.Name] = formatASTNode(fset, vs)
					}
				}
			}
		}
	}

	return out, true
}

func formatASTNode(fset *token.FileSet, node any) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, node)

	return buf.String()
}

var (
	headingRE    = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)
	evalFileRE   = regexp.MustCompile(`(?i)(?:^|[\s` + "`" + `(\["'])evals/[a-z0-9_./-]+\.json\b`)
	tableSepRE   = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)+\|?\s*$`)
	beforeWordRE = regexp.MustCompile(`(?i)\b(before|baseline)\b`)
	afterWordRE  = regexp.MustCompile(`(?i)\bafter\b`)
)

// extractVerificationSection returns the text under the PR body's Verification heading (with HTML comments removed).
func extractVerificationSection(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")

	var (
		inSection bool
		level     int
		section   []string
	)

	for _, line := range lines {
		if m := headingRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			hLevel := len(m[1])
			title := strings.ToLower(strings.TrimSpace(m[2]))

			if !inSection {
				if title == "verification" || strings.HasPrefix(title, "verification ") ||
					strings.HasPrefix(title, "verification:") {
					inSection = true
					level = hLevel
				}

				continue
			}

			if hLevel <= level {
				break
			}
		}

		if inSection {
			section = append(section, line)
		}
	}

	return htmlCommentRE.ReplaceAllString(strings.Join(section, "\n"), "")
}

// hasEvalResult reports whether the PR body's Verification section carries either a results file name under evals/
// or a before/after Markdown table.
func hasEvalResult(body string) bool {
	section := extractVerificationSection(body)
	if strings.TrimSpace(section) == "" {
		return false
	}

	if evalFileRE.MatchString(section) {
		return true
	}

	return hasBeforeAfterTable(section)
}

func hasBeforeAfterTable(section string) bool {
	lines := strings.Split(section, "\n")

	for i := 0; i+2 < len(lines); i++ {
		header := lines[i]
		sep := lines[i+1]
		row := lines[i+2]

		if !strings.Contains(header, "|") || !tableSepRE.MatchString(sep) || !strings.Contains(row, "|") {
			continue
		}

		if beforeWordRE.MatchString(header) && afterWordRE.MatchString(header) {
			return true
		}
	}

	return false
}

// checkRepo inspects the git diff between baseRef and headRef in repoDir and verifies that any non-comment
// prompt-surface change is backed by an eval result in body.
func checkRepo(ctx context.Context, repoDir, baseRef, headRef, body string) (Result, error) {
	changed, err := gitChangedFiles(ctx, repoDir, baseRef, headRef)
	if err != nil {
		return Result{}, err
	}

	var touched []string

	for _, p := range changed {
		if !isPromptSurfacePath(p) {
			continue
		}

		baseBytes, err := gitShow(ctx, repoDir, baseRef, p)
		if err != nil {
			return Result{}, err
		}

		headBytes, err := gitShow(ctx, repoDir, headRef, p)
		if err != nil {
			return Result{}, err
		}

		if touchesPromptSurface(p, baseBytes, headBytes) {
			touched = append(touched, p)
		}
	}

	if len(touched) == 0 {
		return Result{
			OK:      true,
			Message: "no non-comment prompt-surface changes",
		}, nil
	}

	if hasEvalResult(body) {
		return Result{
			OK:      true,
			Touched: touched,
			Message: fmt.Sprintf("eval result found in Verification for %s", strings.Join(touched, ", ")),
		}, nil
	}

	return Result{
		OK:      false,
		Touched: touched,
		Message: fmt.Sprintf(
			"prompt-surface files changed (%s) without an eval result in the PR Verification section "+
				"(add an evals/.../*.json results file name or a before/after table; see docs/conventions.md#prompts-and-evals)",
			strings.Join(touched, ", "),
		),
	}, nil
}

func gitChangedFiles(ctx context.Context, repoDir, baseRef, headRef string) ([]string, error) {
	// #nosec G204 -- git refs come from workflow/CLI flags for this check tool
	cmd := exec.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", baseRef, headRef)
	cmd.Dir = repoDir

	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git diff %s %s: %w: %s", baseRef, headRef, err, strings.TrimSpace(string(out)))
	}

	var files []string

	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			files = append(files, line)
		}
	}

	return files, nil
}

func gitShow(ctx context.Context, repoDir, ref, filePath string) ([]byte, error) {
	// #nosec G204 -- git ref and path come from git diff output
	cmd := exec.CommandContext(ctx, "git", "show", ref+":"+filePath)
	cmd.Dir = repoDir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 128 {
			// File does not exist at this ref (added or deleted).
			return nil, nil
		}

		return nil, fmt.Errorf("git show %s:%s: %w: %s", ref, filePath, err, strings.TrimSpace(stderr.String()))
	}

	return stdout.Bytes(), nil
}
