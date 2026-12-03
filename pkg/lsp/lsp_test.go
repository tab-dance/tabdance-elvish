package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/sourcegraph/jsonrpc2"
	lsp "pkg.nimblebun.works/go-lsp"
	"src.elv.sh/pkg/mods/doc"
	"src.elv.sh/pkg/must"
	"src.elv.sh/pkg/prog"
	"src.elv.sh/pkg/testutil"
)

var bgCtx = context.Background()

var diagTests = []struct {
	name      string
	text      string
	wantDiags []lsp.Diagnostic
}{
	{"empty", "", []lsp.Diagnostic{}},
	{"no error", "echo", []lsp.Diagnostic{}},
	{"single error", "$!", []lsp.Diagnostic{
		{
			Range: lsp.Range{
				Start: lsp.Position{Line: 0, Character: 1},
				End:   lsp.Position{Line: 0, Character: 2}},
			Severity: lsp.DSError, Source: "parse", Message: "should be variable name",
		},
	}},
	{"multi line with NL", "\n$!", []lsp.Diagnostic{
		{
			Range: lsp.Range{
				Start: lsp.Position{Line: 1, Character: 1},
				End:   lsp.Position{Line: 1, Character: 2}},
			Severity: lsp.DSError, Source: "parse", Message: "should be variable name",
		},
	}},
	{"multi line with CR", "\r$!", []lsp.Diagnostic{
		{
			Range: lsp.Range{
				Start: lsp.Position{Line: 1, Character: 1},
				End:   lsp.Position{Line: 1, Character: 2}},
			Severity: lsp.DSError, Source: "parse", Message: "should be variable name",
		},
	}},
	{"multi line with CRNL", "\r\n$!", []lsp.Diagnostic{
		{
			Range: lsp.Range{
				Start: lsp.Position{Line: 1, Character: 1},
				End:   lsp.Position{Line: 1, Character: 2}},
			Severity: lsp.DSError, Source: "parse", Message: "should be variable name",
		},
	}},
	{"text with code point beyond FFFF", "\U00010000 $!", []lsp.Diagnostic{
		{
			Range: lsp.Range{
				Start: lsp.Position{Line: 0, Character: 4},
				End:   lsp.Position{Line: 0, Character: 5}},
			Severity: lsp.DSError, Source: "parse", Message: "should be variable name",
		},
	}},
}

func TestDidOpenDiagnostics(t *testing.T) {
	f := setup(t)
	for _, test := range diagTests {
		t.Run(test.name, func(t *testing.T) {
			f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(test.text))
			checkDiag(t, f, diagParam(test.wantDiags))
		})
	}
}

func TestDidChangeDiagnostics(t *testing.T) {
	f := setup(t)
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(""))
	checkDiag(t, f, diagParam([]lsp.Diagnostic{}))

	for _, test := range diagTests {
		t.Run(test.name, func(t *testing.T) {
			f.conn.Notify(bgCtx, "textDocument/didChange", didChangeParams(test.text))
			checkDiag(t, f, diagParam(test.wantDiags))
		})
	}
}

var hoverTests = []struct {
	name string
	text string
	pos  lsp.Position

	wantHover lsp.Hover
}{
	{
		name: "command doc",
		text: "echo foo",
		pos:  lsp.Position{Line: 0, Character: 0},

		wantHover: hoverWith(must.OK1(doc.Source("echo")), lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 4}}),
	},
	{
		name: "variable doc",
		//     012345
		text: "echo $paths",
		pos:  lsp.Position{Line: 0, Character: 5},

		wantHover: hoverWith(must.OK1(doc.Source("$paths")), lsp.Range{Start: lsp.Position{Line: 0, Character: 5}, End: lsp.Position{Line: 0, Character: 11}}),
	},
	{
		name: "unknown command",
		text: "some-external",
		pos:  lsp.Position{Line: 0, Character: 0},

		wantHover: lsp.Hover{},
	},
	{
		name: "command at non-command position",
		//     012345678
		text: "echo echo",
		pos:  lsp.Position{Line: 0, Character: 5},

		wantHover: lsp.Hover{},
	},
}

func hoverWith(markdown string, r ...lsp.Range) lsp.Hover {
	h := lsp.Hover{Contents: lsp.MarkupContent{Kind: lsp.MKMarkdown, Value: markdown}}
	if len(r) > 0 {
		h.Range = &r[0]
	}
	return h
}

func TestHover(t *testing.T) {
	f := setup(t)

	for _, test := range hoverTests {
		t.Run(test.name, func(t *testing.T) {
			f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(test.text))
			request := lsp.TextDocumentPositionParams{
				TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
				Position:     test.pos,
			}
			var response lsp.Hover
			err := f.conn.Call(bgCtx, "textDocument/hover", request, &response)
			if err != nil {
				t.Errorf("got error %v", err)
			}
			if diff := cmp.Diff(test.wantHover, response); diff != "" {
				t.Errorf("response (-want +got):\n%s", diff)
			}
		})
	}
}

var completionTests = []struct {
	name     string
	text     string
	params   lsp.CompletionParams
	wantKind lsp.CompletionItemKind
}{
	{"command", "", completionParams(0, 0), lsp.CIKFunction},
	{"variable", "put $", completionParams(0, 5), lsp.CIKVariable},
	{"bad", "put [", completionParams(0, 5), 0},
}

