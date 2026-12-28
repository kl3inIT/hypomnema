package main

import (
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
		"fixRoundTask": literalsOnly, "ciFixTask": literalsOnly, "bodyUnchangedNote": wholeDecl,
		"rereviewNote": wholeDecl, "autoMergeNote": wholeDecl, "reviewRoundWakeText": wholeDecl,
		"ciFixWakeText": wholeDecl,
	},
	"internal/controlplane/orchestration/reviewstart.go":    {"ReviewSpec": wholeDecl, "reviewRefusedWakeText": wholeDecl},
	"internal/controlplane/orchestration/routine_events.go": {"eventNotice": wholeDecl},
	"internal/controlplane/orchestration/routines.go":       {"promptNotice": wholeDecl},
	"internal/controlplane/orchestration/run_custody.go": {
		"tellRouted": literalsOnly, "Service.AdoptRun": literalsOnly, "moveMainRunsTx": literalsOnly,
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

// textLiterals are the string literals under root, in order, leaving out what errors and logs say.
func textLiterals(root ast.Node) []string {
	var out []string

	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			return !isErrorOrLog(x.Fun)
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
