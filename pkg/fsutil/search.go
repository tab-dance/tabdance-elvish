package fsutil

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"src.elv.sh/pkg/env"
)

// DontSearch determines whether the path to an external command should be
// taken literally and not searched.
func DontSearch(exe string) bool {
	// TODO: Remove ".." after implicit cd is removed.
	return exe == ".." || strings.ContainsRune(exe, filepath.Separator) ||
		strings.ContainsRune(exe, '/')
}

// IsExecutable returns whether the FileInfo refers to an executable file.
//
// This is determined by permission bits on Unix, and by file name on Windows.
func IsExecutable(stat os.FileInfo) bool {
	return isExecutable(stat)
}

// EachExternal calls f for each executable file found while scanning the directories of $E:PATH.
//
// NOTE: EachExternal may generate the same command multiple times; once for each time it appears in
// $E:PATH. That is, no deduplication of the files found by scanning $E:PATH is performed.
//
// The scan result is cached for a short time, and until $E:PATH changes: the
// common caller is tab completion, which would otherwise stat every file in
// every PATH directory on every invocation. A command installed or made
// executable during that window is not offered until the cache refreshes.
func EachExternal(f func(string)) {
	for _, cmd := range externalCommands() {
		f(cmd)
	}
}

// externalCacheTTL is how long a $PATH directory scan stays valid. It is short
// enough that newly installed commands appear on the next completion attempt
// after a pause, and long enough that repeated invocations within one burst
// share a scan.
var externalCacheTTL = 2 * time.Second

// timeNow can be replaced in tests to control cache expiry.
var timeNow = time.Now

var (
	externalCacheMu    sync.Mutex
	externalCacheInit  bool
	externalCacheCmds  []string
	externalCachePath  string
	externalCacheStamp time.Time
)

func externalCommands() []string {
	externalCacheMu.Lock()
	defer externalCacheMu.Unlock()
	path := os.Getenv(env.PATH)
	now := timeNow()
	if !externalCacheInit || externalCachePath != path ||
		now.Sub(externalCacheStamp) > externalCacheTTL {
		externalCacheCmds = scanExternal(path)
		externalCachePath = path
		externalCacheStamp = now
		externalCacheInit = true
	}
	return externalCacheCmds
}

func scanExternal(path string) []string {
	var cmds []string
	for _, dir := range filepath.SplitList(path) {
		files, err := os.ReadDir(dir)
		if err != nil {
			// In practice this rarely happens. There isn't much we can reasonably do when it does
			// happen other than silently ignore the invalid directory.
			continue
		}
		for _, file := range files {
			stat, err := file.Info()
			if err == nil && IsExecutable(stat) {
				cmds = append(cmds, stat.Name())
			}
		}
	}
	return cmds
}