func TestCompletion(t *testing.T) {
	f := setup(t)
	testutil.Setenv(t, "PATH", "")

	for _, test := range completionTests {
		t.Run(test.name, func(t *testing.T) {
			var items []lsp.CompletionItem
			f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(test.text))
			err := f.conn.Call(bgCtx, "textDocument/completion", test.params, &items)
			if err != nil {
				t.Errorf("got error %v", err)
			}
			if test.wantKind == 0 {
				if len(items) > 0 {
					t.Errorf("got %v items, want 0", len(items))
				}
			} else {
				if len(items) == 0 {
					t.Fatalf("got 0 items, want non-zero")
				}
				if items[0].Kind != test.wantKind {
					t.Errorf("got kind %v, want %v", items[0].Kind, test.wantKind)
				}
			}
		})
	}
}

func completeFor(t *testing.T, f *clientFixture, text string, pos lsp.Position) []lsp.CompletionItem {
	t.Helper()
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var items []lsp.CompletionItem
	err := f.conn.Call(bgCtx, "textDocument/completion", completionParams(pos.Line, pos.Character), &items)
	if err != nil {
		t.Fatalf("completion: %v", err)
	}
	return items
}

func findItem(t *testing.T, items []lsp.CompletionItem, label string) lsp.CompletionItem {
	t.Helper()
	for _, item := range items {
		if item.Label == label {
			return item
		}
	}
	t.Fatalf("no item labeled %q among %d items", label, len(items))
	return lsp.CompletionItem{}
}

func TestCompletionItemClassification(t *testing.T) {
	f := setup(t)
	testutil.Setenv(t, "PATH", "")
	items := completeFor(t, f, "", lsp.Position{Line: 0, Character: 0})

	item := findItem(t, items, "if")
	if item.Kind != lsp.CIKKeyword || item.Detail != "special form" {
		t.Errorf("if: got kind %v detail %q, want CIKKeyword \"special form\"", item.Kind, item.Detail)
	}
	item = findItem(t, items, "echo")
	if item.Kind != lsp.CIKFunction || item.Detail != "builtin function" {
		t.Errorf("echo: got kind %v detail %q, want CIKFunction \"builtin function\"", item.Kind, item.Detail)
	}
	if item.SortText == "" {
		t.Errorf("echo: got empty SortText, want non-empty")
	}
	if item.Data == nil {
		t.Errorf("echo: got nil Data, want doc reference")
	}
}

func TestCompletionExternalCommand(t *testing.T) {
	// On Windows executability is determined by the file name extension, so the
	// fake command must be named with an executable extension there.
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	dir := testutil.InTempDir(t)
	testutil.ApplyDir(testutil.Dir{
		"fakecmd" + ext: testutil.File{Perm: 0755, Content: ""},
	})
	testutil.Setenv(t, "PATH", dir)
	f := setup(t)
	items := completeFor(t, f, "fake", lsp.Position{Line: 0, Character: 4})

	item := findItem(t, items, "fakecmd"+ext)
	if item.Kind != lsp.CIKFunction || item.Detail != "external command" {
		t.Errorf("fakecmd: got kind %v detail %q, want CIKFunction \"external command\"", item.Kind, item.Detail)
	}
	if item.Data != nil {
		t.Errorf("fakecmd: got Data %v, want nil", item.Data)
	}
}

func TestCompletionArgumentFiles(t *testing.T) {
	testutil.InTempDir(t)
	testutil.ApplyDir(testutil.Dir{
		"bafile": "",
		"bardir": testutil.Dir{},
	})
	f := setup(t)
	items := completeFor(t, f, "put ba", lsp.Position{Line: 0, Character: 6})

	item := findItem(t, items, "bafile")
	if item.Kind != lsp.CIKFile {
		t.Errorf("bafile: got kind %v, want CIKFile", item.Kind)
	}
	item = findItem(t, items, "bardir"+string(os.PathSeparator))
	if item.Kind != lsp.CIKFolder || item.Detail != "directory" {
		t.Errorf("dir: got kind %v detail %q, want CIKFolder \"directory\"", item.Kind, item.Detail)
	}
}

func TestCompletionVariableNamespace(t *testing.T) {
	f := setup(t)
	testutil.Setenv(t, "PATH", "")
	items := completeFor(t, f, "put $e", lsp.Position{Line: 0, Character: 7})

	item := findItem(t, items, "e:")
	if item.Kind != lsp.CIKModule || item.Detail != "namespace" {
		t.Errorf("e:: got kind %v detail %q, want CIKModule \"namespace\"", item.Kind, item.Detail)
	}
}

func TestCompletionDocumentFunction(t *testing.T) {
	f := setup(t)
	testutil.Setenv(t, "PATH", "")
	items := completeFor(t, f, "fn foo {|a| }\nfo", lsp.Position{Line: 1, Character: 2})

	item := findItem(t, items, "foo")
	if item.Kind != lsp.CIKFunction || item.Detail != "function" {
		t.Errorf("foo: got kind %v detail %q, want CIKFunction \"function\"", item.Kind, item.Detail)
	}
}

func TestCompletionNoEmptyDocumentation(t *testing.T) {
	f := setup(t)
	testutil.Setenv(t, "PATH", "")
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(""))
	var raw json.RawMessage
	err := f.conn.Call(bgCtx, "textDocument/completion", completionParams(0, 0), &raw)
	if err != nil {
		t.Fatalf("completion: %v", err)
	}
	if strings.Contains(string(raw), `"documentation"`) {
		t.Errorf("completion items contain empty documentation field: %s", raw)
	}
}

