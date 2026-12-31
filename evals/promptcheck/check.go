// Command promptcheck verifies that a pull request changing Hypomnema's prompt surface carries an eval result in its
// Verification section (issue #2517, #945 piece 2). Comment-only diffs, code of bots.go, of agenttool files and of
// the files of textDecls and tsTextDecls outside their text, and agentapi code outside tool descriptions and input
// schemas are exempt.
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

const (
	botsFilePath            = "internal/controlplane/clientcli/bots.go"
	agenttoolCatalogPath    = "internal/shared/agenttool/catalog.go"
	agenttoolGuidePath      = "internal/shared/agenttool/guide.go"
	agenttoolServerGuide    = "internal/shared/agenttool/serverguide.go"
	agenttoolSwitchesPath   = "internal/shared/agenttool/switches.go"
	agenttoolMemoryPath     = "internal/shared/agenttool/memory.go"
	agentapiDirPrefix       = "internal/controlplane/agentapi/"
	deployProfilesDirPrefix = "deploy/profiles/"
	skillsDirPrefix         = "internal/controlplane/clientcli/skills/"
	modulesDirPrefix        = "internal/controlplane/modules/"
	// handoffPath writes what a hand-off's worker is told (issue #689).
	handoffPath = "internal/controlplane/orchestration/handoff.go"
)

var agenttoolPromptFiles = map[string]bool{
	agenttoolCatalogPath:  true,
	agenttoolGuidePath:    true,
	agenttoolServerGuide:  true,
	agenttoolSwitchesPath: true,
	agenttoolMemoryPath:   true,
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

var memoryPromptDecls = map[string]bool{
	"MemoryDates": true,
	"MemoryUsage": true,
}

// isPromptSurfacePath reports whether repo-relative path p belongs to the prompt surface.
func isPromptSurfacePath(p string) bool {
	p = path.Clean(strings.TrimPrefix(p, "./"))
	if strings.HasSuffix(p, "_test.go") {
		return false
	}

	switch {
	case p == "internal/node/runner/prompt.go", p == handoffPath:
		return true
	case strings.HasPrefix(p, deployProfilesDirPrefix) &&
		(strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".yml")):
		return true
	case p == "deploy/coordinator/AGENTS.md":
		return true
	case strings.HasPrefix(p, skillsDirPrefix+"hypomnema-coordinator/"):
		return true
	case strings.HasPrefix(p, skillsDirPrefix) && strings.HasSuffix(p, ".md"):
		return true
	case textDecls[p] != nil || tsTextDecls[p] != nil:
		return true
	case agenttoolPromptFiles[p]:
		return true
	case strings.HasPrefix(p, agentapiDirPrefix) && strings.HasSuffix(p, ".go"):
		return true
	case strings.HasPrefix(p, modulesDirPrefix):
		return strings.HasSuffix(p, ".go") || strings.Contains(p, "/skills/") && strings.HasSuffix(p, ".md")
	case p == botsFilePath:
		return true
	default:
		return false
	}
}

// touchesPromptSurface reports whether changing repo-relative file p from base to head modifies the prompt surface
// (not comments only; scoped to FormatBotPrompt in bots.go, WhenToUse/memory prompt text in agenttool, and tool
// descriptions/schemas in agentapi).
func touchesPromptSurface(p string, base, head []byte) bool {
	p = path.Clean(strings.TrimPrefix(p, "./"))
	if !isPromptSurfacePath(p) {
		return false
	}

	if bytes.Equal(base, head) {
		return false
	}

	switch {
	case textDecls[p] != nil:
		return textsChanged(p, base, head, textDecls[p])
	case tsTextDecls[p] != nil:
		return tsTextsChanged(p, base, head, tsTextDecls[p])
	case p == botsFilePath:
		return namedDeclsChanged(p, base, head, botPromptDecls)
	case p == agenttoolMemoryPath:
		return namedDeclsChanged(p, base, head, memoryPromptDecls)
	case p == agenttoolCatalogPath || p == agenttoolSwitchesPath:
		return fieldExprsChanged(p, base, head, "WhenToUse")
	case strings.HasPrefix(p, agentapiDirPrefix) && strings.HasSuffix(p, ".go"):
		return agentAPIToolDescriptionsChanged(p, base, head)
	case strings.HasPrefix(p, modulesDirPrefix) && strings.HasSuffix(p, ".go"):
		return agentAPIToolDescriptionsChanged(p, base, head) || fieldExprsChanged(p, base, head, "WhenToUse")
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

func namedDeclsChanged(filename string, base, head []byte, names map[string]bool) bool {
	baseDecls, okBase := extractNamedDecls(filename, base, names)
	headDecls, okHead := extractNamedDecls(filename, head, names)
	if !okBase || !okHead {
		return true
	}

	return !reflect.DeepEqual(baseDecls, headDecls)
}

func extractNamedDecls(filename string, src []byte, names map[string]bool) (map[string]string, bool) {
	if len(src) == 0 {
		return map[string]string{}, true
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, false
	}

	out := make(map[string]string)

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && names[d.Name.Name] {
				out[d.Name.Name] = formatASTNode(fset, d)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}

				for _, name := range vs.Names {
					if names[name.Name] {
						out[name.Name] = formatASTNode(fset, vs)
					}
				}
			}
		}
	}

	return out, true
}

