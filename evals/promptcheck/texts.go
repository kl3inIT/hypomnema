package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
)

// textMode says what of a declaration is read by a worker or a coordinator.
type textMode int

const (
	// wholeDecl: the declaration only builds text, so its conditions are part of what is read.
	wholeDecl textMode = iota + 1
	// literalsOnly: the declaration also queries or decides other things, so only its string literals, those of its
	// errors and logs left out, are the text.
	literalsOnly
)

// textDecls are the declarations, in files of mostly logic, that write what reaches a worker or a coordinator
// outside the prompt files above (issue #2798 item 3): the prompt's parts, follow-ups, wake-ups, specs the control
// plane writes and tool descriptions. A method is named Type.method. Tool results, refusals and errors are not
// listed. A new writer must be added here and to ci.yml's prompt_surface.
var textDecls = map[string]map[string]textMode{
	"internal/node/worktree/start.go":             {"Start.String": wholeDecl, "HostState.sentences": wholeDecl},
	"internal/node/runner/review_instructions.go": {"writeInstruction": wholeDecl},
	"internal/node/runner/finish_nudge.go":        {"FinishNudge": wholeDecl},
	"internal/node/workertools/workertools.go": {
		"server.config": literalsOnly, "tools": wholeDecl, "oneQuestionTools": wholeDecl, "questionsHelp": wholeDecl,
		"optionsHelp": wholeDecl, "questionsSchema": wholeDecl, "deferredAskResult": wholeDecl, "Refusal": wholeDecl,
	},
	"internal/node/acp/late_ask.go":  {"lateAskResultPrompt": wholeDecl},
	"internal/node/agy/segment.go":   {"primingHeader": wholeDecl, "primingFooter": wholeDecl, "finalHeader": wholeDecl},
	"internal/node/agy/translate.go": {"gatewayPreamble": wholeDecl, "continuationInstruction": wholeDecl},
	"internal/node/agy/turn.go":      {"nudgePrompt": wholeDecl},
	"internal/node/agy/worker.go":    {"NotFoundContinuePrompt": wholeDecl},

	"internal/shared/agenttool/setup.go": {"Brief": wholeDecl},
	"internal/shared/devicetool/devicetool.go": {
		"point": wholeDecl, "SaveToProperty": wholeDecl, "SaveToHelp": wholeDecl, "Wakes": wholeDecl,
		"phoneTools": wholeDecl,
	},
	"internal/shared/devicetool/location.go": {"locationTool": wholeDecl},
	"internal/shared/devicetool/video.go":    {"videoTools": wholeDecl},

	"internal/controlplane/coordinator/coordinator.go": {"promptText": wholeDecl, "ownerText": wholeDecl},
	"internal/controlplane/coordinator/cutturns.go":    {"continuedPrompt": wholeDecl},

	"internal/controlplane/orchestration/approvals.go":  {"ApprovalNotice": wholeDecl},
	"internal/controlplane/orchestration/background.go": {"endedText": wholeDecl, "timeoutGuidance": wholeDecl, "lostText": wholeDecl},
	"internal/controlplane/orchestration/botasks.go":    {"questionText": wholeDecl, "answerText": wholeDecl},
	"internal/controlplane/orchestration/chats.go": {
		"wakeText": wholeDecl, "silentHandoverWakeText": wholeDecl, "silentHoldWakeText": wholeDecl,
		"refusalWakeText": wholeDecl, "loginWakeText": wholeDecl, "needsLoginWakeText": wholeDecl,
		"reviewWakeText": wholeDecl, "reviewStatusWakeText": wholeDecl, "reviewStatusNote": wholeDecl,
	},
	"internal/controlplane/orchestration/chatsearch.go":         {"RecallOpen": wholeDecl, "RecallClose": wholeDecl},
	"internal/controlplane/orchestration/connectionrequests.go": {"connectionRequestNotice": wholeDecl},
	"internal/controlplane/orchestration/evidencereminder.go":   {"reminderNote": wholeDecl},
	"internal/controlplane/orchestration/inboxwake.go": {
		"inboxWaker.wakeText": literalsOnly, "inboxMainRule": wholeDecl, "inboxProjectRule": wholeDecl,
		"inboxWakeText": wholeDecl, "inboxItemLines": wholeDecl, "callWakeHead": wholeDecl, "callWakeRule": wholeDecl,
	},
	"internal/controlplane/orchestration/memorystore/topics.go": {"TopicList": wholeDecl},
	"internal/controlplane/orchestration/mergedci.go":           {"mergedCIWakeText": wholeDecl},
	"internal/controlplane/orchestration/outsidereview.go":      {"OutsideReviewSpec": wholeDecl},
	"internal/controlplane/orchestration/pullrequests.go": {
		"conflictFix": wholeDecl, "failedFix": wholeDecl, "settling": literalsOnly, "pullRequestWakeText": wholeDecl,
	},
	"internal/controlplane/orchestration/questions.go":      {"unansweredQuestionWakeText": wholeDecl},
	"internal/controlplane/orchestration/review.go":         {"reviewedHeadSection": wholeDecl},
	"internal/controlplane/orchestration/reviewfindings.go": {"writeOpenFindings": wholeDecl},
	"internal/controlplane/orchestration/reviewoutside.go": {
		"outsideReviewSpec": wholeDecl, "writePRContext": wholeDecl,
	},
	"internal/controlplane/orchestration/reviewrounds.go": {
		"fixRoundTask": literalsOnly, "ciFixTask": literalsOnly, "redReason": wholeDecl,
		"bodyUnchangedNote": wholeDecl, "rereviewNote": wholeDecl, "autoMergeNote": wholeDecl,
		"reviewRoundWakeText": wholeDecl, "ciFixWakeText": wholeDecl,
	},
	"internal/controlplane/orchestration/reviewstart.go":    {"ReviewSpec": wholeDecl, "reviewRefusedWakeText": wholeDecl},
	"internal/controlplane/orchestration/routine_events.go": {"eventNotice": wholeDecl},
	"internal/controlplane/orchestration/routines.go":       {"promptNotice": wholeDecl},
	"internal/controlplane/orchestration/run_custody.go": {
		"tellRouted": literalsOnly, "Service.AdoptRun": literalsOnly, "moveMainRunsTx": literalsOnly,
	},
}