func TestCompletionResolveCommand(t *testing.T) {
	f := setup(t)
	testutil.Setenv(t, "PATH", "")
	items := completeFor(t, f, "", lsp.Position{Line: 0, Character: 0})

	echo := findItem(t, items, "echo")
	var resolved lsp.CompletionItem
	err := f.conn.Call(bgCtx, "completionItem/resolve", echo, &resolved)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := must.OK1(doc.Source("echo"))
	if resolved.Documentation.Value != want {
		t.Errorf("got documentation %q, want %q", resolved.Documentation.Value, want)
	}
}

func TestCompletionResolveVariable(t *testing.T) {
	f := setup(t)
	items := completeFor(t, f, "put $pa", lsp.Position{Line: 0, Character: 7})

	paths := findItem(t, items, "paths")
	var resolved lsp.CompletionItem
	err := f.conn.Call(bgCtx, "completionItem/resolve", paths, &resolved)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	want := must.OK1(doc.Source("$paths"))
	if resolved.Documentation.Value != want {
		t.Errorf("got documentation %q, want %q", resolved.Documentation.Value, want)
	}
}

func TestCompletionResolveWithoutRef(t *testing.T) {
	f := setup(t)
	var resolved lsp.CompletionItem
	err := f.conn.Call(bgCtx, "completionItem/resolve", lsp.CompletionItem{Label: "x"}, &resolved)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.Documentation.Value != "" {
		t.Errorf("got documentation %q, want empty", resolved.Documentation.Value)
	}
}

func TestDefinition(t *testing.T) {
	f := setup(t)
	text := "fn foo { }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
	}, &got)
	if err != nil {
		t.Fatalf("got error %v", err)
	}
	want := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 0, Character: 3},
		End:   lsp.Position{Line: 0, Character: 6},
	}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestReferences(t *testing.T) {
	f := setup(t)
	text := "fn foo { }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got []lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/references", referenceParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		Context: lsp.ReferenceContext{IncludeDeclaration: true},
	}, &got)
	if err != nil {
		t.Fatalf("got error %v", err)
	}
	want := []lsp.Location{
		{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 3}, End: lsp.Position{Line: 0, Character: 6}}},
		{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 3}}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestDocumentSymbol(t *testing.T) {
	f := setup(t)
	text := "fn foo {|a &b=c| }\nvar bar = 1\nset bar = 2\nfor x [a] { }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got []lsp.DocumentSymbol
	err := f.conn.Call(bgCtx, "textDocument/documentSymbol", lsp.DocumentSymbolParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
	}, &got)
	if err != nil {
		t.Fatalf("got error %v", err)
	}
	wantNames := []string{"foo", "bar", "bar", "x"}
	if len(got) != len(wantNames) {
		t.Fatalf("got %d symbols, want %d: %+v", len(got), len(wantNames), got)
	}
	for i, name := range wantNames {
		if got[i].Name != name {
			t.Errorf("got[%d].Name = %q, want %q", i, got[i].Name, name)
		}
	}
	if len(got[0].Children) != 2 || got[0].Children[0].Name != "a" || got[0].Children[1].Name != "b" {
		t.Fatalf("got fn children %+v", got[0].Children)
	}
}

func TestReferencesExcludeDeclaration(t *testing.T) {
	f := setup(t)
	text := "fn foo { }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got []lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/references", referenceParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		Context: lsp.ReferenceContext{IncludeDeclaration: false},
	}, &got)
	if err != nil {
		t.Fatalf("got error %v", err)
	}
	want := []lsp.Location{
		{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 3}}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestVariableDefinitionAndReferences(t *testing.T) {
	f := setup(t)
	text := "var foo = 1\necho $foo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var def lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 6},
		},
	}, &def)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	wantDef := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 7}}}
	if diff := cmp.Diff(wantDef, def); diff != "" {
		t.Errorf("definition (-want +got):\n%s", diff)
	}
	var refs []lsp.Location
	err = f.conn.Call(bgCtx, "textDocument/references", referenceParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 6},
		},
		Context: lsp.ReferenceContext{IncludeDeclaration: true},
	}, &refs)
	if err != nil {
		t.Fatalf("references: %v", err)
	}
	if len(refs) != 2 {
		t.Fatalf("got %d refs, want 2: %+v", len(refs), refs)
	}
}

func TestVariableShadowing(t *testing.T) {
	f := setup(t)
	text := "var x = 1\nfn f { var x = 2; echo $x }\necho $x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var def lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 2, Character: 6},
		},
	}, &def)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	wantOuter := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 5}}}
	if diff := cmp.Diff(wantOuter, def); diff != "" {
		t.Fatalf("outer definition (-want +got):\n%s", diff)
	}
	err = f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 24},
		},
	}, &def)
	if err != nil {
		t.Fatalf("inner definition: %v", err)
	}
	wantInner := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 11}, End: lsp.Position{Line: 1, Character: 12}}}
	if diff := cmp.Diff(wantInner, def); diff != "" {
		t.Fatalf("inner definition (-want +got):\n%s", diff)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 2, Character: 6},
		},
		NewName: "y",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
}

