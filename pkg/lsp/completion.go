package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	lsp "pkg.nimblebun.works/go-lsp"
	"src.elv.sh/pkg/eval"
	"src.elv.sh/pkg/parse"
)

// docRef identifies a symbol whose documentation can be fetched lazily via
// completionItem/resolve. It is stashed in CompletionItem.Data.
type docRef struct {
	Name     string `json:"name"`
	Variable bool   `json:"variable"`
}

// completionEnv classifies completion candidates using the fork's runtime
// context (eval.Evaler.Context) and the declarations found in the document
// being edited.
type completionEnv struct {
	specialForms map[string]bool
	builtinFns   map[string]bool
	functions    map[string]bool
}

func newCompletionEnv(ev *eval.Evaler, code string, root parse.Node) *completionEnv {
	ctx := ev.Context()
	env := &completionEnv{
		specialForms: make(map[string]bool, len(eval.IsBuiltinSpecial)),
		builtinFns:   make(map[string]bool),
		functions:    make(map[string]bool),
	}
	for _, name := range ctx.Builtins {
		if _, ok := eval.IsBuiltinSpecial[name]; ok {
			env.specialForms[name] = true
		} else {
			env.builtinFns[name] = true
		}
	}
	for _, name := range ctx.Functions {
		env.functions[name] = true
	}
	for _, sym := range collectDocumentSymbols(code, root) {
		if sym.Kind == lsp.SKFunction {
			env.functions[sym.Name] = true
		}
	}
	return env
}

// classify returns the LSP item kind, sort rank and detail text for a
// candidate of the given completion context. The rank orders candidates in
// the same kind category: functions first, then special forms, then
// namespaces, then external commands.
func (env *completionEnv) classify(name, label, toInsert string) (lsp.CompletionItemKind, int, string) {
	switch name {
	case "command":
		switch {
		case strings.HasSuffix(label, ":"):
			return lsp.CIKModule, 2, "namespace"
		case env.specialForms[label]:
			return lsp.CIKKeyword, 1, "special form"
		case env.builtinFns[label]:
			return lsp.CIKFunction, 0, "builtin function"
		case env.functions[label]:
			return lsp.CIKFunction, 0, "function"
		default:
			return lsp.CIKFunction, 3, "external command"
		}
	case "variable":
		if strings.HasSuffix(label, ":") {
			return lsp.CIKModule, 0, "namespace"
		}
		return lsp.CIKVariable, 0, ""
	case "argument":
		sep := string(os.PathSeparator)
		switch {
		case strings.HasSuffix(label, sep):
			return lsp.CIKFolder, 0, "directory"
		case strings.HasPrefix(toInsert, "$"), strings.HasPrefix(toInsert, "@"):
			return lsp.CIKVariable, 0, ""
		default:
			return lsp.CIKFile, 0, ""
		}
	case "index":
		return lsp.CIKField, 0, ""
	case "redir":
		return lsp.CIKFile, 0, ""
	default:
		return lsp.CIKText, 0, ""
	}
}

// toCompletionItem converts a cooked candidate into an LSP completion item,
// attaching sort text, detail and a doc reference for lazy resolution.
func (env *completionEnv) toCompletionItem(name, label, toInsert string, r lsp.Range) lsp.CompletionItem {
	kind, rank, detail := env.classify(name, label, toInsert)
	item := lsp.CompletionItem{
		Label:            label,
		Kind:             kind,
		FilterText:       toInsert,
		InsertTextFormat: lsp.ITFPlainText,
		TextEdit:         &lsp.TextEdit{Range: r, NewText: toInsert},
	}
	if name == "command" {
		item.SortText = fmt.Sprintf("%d%s", rank, label)
	}
	if detail != "" {
		item.Detail = detail
	}
	switch {
	case name == "command" && rank != 3:
		item.Data = docRef{Name: label}
	case name == "variable":
		item.Data = docRef{Name: label, Variable: true}
	}
	return item
}

// marshalCompletion strips empty documentation objects from the emitted JSON.
// The go-lsp CompletionItem.Documentation field is a value struct, so it is
// always serialized even when unset; clients treat a present-but-empty
// documentation as already resolved and never call completionItem/resolve.
func marshalCompletion(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m any
	if json.Unmarshal(b, &m) != nil {
		return b
	}
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			if doc, ok := x["documentation"].(map[string]any); ok &&
				doc["kind"] == "" && doc["value"] == "" {
				delete(x, "documentation")
			}
		}
	}
	walk(m)
	rb, err := json.Marshal(m)
	if err != nil {
		return b
	}
	return rb
}