// tsTextDecls are the declarations, in TypeScript files of mostly logic, that write text a model reads (issue
// #2798 item 3): the summary's prefix and the summarization request's instructions and envelope. Only top-level
// const, let, var and function declarations are read, by their tokens with comments and spaces left out. A new
// writer must be added here and to ci.yml's prompt_surface.
var tsTextDecls = map[string]map[string]bool{
	"deploy/coordinator/pi-compaction.mts": {
		"SUMMARY_PREFIX": true, "SYSTEM_PROMPT": true, "FORMAT": true, "INSTRUCTIONS": true,
		"UPDATE_INSTRUCTIONS": true, "summaryRequest": true, "formatFileLists": true,
	},
}

// textsChanged reports whether any text of decls differs between base and head.
func textsChanged(filename string, base, head []byte, decls map[string]textMode) bool {
	baseTexts, okBase := extractTexts(filename, base, decls)
	headTexts, okHead := extractTexts(filename, head, decls)
	if !okBase || !okHead {
		return true
	}

	return !slices.EqualFunc(baseTexts, headTexts, slices.Equal)
}

// extractTexts is, for each declaration of decls in src, in the order of its name, its name and what of it is read.
func extractTexts(filename string, src []byte, decls map[string]textMode) ([][]string, bool) {
	if len(src) == 0 {
		return nil, true
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, false
	}

	var out [][]string

	add := func(name string, node ast.Node) {
		switch decls[name] {
		case wholeDecl:
			out = append(out, []string{name, formatASTNode(fset, node)})
		case literalsOnly:
			out = append(out, append([]string{name}, textLiterals(node)...))
		}
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if _, recv := funcReceiverInfo(d); recv != "" {
				name = recv + "." + name
			}

			add(name, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, name := range vs.Names {
						add(name.Name, vs)
					}
				}
			}
		}
	}

	slices.SortStableFunc(out, func(a, b []string) int { return strings.Compare(a[0], b[0]) })

	return out, true
}