func TestDidCloseRemovesDocument(t *testing.T) {
	f := setup(t)
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams("echo"))
	f.conn.Notify(bgCtx, "textDocument/didClose", lsp.DidCloseTextDocumentParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
	})
	checkDiag(t, f, lsp.PublishDiagnosticsParams{URI: testURI, Diagnostics: []lsp.Diagnostic{}})
	var resp lsp.Hover
	err := f.conn.Call(bgCtx, "textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Position:     lsp.Position{Line: 0, Character: 0},
	}, &resp)
	if err == nil || err.Error() != unknownDocument(testURI).Error() {
		t.Errorf("got %v, want %v", err, unknownDocument(testURI))
	}
}

func TestWorkspaceSymbol(t *testing.T) {
	f := setup(t)
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams("fn foo {|arg| }\nvar bar = 1\n"))
	var got []lsp.SymbolInformation
	err := f.conn.Call(bgCtx, "workspace/symbol", lsp.WorkspaceSymbolParams{Query: "a"}, &got)
	if err != nil {
		t.Fatalf("workspace/symbol: %v", err)
	}
	if len(got) < 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestRename(t *testing.T) {
	f := setup(t)
	text := "fn foo { }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var prep lsp.Range
	err := f.conn.Call(bgCtx, "textDocument/prepareRename", lsp.PrepareRenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
	}, &prep)
	if err != nil {
		t.Fatalf("prepareRename: %v", err)
	}
	if prep.Start.Line != 1 || prep.Start.Character != 0 {
		t.Fatalf("got prep %+v", prep)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		NewName: "bar",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
	for _, e := range edits {
		if e.NewText != "bar" {
			t.Errorf("got edit %+v", e)
		}
	}
}

func TestRenameFunctionVariable(t *testing.T) {
	f := setup(t)
	text := "var foo~ = { }\nset foo~ = { }\nput $foo~\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 4},
		},
		NewName: "bar",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 3 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
	for i, want := range []string{"bar~", "bar~", "$bar~"} {
		if edits[i].NewText != want {
			t.Errorf("edit[%d] = %+v, want NewText %q", i, edits[i], want)
		}
	}
}

func TestRenameLambdaParameter(t *testing.T) {
	f := setup(t)
	text := "fn external {|program| echo $program }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 16},
		},
		NewName: "prog",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
	for i, want := range []string{"prog", "$prog"} {
		if edits[i].NewText != want {
			t.Errorf("edit[%d] = %+v, want NewText %q", i, edits[i], want)
		}
	}
}

func TestRenameVariableFromUse(t *testing.T) {
	f := setup(t)
	text := "fn external {|one two| echo $one $two }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 36},
		},
		NewName: "three",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
	for i, want := range []string{"three", "$three"} {
		if edits[i].NewText != want {
			t.Errorf("edit[%d] = %+v, want NewText %q", i, edits[i], want)
		}
	}
}

func TestRenameVariableWithDollarNewName(t *testing.T) {
	f := setup(t)
	text := "fn external {|one two| echo $one $two }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 36},
		},
		NewName: "$twofew",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
	for i, want := range []string{"twofew", "$twofew"} {
		if edits[i].NewText != want {
			t.Errorf("edit[%d] = %+v, want NewText %q", i, edits[i], want)
		}
	}
}

func TestRenameNonRenamableCommand(t *testing.T) {
	f := setup(t)
	text := "echo hi\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var prep any
	err := f.conn.Call(bgCtx, "textDocument/prepareRename", lsp.PrepareRenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 0},
		},
	}, &prep)
	if err != nil {
		t.Fatalf("prepareRename: %v", err)
	}
	if prep != nil {
		t.Fatalf("got prep %#v, want nil", prep)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 0},
		},
		NewName: "print",
	}, &edit)
	if err == nil || err.Error() != (&jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: "cannot rename symbol"}).Error() {
		t.Fatalf("got err %v", err)
	}
}

func TestRenameFunctionVariableFromUse(t *testing.T) {
	f := setup(t)
	text := "var foo~ = { }\nput $foo~\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var prep lsp.Range
	err := f.conn.Call(bgCtx, "textDocument/prepareRename", lsp.PrepareRenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 5},
		},
	}, &prep)
	if err != nil {
		t.Fatalf("prepareRename: %v", err)
	}
	if prep.Start.Line != 1 || prep.Start.Character != 4 {
		t.Fatalf("got prep %+v", prep)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 5},
		},
		NewName: "bar",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
}

func TestRenameLambdaOptionParameter(t *testing.T) {
	f := setup(t)
	text := "fn f {|&opt=x| echo $opt }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 21},
		},
		NewName: "flag",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	edits := edit.Changes[testURI]
	if len(edits) != 2 {
		t.Fatalf("got %d edits: %+v", len(edits), edits)
	}
}

func TestDidChangeEmptyContentChanges(t *testing.T) {
	f := setup(t)
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams("echo"))
	f.conn.Notify(bgCtx, "textDocument/didChange", lsp.DidChangeTextDocumentParams{
		TextDocument: lsp.VersionedTextDocumentIdentifier{TextDocumentIdentifier: lsp.TextDocumentIdentifier{URI: testURI}, Version: 2},
	})
	// Server should remain responsive.
	var got lsp.Hover
	err := f.conn.Call(bgCtx, "textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Position:     lsp.Position{Line: 0, Character: 0},
	}, &got)
	if err != nil {
		t.Fatalf("hover: %v", err)
	}
}