func fieldExprsChanged(filename string, base, head []byte, fieldName string) bool {
	baseExprs, okBase := extractFieldExprs(filename, base, fieldName)
	headExprs, okHead := extractFieldExprs(filename, head, fieldName)
	if !okBase || !okHead {
		return true
	}

	return !slices.Equal(baseExprs, headExprs)
}

func extractFieldExprs(filename string, src []byte, fieldName string) ([]string, bool) {
	if len(src) == 0 {
		return nil, true
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, false
	}

	var out []string

	ast.Inspect(file, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}

		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == fieldName {
			out = append(out, formatASTNode(fset, kv.Value))
		}

		return true
	})

	return out, true
}

func agentAPIToolDescriptionsChanged(filename string, base, head []byte) bool {
	baseDescs, okBase := extractAgentAPIToolDescriptions(filename, base)
	headDescs, okHead := extractAgentAPIToolDescriptions(filename, head)
	if !okBase || !okHead {
		return true
	}

	return !slices.Equal(baseDescs, headDescs)
}

// extractAgentAPIToolDescriptions extracts the AST of every BrowserTool Description and InputSchema expression in an
// agentapi file, along with the local bindings, same-file helpers, and non-Server receiver package vars they reference,
// plus any JSON schema "description" map entries.
func extractAgentAPIToolDescriptions(filename string, src []byte) ([]string, bool) {
	if len(src) == 0 {
		return nil, true
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, false
	}

	pkgDecls, pkgVarsByType := indexPkgDecls(file)

	var (
		out        []string
		visitedPkg = make(map[string]bool)
	)

	for _, decl := range file.Decls {
		lits := findBrowserToolLits(decl)
		if len(lits) == 0 {
			continue
		}

		var (
			localBindings map[string][]ast.Node
			recvName      string
			recvType      string
		)

		if fn, ok := decl.(*ast.FuncDecl); ok {
			if fn.Body != nil {
				localBindings = collectLocalBindings(fn.Body)
			}

			recvName, recvType = funcReceiverInfo(fn)
		}

		var queue []string

		for _, cl := range lits {
			for _, elt := range cl.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}

				key, ok := kv.Key.(*ast.Ident)
				if !ok || (key.Name != "Description" && key.Name != "InputSchema") {
					continue
				}

				if isPassthroughFieldExpr(kv.Value, key.Name) {
					continue
				}

				out = append(out, formatASTNode(fset, kv.Value))
				queue = append(queue, collectRefIdents(kv.Value)...)
			}
		}

		visitedLocal := make(map[string]bool)

		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]

			if id == recvName && recvType != "" && recvType != "Server" {
				for _, vs := range pkgVarsByType[recvType] {
					key := "typevar:" + recvType + ":" + formatASTNode(fset, vs.Names[0])
					if visitedPkg[key] {
						continue
					}

					visitedPkg[key] = true
					out = append(out, formatASTNode(fset, vs))
					queue = append(queue, collectRefIdents(vs)...)
				}

				continue
			}

			if bindings, ok := localBindings[id]; ok {
				if visitedLocal[id] {
					continue
				}

				visitedLocal[id] = true

				for _, b := range bindings {
					out = append(out, formatASTNode(fset, b))
					queue = append(queue, collectRefIdents(b)...)
				}

				continue
			}

			if pkgNode, ok := pkgDecls[id]; ok {
				if visitedPkg[id] {
					continue
				}

				visitedPkg[id] = true
				out = append(out, formatASTNode(fset, pkgNode))
				queue = append(queue, collectRefIdents(pkgNode)...)
			}
		}
	}

	// Safety net: also capture any JSON schema "description" map entries in schema helper functions.
	ast.Inspect(file, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}

		lit, ok := kv.Key.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING && (lit.Value == `"description"` || lit.Value == "`description`") {
			out = append(out, formatASTNode(fset, kv.Value))
		}

		return true
	})

	return out, true
}