// tsTextsChanged reports whether any text of names differs between base and head.
func tsTextsChanged(filename string, base, head []byte, names map[string]bool) bool {
	baseTexts, okBase := extractTSTexts(base, names)
	headTexts, okHead := extractTSTexts(head, names)
	if !okBase || !okHead {
		return true
	}

	return !slices.EqualFunc(baseTexts, headTexts, slices.Equal)
}

// extractTSTexts is, for each named top-level declaration of src, in the order of its name, its name and its tokens
// with comments and spaces left out.
func extractTSTexts(src []byte, names map[string]bool) ([][]string, bool) {
	if len(src) == 0 {
		return nil, true
	}

	toks, ok := scanTSTokens(src)
	if !ok {
		return nil, false
	}

	var out [][]string

	for i := 0; i < len(toks); {
		j := i
		for j < len(toks) && (toks[j].text == "export" || toks[j].text == "default" ||
			toks[j].text == "declare" || toks[j].text == "async") {
			j++
		}

		switch {
		case j < len(toks) && toks[j].text == "function":
			k := j + 1
			if k < len(toks) && toks[k].text == "*" {
				k++
			}

			if k >= len(toks) || toks[k].kind != tsIdent {
				i++
				continue
			}

			end, ok := tsFunctionEnd(toks, k)
			if !ok {
				return nil, false
			}

			if names[toks[k].text] {
				out = append(out, tsDeclText(toks[i:end], toks[k].text))
			}

			i = end
		case j < len(toks) && (toks[j].text == "const" || toks[j].text == "let" || toks[j].text == "var"):
			k := j + 1
			if k >= len(toks) || toks[k].kind != tsIdent {
				i++
				continue
			}

			end, ok := tsValueEnd(toks, k)
			if !ok {
				return nil, false
			}

			if names[toks[k].text] {
				out = append(out, tsDeclText(toks[i:end], toks[k].text))
			}

			i = end
		case toks[i].text == "{":
			end, ok := tsBlockEnd(toks, i)
			if !ok {
				return nil, false
			}

			i = end
		default:
			i++
		}
	}

	slices.SortStableFunc(out, func(a, b []string) int { return strings.Compare(a[0], b[0]) })

	return out, true
}

func tsDeclText(toks []tsToken, name string) []string {
	out := make([]string, 1, len(toks)+1)
	out[0] = name

	for _, t := range toks {
		out = append(out, t.text)
	}

	return out
}

type tsTokenKind int

const (
	tsIdent tsTokenKind = iota + 1
	tsLiteral
	tsPunct
)

type tsToken struct {
	kind tsTokenKind
	text string
}

// scanTSTokens splits src into identifiers, literals and punctuation, leaving out comments and spaces. It reads
// the top-level declarations of the pi extensions, not all TypeScript.
func scanTSTokens(src []byte) ([]tsToken, bool) {
	var out []tsToken

	for i := 0; i < len(src); {
		c := src[i]

		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := bytes.Index(src[i+2:], []byte("*/"))
			if end < 0 {
				return nil, false
			}

			i += 2 + end + 2
		case c == '"' || c == '\'' || c == '`':
			start, q := i, c
			i++

			closed := false
			for i < len(src) {
				if src[i] == '\\' && i+1 < len(src) {
					i += 2
					continue
				}

				if src[i] == q {
					i++
					closed = true

					break
				}

				if q != '`' && src[i] == '\n' {
					return nil, false
				}

				i++
			}

			if !closed {
				return nil, false
			}

			out = append(out, tsToken{kind: tsLiteral, text: string(src[start:i])})
		case isTSIdentStart(c):
			start := i
			i++
			for i < len(src) && isTSIdentPart(src[i]) {
				i++
			}

			out = append(out, tsToken{kind: tsIdent, text: string(src[start:i])})
		case c >= '0' && c <= '9':
			start := i
			i++
			for i < len(src) && (isTSIdentPart(src[i]) || src[i] == '.') {
				i++
			}

			out = append(out, tsToken{kind: tsLiteral, text: string(src[start:i])})
		default:
			out = append(out, tsToken{kind: tsPunct, text: string(src[i : i+1])})
			i++
		}
	}

	return out, true
}

func isTSIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isTSIdentPart(c byte) bool {
	return isTSIdentStart(c) || (c >= '0' && c <= '9')
}

// tsFunctionEnd is the index after the body of the function whose name is at nameIdx. A return type that is an
// object literal is a brace block of its own before the body's.
func tsFunctionEnd(toks []tsToken, nameIdx int) (int, bool) {
	k := nameIdx + 1
	for k < len(toks) && toks[k].text != "(" {
		k++
	}

	if k >= len(toks) {
		return 0, false
	}

	depth := 0
	for ; k < len(toks); k++ {
		if toks[k].text == "(" {
			depth++
		} else if toks[k].text == ")" {
			depth--
			if depth == 0 {
				k++

				break
			}
		}
	}

	for ; k < len(toks); k++ {
		if toks[k].text == ";" {
			return k + 1, true
		}

		if toks[k].text != "{" {
			continue
		}

		end, ok := tsBlockEnd(toks, k)
		if !ok {
			return 0, false
		}

		if end < len(toks) && toks[end].text == "{" {
			k = end - 1

			continue
		}

		return end, true
	}

	return len(toks), true
}

// tsValueEnd is the index after the value of the const, let or var whose name is at nameIdx: up to its top-level
// semicolon.
func tsValueEnd(toks []tsToken, nameIdx int) (int, bool) {
	brace, paren, bracket := 0, 0, 0
	for k := nameIdx + 1; k < len(toks); k++ {
		switch toks[k].text {
		case "{":
			brace++
		case "}":
			brace--
		case "(":
			paren++
		case ")":
			paren--
		case "[":
			bracket++
		case "]":
			bracket--
		case ";":
			if brace == 0 && paren == 0 && bracket == 0 {
				return k + 1, true
			}
		}

		if brace < 0 || paren < 0 || bracket < 0 {
			return 0, false
		}
	}

	return len(toks), true
}

// tsBlockEnd is the index after the balanced brace block whose opening brace is at openIdx.
func tsBlockEnd(toks []tsToken, openIdx int) (int, bool) {
	depth := 0
	for k := openIdx; k < len(toks); k++ {
		if toks[k].text == "{" {
			depth++
		} else if toks[k].text == "}" {
			depth--
			if depth == 0 {
				return k + 1, true
			}
		}
	}

	return 0, false
}

// textLiterals are the string literals under root, in order, leaving out what errors and logs say and what only
// the web displays (DisplayText).
func textLiterals(root ast.Node) []string {
	var out []string

	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			return !isErrorOrLog(x.Fun)
		case *ast.KeyValueExpr:
			key, ok := x.Key.(*ast.Ident)
			return !ok || key.Name != "DisplayText"
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				out = append(out, x.Value)
			}
		}

		return true
	})

	return out
}

func isErrorOrLog(fun ast.Expr) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}

	if x, ok := sel.X.(*ast.Ident); ok && (x.Name == "errors" || x.Name == "slog") {
		return true
	}

	switch sel.Sel.Name {
	case "Errorf", "DebugContext", "InfoContext", "WarnContext", "ErrorContext":
		return true
	}

	return false
}