func TestDidChangeRejectsIncremental(t *testing.T) {
	f := setup(t)
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams("echo"))
	err := f.conn.Call(bgCtx, "textDocument/didChange", lsp.DidChangeTextDocumentParams{
		TextDocument: lsp.VersionedTextDocumentIdentifier{TextDocumentIdentifier: lsp.TextDocumentIdentifier{URI: testURI}, Version: 2},
		ContentChanges: []lsp.TextDocumentContentChangeEvent{{
			Range: &lsp.Range{Start: lsp.Position{}, End: lsp.Position{}},
			Text:  "x",
		}},
	}, &struct{}{})
	if err == nil || err.Error() != (&jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: "incremental change not supported"}).Error() {
		t.Fatalf("got err %v", err)
	}
}

func TestDocumentHighlight(t *testing.T) {
	f := setup(t)
	text := "var foo = 1\necho $foo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got []lsp.DocumentHighlight
	err := f.conn.Call(bgCtx, "textDocument/documentHighlight", lsp.DocumentHighlightParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 6},
		},
	}, &got)
	if err != nil {
		t.Fatalf("documentHighlight: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d highlights: %+v", len(got), got)
	}
}

func TestShutdownRejectsRequests(t *testing.T) {
	f := setup(t)
	var shutdownResp any
	err := f.conn.Call(bgCtx, "shutdown", nil, &shutdownResp)
	if err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	err = f.conn.Call(bgCtx, "textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Position:     lsp.Position{Line: 0, Character: 0},
	}, &lsp.Hover{})
	if err == nil || err.Error() != errInvalidRequest.Error() {
		t.Errorf("got %v, want %v", err, errInvalidRequest)
	}
	err = f.conn.Notify(bgCtx, "exit", nil)
	if err != nil {
		t.Fatalf("exit: %v", err)
	}
	select {
	case <-f.conn.DisconnectNotify():
	case <-time.After(testutil.Scaled(time.Second)):
		t.Fatalf("timed out waiting for disconnect after exit")
	}
}

var jsonrpcErrorTests = []struct {
	name    string
	method  string
	params  any
	wantErr error
}{
	{"unknown method", "unknown/method", struct{}{}, errMethodNotFound},
	{"invalid request type", "textDocument/didOpen", []int{}, errInvalidParams},
	{"unknown document to hover", "textDocument/hover",
		lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}},
		unknownDocument("file://unknown")},
	{"unknown document to completion", "textDocument/completion",
		lsp.CompletionParams{
			TextDocumentPositionParams: lsp.TextDocumentPositionParams{
				TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}}},
		unknownDocument("file://unknown")},
	{"unknown document to definition", "textDocument/definition",
		lsp.DefinitionParams{
			TextDocumentPositionParams: lsp.TextDocumentPositionParams{
				TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}}},
		unknownDocument("file://unknown")},
	{"unknown document to references", "textDocument/references",
		referenceParams{
			TextDocumentPositionParams: lsp.TextDocumentPositionParams{
				TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}}},
		unknownDocument("file://unknown")},
	{"unknown document to documentSymbol", "textDocument/documentSymbol",
		lsp.DocumentSymbolParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}},
		unknownDocument("file://unknown")},
	{"unknown document to formatting", "textDocument/formatting",
		lsp.DocumentFormattingParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}},
		unknownDocument("file://unknown")},
	{"unknown document to rangeFormatting", "textDocument/rangeFormatting",
		lsp.DocumentRangeFormattingParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: "file://unknown"}},
		unknownDocument("file://unknown")},
}

func TestJSONRPCErrors(t *testing.T) {
	f := setup(t)
	for _, test := range jsonrpcErrorTests {
		t.Run(test.name, func(t *testing.T) {
			err := f.conn.Call(context.Background(), test.method, test.params, &struct{}{})
			if err.Error() != test.wantErr.Error() {
				t.Errorf("got error %v, want %v", err, test.wantErr)
			}
		})
	}
}

const testURI = "file:///foo"

func didOpenParams(text string) lsp.DidOpenTextDocumentParams {
	return lsp.DidOpenTextDocumentParams{
		TextDocument: lsp.TextDocumentItem{URI: testURI, Text: text}}
}

func didChangeParams(text string) lsp.DidChangeTextDocumentParams {
	return lsp.DidChangeTextDocumentParams{
		TextDocument: lsp.VersionedTextDocumentIdentifier{
			TextDocumentIdentifier: lsp.TextDocumentIdentifier{URI: testURI},
		},
		ContentChanges: []lsp.TextDocumentContentChangeEvent{
			{Text: text},
		}}
}

func diagParam(diags []lsp.Diagnostic) lsp.PublishDiagnosticsParams {
	return lsp.PublishDiagnosticsParams{URI: testURI, Diagnostics: diags}
}

func checkDiag(t *testing.T, f *clientFixture, want lsp.PublishDiagnosticsParams) {
	t.Helper()
	select {
	case got := <-f.diags:
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	case <-time.After(testutil.Scaled(time.Second)):
		t.Errorf("time out")
	}
}

func completionParams(line, char int) lsp.CompletionParams {
	return lsp.CompletionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: line, Character: char},
		},
	}
}

type clientFixture struct {
	conn  *jsonrpc2.Conn
	diags <-chan lsp.PublishDiagnosticsParams
}