func indexPkgDecls(file *ast.File) (map[string]ast.Node, map[string][]*ast.ValueSpec) {
	pkgDecls := make(map[string]ast.Node)
	pkgVarsByType := make(map[string][]*ast.ValueSpec)

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				pkgDecls[d.Name.Name] = d
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}

				for _, name := range vs.Names {
					pkgDecls[name.Name] = vs
				}

				if typeName := valueSpecElemType(vs); typeName != "" {
					pkgVarsByType[typeName] = append(pkgVarsByType[typeName], vs)
				}
			}
		}
	}

	return pkgDecls, pkgVarsByType
}

func valueSpecElemType(vs *ast.ValueSpec) string {
	if t := unwrapElemTypeName(vs.Type); t != "" {
		return t
	}

	for _, v := range vs.Values {
		if cl, ok := v.(*ast.CompositeLit); ok {
			if t := unwrapElemTypeName(cl.Type); t != "" {
				return t
			}
		}
	}

	return ""
}

func unwrapElemTypeName(expr ast.Expr) string {
	for {
		switch t := expr.(type) {
		case *ast.Ident:
			return t.Name
		case *ast.StarExpr:
			expr = t.X
		case *ast.ArrayType:
			expr = t.Elt
		default:
			return ""
		}
	}
}

func funcReceiverInfo(fn *ast.FuncDecl) (string, string) {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return "", ""
	}

	field := fn.Recv.List[0]
	typeName := unwrapElemTypeName(field.Type)

	if len(field.Names) == 0 {
		return "", typeName
	}

	return field.Names[0].Name, typeName
}

func isPassthroughFieldExpr(expr ast.Expr, fieldName string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == fieldName
}

func isBrowserToolType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "BrowserTool"
	case *ast.Ident:
		return t.Name == "BrowserTool"
	default:
		return false
	}
}

func findBrowserToolLits(root ast.Node) []*ast.CompositeLit {
	var lits []*ast.CompositeLit

	ast.Inspect(root, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}

		if isBrowserToolType(cl.Type) {
			lits = append(lits, cl)

			return true
		}

		if at, ok := cl.Type.(*ast.ArrayType); ok && isBrowserToolType(at.Elt) {
			for _, elt := range cl.Elts {
				if elemCL, ok := elt.(*ast.CompositeLit); ok && elemCL.Type == nil {
					lits = append(lits, elemCL)
				}
			}
		}

		return true
	})

	return lits
}

func collectLocalBindings(body *ast.BlockStmt) map[string][]ast.Node {
	bindings := make(map[string][]ast.Node)

	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range s.Lhs {
				switch l := lhs.(type) {
				case *ast.Ident:
					if l.Name != "_" {
						bindings[l.Name] = append(bindings[l.Name], s)
					}
				case *ast.IndexExpr:
					if x, ok := l.X.(*ast.Ident); ok && x.Name != "_" {
						bindings[x.Name] = append(bindings[x.Name], s)
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range s.Names {
				if name.Name != "_" {
					bindings[name.Name] = append(bindings[name.Name], s)
				}
			}
		case *ast.RangeStmt:
			if key, ok := s.Key.(*ast.Ident); ok && key.Name != "_" {
				bindings[key.Name] = append(bindings[key.Name], s.X)
			}

			if val, ok := s.Value.(*ast.Ident); ok && val.Name != "_" {
				bindings[val.Name] = append(bindings[val.Name], s.X)
			}
		}

		return true
	})

	return bindings
}

// collectRefIdents returns identifier names referenced in root, excluding selector field names and struct key names.
func collectRefIdents(root ast.Node) []string {
	var ids []string

	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			ids = append(ids, collectRefIdents(x.X)...)

			return false
		case *ast.KeyValueExpr:
			if _, isIdent := x.Key.(*ast.Ident); !isIdent {
				ids = append(ids, collectRefIdents(x.Key)...)
			}

			ids = append(ids, collectRefIdents(x.Value)...)

			return false
		case *ast.Ident:
			if x.Name != "_" {
				ids = append(ids, x.Name)
			}
		}

		return true
	})

	return ids
}

func formatASTNode(fset *token.FileSet, node any) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, node)

	return buf.String()
}

const smallChangePhrase = "small prompt change: no behaviour change" //nolint:misspell // exact phrase from issue #2793

