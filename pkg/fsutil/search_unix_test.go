//go:build unix

package fsutil

import (
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"src.elv.sh/pkg/testutil"
)

func TestEachExternal(t *testing.T) {
	binPath := testutil.InTempDir(t)

	testutil.Setenv(t, "PATH", "/foo:"+binPath+":/bar")

	testutil.ApplyDir(testutil.Dir{
		"dir":  testutil.Dir{},
		"file": "",
		"cmdx": "#!/bin/sh",
		"cmd1": testutil.File{Perm: 0755, Content: "#!/bin/sh"},
		"cmd2": testutil.File{Perm: 0755, Content: "#!/bin/sh"},
		"cmd3": testutil.File{Perm: 0755, Content: ""},
	})

	wantCmds := []string{"cmd1", "cmd2", "cmd3"}
	gotCmds := []string{}
	EachExternal(func(cmd string) { gotCmds = append(gotCmds, cmd) })

	sort.Strings(gotCmds)
	if !reflect.DeepEqual(wantCmds, gotCmds) {
		t.Errorf("EachExternal want %q got %q", wantCmds, gotCmds)
	}
}

// EachExternal caches the scan for a short time: a command created within the
// cache's lifetime is not seen until the cache expires or $PATH changes.
func TestEachExternalCache(t *testing.T) {
	binPath := testutil.InTempDir(t)

	testutil.Setenv(t, "PATH", binPath)

	gotCmds := []string{}
	EachExternal(func(cmd string) { gotCmds = append(gotCmds, cmd) })
	if len(gotCmds) != 0 {
		t.Errorf("expected no commands, got %q", gotCmds)
	}

	testutil.ApplyDir(testutil.Dir{
		"cmd1": testutil.File{Perm: 0755, Content: "#!/bin/sh"},
	})

	gotCmds = nil
	EachExternal(func(cmd string) { gotCmds = append(gotCmds, cmd) })
	if len(gotCmds) != 0 {
		t.Errorf("cache should hide new command within TTL, got %q", gotCmds)
	}

	now := timeNow()
	testutil.Set(t, &timeNow, func() time.Time {
		return now.Add(externalCacheTTL + time.Second)
	})

	gotCmds = nil
	EachExternal(func(cmd string) { gotCmds = append(gotCmds, cmd) })
	if !reflect.DeepEqual([]string{"cmd1"}, gotCmds) {
		t.Errorf("cache should expire after TTL, want [cmd1], got %q", gotCmds)
	}

	testutil.Setenv(t, "PATH", binPath+string(filepath.ListSeparator)+binPath)

	gotCmds = nil
	EachExternal(func(cmd string) { gotCmds = append(gotCmds, cmd) })
	if !reflect.DeepEqual([]string{"cmd1", "cmd1"}, gotCmds) {
		t.Errorf("$PATH change should invalidate cache, want [cmd1 cmd1], got %q", gotCmds)
	}
}