func setup(t *testing.T) *clientFixture {
	r0, w0 := must.Pipe()
	r1, w1 := must.Pipe()

	// Run server
	done := make(chan struct{})
	go func() {
		prog.Run([3]*os.File{r0, w1, nil}, []string{"elvish", "-lsp"}, &Program{})
		close(done)
	}()
	t.Cleanup(func() { <-done })

	// Run client
	diags := make(chan lsp.PublishDiagnosticsParams, 100)
	client := client{diags}
	conn := jsonrpc2.NewConn(context.Background(),
		jsonrpc2.NewBufferedStream(transport{r1, w0}, jsonrpc2.VSCodeObjectCodec{}),
		client.handler())
	t.Cleanup(func() { conn.Close() })

	// LSP handshake
	err := conn.Call(context.Background(),
		"initialize", lsp.InitializeParams{}, &lsp.InitializeResult{})
	if err != nil {
		t.Errorf("got error %v, want nil", err)
	}
	err = conn.Notify(context.Background(), "initialized", struct{}{})
	if err != nil {
		t.Errorf("got error %v, want nil", err)
	}

	return &clientFixture{conn, diags}
}

type client struct {
	diags chan<- lsp.PublishDiagnosticsParams
}

func (c *client) handler() jsonrpc2.Handler {
	return routingHandler(&server{documents: map[lsp.DocumentURI]document{}, diagSeq: map[lsp.DocumentURI]int{}}, map[string]method{
		"textDocument/publishDiagnostics": c.publishDiagnostics,
	})
}

func (c *client) publishDiagnostics(_ context.Context, rawParams json.RawMessage) (any, error) {
	var params lsp.PublishDiagnosticsParams
	err := json.Unmarshal(rawParams, &params)
	if err != nil {
		panic(fmt.Sprintf("parse PublishDiagnosticsParams: %v", err))
	}
	c.diags <- params
	return nil, nil
}

func TestCommandOnPlainVarNotResolvable(t *testing.T) {
	f := setup(t)
	text := "var foo = 1\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var def lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
	}, &def)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	if def.URI != "" {
		t.Fatalf("got definition %+v, want no definition", def)
	}
	var refs []lsp.Location
	err = f.conn.Call(bgCtx, "textDocument/references", referenceParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		Context: lsp.ReferenceContext{IncludeDeclaration: true},
	}, &refs)
	if err != nil {
		t.Fatalf("references: %v", err)
	}
	if len(refs) != 0 {
		t.Fatalf("got refs %+v, want none", refs)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		NewName: "bar",
	}, &edit)
	if err == nil {
		t.Fatalf("got edit %+v, want error", edit)
	}
}

func TestCommandOnFunctionVarResolvable(t *testing.T) {
	f := setup(t)
	text := "var foo~ = { }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var def lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
	}, &def)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	want := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 8}}}
	if diff := cmp.Diff(want, def); diff != "" {
		t.Fatalf("definition (-want +got):\n%s", diff)
	}
}

func TestHoverShadowedVariableUsesResolvedBinding(t *testing.T) {
	f := setup(t)
	text := "var paths = 1\nfn f { var paths = 2; echo $paths }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got lsp.Hover
	err := f.conn.Call(bgCtx, "textDocument/hover", lsp.TextDocumentPositionParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Position:     lsp.Position{Line: 1, Character: 28},
	}, &got)
	if err != nil {
		t.Fatalf("hover: %v", err)
	}
	if got.Contents.Value != "" {
		t.Fatalf("got hover %+v, want empty for shadowed local", got)
	}
}

func TestFormatting(t *testing.T) {
	f := setup(t)
	text := "echo  x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	checkDiag(t, f, diagParam([]lsp.Diagnostic{}))

	var edits []lsp.TextEdit
	err := f.conn.Call(bgCtx, "textDocument/formatting", lsp.DocumentFormattingParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Options:      lsp.FormattingOptions{},
	}, &edits)
	if err != nil {
		t.Fatalf("formatting: %v", err)
	}
	want := []lsp.TextEdit{{
		Range: lsp.Range{
			Start: lsp.Position{Line: 0, Character: 0},
			End:   lsp.Position{Line: 1, Character: 0},
		},
		NewText: "echo x\n",
	}}
	if diff := cmp.Diff(want, edits); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestFormattingNoop(t *testing.T) {
	f := setup(t)
	text := "echo x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	checkDiag(t, f, diagParam([]lsp.Diagnostic{}))

	var edits []lsp.TextEdit
	err := f.conn.Call(bgCtx, "textDocument/formatting", lsp.DocumentFormattingParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
	}, &edits)
	if err != nil {
		t.Fatalf("formatting: %v", err)
	}
	if len(edits) != 0 {
		t.Fatalf("got %d edits, want 0: %+v", len(edits), edits)
	}
}

func TestFormattingParseError(t *testing.T) {
	f := setup(t)
	text := "if {\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	// Drain diagnostics published for parse error.
	select {
	case <-f.diags:
	case <-time.After(testutil.Scaled(time.Second)):
		t.Fatalf("timed out waiting for diagnostics")
	}

	var edits []lsp.TextEdit
	err := f.conn.Call(bgCtx, "textDocument/formatting", lsp.DocumentFormattingParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
	}, &edits)
	if err != nil {
		t.Fatalf("formatting: %v", err)
	}
	if len(edits) != 0 {
		t.Fatalf("got %d edits, want 0: %+v", len(edits), edits)
	}
}

func TestRangeFormatting(t *testing.T) {
	f := setup(t)
	text := "echo  x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	checkDiag(t, f, diagParam([]lsp.Diagnostic{}))

	var edits []lsp.TextEdit
	err := f.conn.Call(bgCtx, "textDocument/rangeFormatting", lsp.DocumentRangeFormattingParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Range:        lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 7}},
	}, &edits)
	if err != nil {
		t.Fatalf("rangeFormatting: %v", err)
	}
	if len(edits) != 1 {
		t.Fatalf("got %d edits, want 1: %+v", len(edits), edits)
	}
	if edits[0].NewText != "echo x\n" {
		t.Fatalf("NewText = %q", edits[0].NewText)
	}
}