var (
	headingRE          = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)
	fenceRE            = regexp.MustCompile("^(`{3,}|~{3,})")
	evalFileRE         = regexp.MustCompile(`(?i)(?:^|[\s` + "`" + `(\["'])evals/[a-z0-9_./-]+\.json\b`)
	tableSepRE         = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)+\|?\s*$`)
	beforeWordRE       = regexp.MustCompile(`(?i)\b(before|baseline)\b`)
	afterWordRE        = regexp.MustCompile(`(?i)\bafter\b`)
	evalWordRE         = regexp.MustCompile(`(?i)\b(evals?|scenarios?|cases?)\b`)
	modelWordRE        = regexp.MustCompile(`(?i)\bmodels?\b`)
	contractCmdRE      = regexp.MustCompile(`(?m)\bgo\s+test\b[^\n]*\./evals/\.\.\.([^\n]*)`)
	contractPassLineRE = regexp.MustCompile(`(?m)^\s*(?:ok\s+\S*evals(?:/\S*)?\b|PASS\s*$)`)
	contractFailLineRE = regexp.MustCompile(`(?m)^\s*FAIL\s+\S*evals(?:/\S*)?\b`)
	inlinePassRE       = regexp.MustCompile(`(?i)\b(ok|pass|passed)\b`)
	inlineFailRE       = regexp.MustCompile(`(?i)\bfail(?:ed)?\b`)
)

// extractVerificationSection returns the text under the PR body's Verification heading (with HTML comments removed).
func extractVerificationSection(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")

	var (
		inSection bool
		level     int
		section   []string
		fence     string
	)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		// A "# comment" inside a fenced code block is not a heading (CommonMark §4.5: a backtick fence's info
		// string cannot contain backticks, and a fence closes with the same character, at least as long as the
		// opening run).
		if m := fenceRE.FindString(trimmed); m != "" {
			switch {
			case fence == "":
				if m[0] != '`' || !strings.ContainsRune(trimmed[len(m):], '`') {
					fence = m
				}
			case m[0] == fence[0] && len(m) >= len(fence) && strings.TrimLeft(trimmed, m[:1]) == "":
				fence = ""
			}
		} else if m := headingRE.FindStringSubmatch(trimmed); m != nil && fence == "" {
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

// hasEvalResult reports whether the PR body's Verification section carries a results file name under evals/,
// a before/after Markdown table whose header names an eval and a model, or (for a small wording-only change,
// issue #2793) smallChangePhrase together with a passing `go test ./evals/...` result.
func hasEvalResult(body string) bool {
	section := extractVerificationSection(body)
	if strings.TrimSpace(section) == "" {
		return false
	}

	if evalFileRE.MatchString(section) {
		return true
	}

	if hasBeforeAfterTable(section) {
		return true
	}

	return hasSmallChangeResult(section)
}

func hasSmallChangeResult(section string) bool {
	if !strings.Contains(section, smallChangePhrase) {
		return false
	}

	if contractFailLineRE.MatchString(section) {
		return false
	}

	matches := contractCmdRE.FindAllStringSubmatch(section, -1)
	if len(matches) == 0 {
		return false
	}

	if contractPassLineRE.MatchString(section) {
		return true
	}

	for _, m := range matches {
		tail := m[1]
		if inlinePassRE.MatchString(tail) && !inlineFailRE.MatchString(tail) {
			return true
		}
	}

	return false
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

		if beforeWordRE.MatchString(header) && afterWordRE.MatchString(header) &&
			evalWordRE.MatchString(header) && modelWordRE.MatchString(header) {
			return true
		}
	}

	return false
}

// checkRepo inspects the git diff between baseRef and headRef in repoDir and verifies that any non-comment
// prompt-surface change is backed by an eval result in body.
func checkRepo(ctx context.Context, repoDir, baseRef, headRef, body string) (Result, error) {
	mergeBase, err := gitMergeBase(ctx, repoDir, baseRef, headRef)
	if err != nil {
		return Result{}, err
	}

	baseRef = mergeBase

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
				"(add an evals/.../*.json results file name, a before/after table whose header must name an eval and a model, "+
				"or for a small wording-only change state %q with a `go test ./evals/...` pass result; see docs/conventions.md#prompts-and-evals)",
			strings.Join(touched, ", "),
			smallChangePhrase,
		),
	}, nil
}

func gitMergeBase(ctx context.Context, repoDir, baseRef, headRef string) (string, error) {
	// #nosec G204 -- git refs come from workflow/CLI flags for this check tool
	cmd := exec.CommandContext(ctx, "git", "merge-base", baseRef, headRef)
	cmd.Dir = repoDir

	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git merge-base %s %s: %w: %s", baseRef, headRef, err, strings.TrimSpace(string(out)))
	}

	return strings.TrimSpace(string(out)), nil
}

// gitChangedFiles lists files changed on headRef since baseRef, which checkRepo sets to the merge base, so a
// change that landed on main after the fork does not look like a revert on the branch.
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
