package edit

import (
	"os"
	"os/exec"
	"strings"
	"sync"

	"src.elv.sh/pkg/cli"
	"src.elv.sh/pkg/edit/highlight"
	"src.elv.sh/pkg/eval"
	"src.elv.sh/pkg/fsutil"
	"src.elv.sh/pkg/parse"
	"src.elv.sh/pkg/ui"
)

func initHighlighter(appSpec *cli.AppSpec, ed *Editor, ev *eval.Evaler, nb eval.NsBuilder) {
	hl := highlight.NewHighlighter(highlight.Config{
		Check: func(t parse.Tree) (string, []*eval.CompilationError) {
			autofixes, err := ev.CheckTree(t, nil)
			autofix := strings.Join(autofixes, "; ")
			ed.autofix.Store(autofix)
			return autofix, eval.UnpackCompilationErrors(err)
		},
		HasCommand: func(cmd string) bool { return hasCommand(ev, cmd) },
		AutofixTip: func(autofix string) ui.Text {
			return bindingTips(ed.ns, "insert:binding",
				bindingTip("autofix: "+autofix, "apply-autofix"),
				bindingTip("autofix first", "smart-enter", "completion:smart-start"))
		},
	})
	appSpec.Highlighter = hl
	ed.applyAutofix = func() {
		code := ed.autofix.Load().(string)
		if code == "" {
			return
		}
		// TODO: Check errors.
		//
		// For now, the autofix snippets are simple enough that we know they'll
		// always succeed.
		ev.Eval(parse.Source{Name: "[autofix]", Code: code}, eval.EvalCfg{})
		hl.InvalidateCache()
	}
	nb.AddGoFn("apply-autofix", ed.applyAutofix)
}

func hasCommand(ev *eval.Evaler, cmd string) bool {
	if eval.IsBuiltinSpecial[cmd] {
		return true
	}
	if fsutil.DontSearch(cmd) {
		return isDirOrExecutable(cmd) || hasExternalCommand(cmd)
	}

	sigil, qname := eval.SplitSigil(cmd)
	if sigil != "" {
		// The @ sign is only valid when referring to external commands.
		return hasExternalCommand(cmd)
	}

	first, rest := eval.SplitQName(qname)
	switch {
	case rest == "":
		// Unqualified name; try builtin and global.
		if hasFn(ev.Builtin(), first) || hasGlobalFn(ev, first) {
			return true
		}
	case first == "e:":
		return hasExternalCommand(rest)
	default:
		// Qualified name. Find the top-level module first.
		if hasQualifiedFn(ev, first, rest) {
			return true
		}
	}

	// If all failed, it can still be an external command.
	return hasExternalCommand(cmd)
}

func hasQualifiedFn(ev *eval.Evaler, firstNs string, rest string) bool {
	if rest == "" {
		return false
	}
	modVar := ev.GlobalVar(firstNs)
	var modVal any
	var ok bool
	if modVar == nil {
		modVal, ok = ev.Builtin().Index(firstNs)
		if !ok {
			return false
		}
	} else {
		modVal = modVar.Get()
	}
	mod, ok := modVal.(*eval.Ns)
	if !ok {
		return false
	}
	segs := eval.SplitQNameSegs(rest)
	for _, seg := range segs[:len(segs)-1] {
		modVal, ok = mod.Index(seg)
		if !ok {
			return false
		}
		mod, ok = modVal.(*eval.Ns)
		if !ok {
			return false
		}
	}
	return hasFn(mod, segs[len(segs)-1])
}

func hasFn(ns *eval.Ns, name string) bool {
	fnVar, ok := ns.Index(name + eval.FnSuffix)
	if !ok {
		return false
	}
	_, ok = fnVar.(eval.Callable)
	return ok
}

// hasGlobalFn is like hasFn for the default global namespace, using the
// locked point lookup of GlobalVar instead of cloning the whole namespace.
func hasGlobalFn(ev *eval.Evaler, name string) bool {
	fnVar := ev.GlobalVar(name + eval.FnSuffix)
	if fnVar == nil {
		return false
	}
	_, ok := fnVar.Get().(eval.Callable)
	return ok
}

func isDirOrExecutable(fname string) bool {
	stat, err := os.Stat(fname)
	return err == nil && (stat.IsDir() || fsutil.IsExecutable(stat))
}

func hasExternalCommand(cmd string) bool {
	return lookupCommandCache(cmd, func() bool {
		_, err := exec.LookPath(cmd)
		return err == nil
	})
}

// lookupCommandCache memoizes the result of hasExternalCommand. Executability
// of a $PATH-searched command only depends on the name, $PATH, and rare
// filesystem changes, but the highlighter re-runs the check for every command
// word in the buffer after every keystroke, where an uncached check costs one
// stat syscall per PATH entry. Entries are dropped when $PATH changes; a
// stale entry after an executable was added or removed only mis-colors the
// command, like a shell's command hash going stale, and a restart clears it.
// isDirOrExecutable is deliberately not cached: it resolves relative names
// against the current directory, which can change mid-session.
var (
	commandCacheMu   sync.Mutex
	commandCache     = make(map[string]bool)
	commandCachePath string
)

func lookupCommandCache(key string, miss func() bool) bool {
	commandCacheMu.Lock()
	defer commandCacheMu.Unlock()
	path := os.Getenv("PATH")
	if commandCachePath != path {
		commandCachePath = path
		commandCache = make(map[string]bool)
	}
	if ok, found := commandCache[key]; found {
		return ok
	}
	ok := miss()
	commandCache[key] = ok
	return ok
}