func TestRangeFormattingNoopOutsideChange(t *testing.T) {
	f := setup(t)
	text := "echo  x\necho y\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	checkDiag(t, f, diagParam([]lsp.Diagnostic{}))

	var edits []lsp.TextEdit
	err := f.conn.Call(bgCtx, "textDocument/rangeFormatting", lsp.DocumentRangeFormattingParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
		Range:        lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 6}},
	}, &edits)
	if err != nil {
		t.Fatalf("rangeFormatting: %v", err)
	}
	if len(edits) != 0 {
		t.Fatalf("got %d edits, want 0: %+v", len(edits), edits)
	}
}

func TestRedefinedFunctionDefinitionUsesLatestBeforeUse(t *testing.T) {
	f := setup(t)
	text := "fn foo { echo a }\nfoo\nfn foo { echo b }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var got lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
	}, &got)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	want := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 3}, End: lsp.Position{Line: 0, Character: 6}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("(-want +got):\n%s", diff)
	}
}

func TestRedefinedFunctionRenameUsesVisibleBinding(t *testing.T) {
	f := setup(t)
	text := "fn foo { echo a }\nfoo\nfn foo { echo b }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		NewName: "bar",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	got := edit.Changes[testURI]
	want := []lsp.TextEdit{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 3}, End: lsp.Position{Line: 0, Character: 6}}, NewText: "bar"},
		{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 3}}, NewText: "bar"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("(-want +got):\n%s", diff)
	}
}

func TestNamespacedVariableDefinitionAndRename(t *testing.T) {
	f := setup(t)
	text := "var ns:foo = 1\necho $ns:foo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var def lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 7},
		},
	}, &def)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	wantDef := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 10}}}
	if diff := cmp.Diff(wantDef, def); diff != "" {
		t.Fatalf("definition (-want +got):\n%s", diff)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 7},
		},
		NewName: "ns:bar",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	wantEdits := []lsp.TextEdit{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 10}}, NewText: "ns:bar"},
		{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 12}}, NewText: "$ns:bar"},
	}
	if diff := cmp.Diff(wantEdits, edit.Changes[testURI]); diff != "" {
		t.Fatalf("rename (-want +got):\n%s", diff)
	}
}

func TestSetTmpVariableReferencesAndRename(t *testing.T) {
	f := setup(t)
	text := "var x = 1\nset x = 2\ntmp x = 3\necho $x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var refs []lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/references", referenceParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 3, Character: 6},
		},
		Context: lsp.ReferenceContext{IncludeDeclaration: true},
	}, &refs)
	if err != nil {
		t.Fatalf("references: %v", err)
	}
	if len(refs) != 4 {
		t.Fatalf("got %d refs: %+v", len(refs), refs)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 3, Character: 6},
		},
		NewName: "y",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(edit.Changes[testURI]) != 4 {
		t.Fatalf("got %d edits: %+v", len(edit.Changes[testURI]), edit.Changes[testURI])
	}
}

func TestRedefinedFunctionReferencesUseVisibleBinding(t *testing.T) {
	f := setup(t)
	text := "fn foo { echo a }\nfoo\nfn foo { echo b }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var refs []lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/references", referenceParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 0},
		},
		Context: lsp.ReferenceContext{IncludeDeclaration: true},
	}, &refs)
	if err != nil {
		t.Fatalf("references: %v", err)
	}
	want := []lsp.Location{
		{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 3}, End: lsp.Position{Line: 0, Character: 6}}},
		{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 3}}},
	}
	if diff := cmp.Diff(want, refs); diff != "" {
		t.Fatalf("(-want +got):\n%s", diff)
	}
}

func TestDestructuringVarDefinitionAndRename(t *testing.T) {
	f := setup(t)
	text := "var (a b) = [1 2]\necho $a $b\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var def lsp.Location
	err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 6},
		},
	}, &def)
	if err != nil {
		t.Fatalf("definition: %v", err)
	}
	wantDef := lsp.Location{URI: testURI, Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 5}, End: lsp.Position{Line: 0, Character: 6}}}
	if diff := cmp.Diff(wantDef, def); diff != "" {
		t.Fatalf("definition (-want +got):\n%s", diff)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 6},
		},
		NewName: "x",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	wantEdits := []lsp.TextEdit{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 5}, End: lsp.Position{Line: 0, Character: 6}}, NewText: "x"},
		{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 7}}, NewText: "$x"},
	}
	if diff := cmp.Diff(wantEdits, edit.Changes[testURI]); diff != "" {
		t.Fatalf("rename (-want +got):\n%s", diff)
	}
}

func TestRestLambdaParamDocumentSymbolAndRename(t *testing.T) {
	f := setup(t)
	text := "fn f {|@rest &opt=1| echo $rest $opt }\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	var syms []lsp.DocumentSymbol
	err := f.conn.Call(bgCtx, "textDocument/documentSymbol", lsp.DocumentSymbolParams{
		TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
	}, &syms)
	if err != nil {
		t.Fatalf("documentSymbol: %v", err)
	}
	if len(syms) != 1 || len(syms[0].Children) != 2 {
		t.Fatalf("got %+v", syms)
	}
	if syms[0].Children[0].Name != "rest" || syms[0].Children[1].Name != "opt" {
		t.Fatalf("got children %+v", syms[0].Children)
	}
	var edit lsp.WorkspaceEdit
	err = f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 0, Character: 28},
		},
		NewName: "args",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(edit.Changes[testURI]) != 2 {
		t.Fatalf("got edits %+v", edit.Changes[testURI])
	}
}

