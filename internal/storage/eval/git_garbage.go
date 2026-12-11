package eval

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/boundedexec"
	"github.com/Git-on-my-level/hostctl/internal/vcs/gittool"
)

// git_object_garbage passes only for a file Git itself reports as garbage in
// a repository's object pack directory: an aborted repack's or fetch's temp
// pack, index or reverse index. hostctl does not decide what is garbage; it
// asks Git, the authority for its own object store, and matches exact paths.

const (
	gitGarbageTimeout     = 10 * time.Second
	gitGarbageOutputLimit = 4 << 20
)

// The diagnostics `git count-objects -v` prints, one per garbage file. Every
// one is counted in its `garbage:` total; any other line is unrecognised.
var gitGarbageDiagnostics = []string{
	"warning: garbage found: ",
	"warning: no corresponding .idx: ",
	"warning: no corresponding .pack: ",
	"warning: no corresponding .idx or .pack: ",
}

type gitGarbageCacheKey struct{}

// gitGarbageCache shares one Git answer per object store across a single
// evaluation pass. Apply rechecks carry no cache and always ask Git again.
type gitGarbageCache struct {
	mu      sync.Mutex
	answers map[string]gitGarbageAnswer
}

type gitGarbageAnswer struct {
	paths map[string]bool
	err   error
}

func withGitGarbageCache(ctx context.Context) context.Context {
	if _, ok := ctx.Value(gitGarbageCacheKey{}).(*gitGarbageCache); ok {
		return ctx
	}
	return context.WithValue(ctx, gitGarbageCacheKey{}, &gitGarbageCache{answers: map[string]gitGarbageAnswer{}})
}

func evaluateGitObjectGarbage(ctx context.Context, path string) (bool, string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false, "candidate path is not canonical", nil
	}
	pack := filepath.Dir(path)
	objects := filepath.Dir(pack)
	gitDir := filepath.Dir(objects)
	if filepath.Base(pack) != "pack" || filepath.Base(objects) != "objects" || gitDir == objects {
		return false, "candidate is not directly inside an objects/pack directory", nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "candidate vanished", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("inspect candidate: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, "candidate is not a regular file", nil
	}
	// Git reports paths under the object store it opened. A symlinked
	// component would let a matching report name a different file.
	for _, dir := range []string{pack, objects, gitDir} {
		dirInfo, err := os.Lstat(dir)
		if err != nil {
			return false, "", fmt.Errorf("inspect %s: %w", dir, err)
		}
		if dirInfo.Mode()&fs.ModeSymlink != 0 || !dirInfo.IsDir() {
			return false, dir + " is not a real directory", nil
		}
	}
	paths, err := gitGarbage(ctx, gitDir)
	if err != nil {
		return false, "", err
	}
	if !paths[path] {
		return false, "git does not report the candidate as object-store garbage", nil
	}
	return true, "git reports object-store garbage", nil
}

func gitGarbage(ctx context.Context, gitDir string) (map[string]bool, error) {
	cache, _ := ctx.Value(gitGarbageCacheKey{}).(*gitGarbageCache)
	if cache == nil {
		return askGitGarbage(ctx, gitDir)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if answer, ok := cache.answers[gitDir]; ok {
		return answer.paths, answer.err
	}
	paths, err := askGitGarbage(ctx, gitDir)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		cache.answers[gitDir] = gitGarbageAnswer{paths, err}
	}
	return paths, err
}

func askGitGarbage(ctx context.Context, gitDir string) (map[string]bool, error) {
	stdout, stderr, err := boundedexec.RunSeparate(ctx, gitDir, gittool.ReadEnv(), gitGarbageTimeout, gitGarbageOutputLimit, gittool.Path,
		gittool.ReadArgs("--no-optional-locks", "--git-dir="+gitDir, "count-objects", "-v")...)
	if err != nil {
		return nil, fmt.Errorf("git count-objects: %w", explainBoundError("git probe", err))
	}
	return parseGitGarbage(gitDir, stdout, stderr)
}

// parseGitGarbage fails closed: an unrecognised diagnostic, a path outside
// this store's pack directory, or a listing that disagrees with Git's own
// garbage total means the answer is not understood, so no candidate passes.
func parseGitGarbage(gitDir string, stdout, stderr []byte) (map[string]bool, error) {
	total := -1
	for _, line := range strings.Split(strings.TrimRight(string(stdout), "\n"), "\n") {
		if value, ok := strings.CutPrefix(line, "garbage: "); ok {
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("git count-objects reported an unreadable garbage total %q", value)
			}
			total = n
		}
	}
	if total < 0 {
		return nil, errors.New("git count-objects reported no garbage total")
	}
	pack := filepath.Join(gitDir, "objects", "pack")
	paths := map[string]bool{}
	listed := 0
	scanner := bufio.NewScanner(bytes.NewReader(stderr))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		reported := ""
		for _, prefix := range gitGarbageDiagnostics {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				reported = rest
				break
			}
		}
		if reported == "" {
			return nil, fmt.Errorf("git count-objects printed an unrecognised diagnostic")
		}
		if !filepath.IsAbs(reported) || filepath.Clean(reported) != reported || filepath.Dir(reported) != pack {
			return nil, fmt.Errorf("git count-objects reported garbage outside %s", pack)
		}
		listed++
		paths[reported] = true
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read git count-objects diagnostics: %w", err)
	}
	if listed != total {
		return nil, fmt.Errorf("git count-objects listed %d garbage files but reported %d", listed, total)
	}
	return paths, nil
}