func TestSetBeforeVarResolvesToOuterBinding(t *testing.T) {
	f := setup(t)
	//     0         1         2         3
	//     0123456789012345678901234567890123456789
	text := "var x = 1\nfn f { set x = 2; var x = 3; echo $x }\necho $x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	outer := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 5}}}
	inner := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 1, Character: 22}, End: lsp.Position{Line: 1, Character: 23}}}
	for _, test := range []struct {
		name string
		pos  lsp.Position
		want lsp.Location
	}{
		{"set before var refers to outer", lsp.Position{Line: 1, Character: 11}, outer},
		{"var declaration", lsp.Position{Line: 1, Character: 22}, inner},
		{"use after var refers to var", lsp.Position{Line: 1, Character: 35}, inner},
		{"use after lambda refers to outer", lsp.Position{Line: 2, Character: 6}, outer},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got lsp.Location
			err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
				TextDocumentPositionParams: lsp.TextDocumentPositionParams{
					TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
					Position:     test.pos,
				},
			}, &got)
			if err != nil {
				t.Fatalf("definition: %v", err)
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("(-want +got):\n%s", diff)
			}
		})
	}
}

func TestForVariableScopedToLoopBody(t *testing.T) {
	f := setup(t)
	//     012345678901234567890
	text := "var x = 1\nfor x [a] { echo $x }\necho $x\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	forVar := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 1, Character: 4}, End: lsp.Position{Line: 1, Character: 5}}}
	outer := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 5}}}
	for _, test := range []struct {
		name string
		pos  lsp.Position
		want lsp.Location
	}{
		{"use in body refers to loop var", lsp.Position{Line: 1, Character: 18}, forVar},
		{"use after loop refers to outer var", lsp.Position{Line: 2, Character: 6}, outer},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got lsp.Location
			err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
				TextDocumentPositionParams: lsp.TextDocumentPositionParams{
					TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
					Position:     test.pos,
				},
			}, &got)
			if err != nil {
				t.Fatalf("definition: %v", err)
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("(-want +got):\n%s", diff)
			}
		})
	}
	var edit lsp.WorkspaceEdit
	err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
		TextDocumentPositionParams: lsp.TextDocumentPositionParams{
			TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
			Position:     lsp.Position{Line: 1, Character: 18},
		},
		NewName: "y",
	}, &edit)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if edits := edit.Changes[testURI]; len(edits) != 2 {
		t.Fatalf("got %d edits, want only loop var and body use: %+v", len(edits), edits)
	}
}

func TestInnerFnNotVisibleOutsideLambda(t *testing.T) {
	f := setup(t)
	//     0         1         2         3
	//     0123456789012345678901234567890123456789
	text := "fn foo { echo a }\nfn wrapper { fn foo { echo b }; foo }\nfoo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	outer := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 0, Character: 3}, End: lsp.Position{Line: 0, Character: 6}}}
	inner := lsp.Location{URI: testURI, Range: lsp.Range{
		Start: lsp.Position{Line: 1, Character: 16}, End: lsp.Position{Line: 1, Character: 19}}}
	for _, test := range []struct {
		name string
		pos  lsp.Position
		want lsp.Location
	}{
		{"use inside lambda refers to inner fn", lsp.Position{Line: 1, Character: 32}, inner},
		{"use outside lambda refers to outer fn", lsp.Position{Line: 2, Character: 0}, outer},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got lsp.Location
			err := f.conn.Call(bgCtx, "textDocument/definition", lsp.DefinitionParams{
				TextDocumentPositionParams: lsp.TextDocumentPositionParams{
					TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
					Position:     test.pos,
				},
			}, &got)
			if err != nil {
				t.Fatalf("definition: %v", err)
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("(-want +got):\n%s", diff)
			}
		})
	}
}

func TestRenameRejectsInvalidName(t *testing.T) {
	f := setup(t)
	text := "var foo = 1\necho $foo\n"
	f.conn.Notify(bgCtx, "textDocument/didOpen", didOpenParams(text))
	for _, newName := range []string{"foo bar", "", "&&"} {
		var edit lsp.WorkspaceEdit
		err := f.conn.Call(bgCtx, "textDocument/rename", lsp.RenameParams{
			TextDocumentPositionParams: lsp.TextDocumentPositionParams{
				TextDocument: lsp.TextDocumentIdentifier{URI: testURI},
				Position:     lsp.Position{Line: 1, Character: 6},
			},
			NewName: newName,
		}, &edit)
		if err == nil || !strings.Contains(err.Error(), "invalid variable name") {
			t.Errorf("NewName %q: got err %v, want invalid variable name error", newName, err)
		}
	}
}

func TestExitWithoutShutdownClosesConnection(t *testing.T) {
	f := setup(t)
	f.conn.Notify(bgCtx, "exit", nil)
	select {
	case <-f.conn.DisconnectNotify():
	case <-time.After(testutil.Scaled(time.Second)):
		t.Fatalf("timed out waiting for disconnect after exit without shutdown")
	}
}
