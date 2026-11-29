package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
)

type amendRemoteTarget struct {
	remote string
	url    string
}

func (r Repo) AmendMessage(hash, message string) (string, error) {
	out, err := r.Command("rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", CommandError(out, err)
	}
	if strings.TrimSpace(string(out)) != hash {
		return "", fmt.Errorf("HEAD changed; refresh history and try again")
	}
	out, err = r.Command("remote")
	if err != nil {
		return "", CommandError(out, err)
	}
	targets, err := r.amendTargets(strings.Fields(string(out)))
	if err != nil {
		return "", err
	}
	if err := r.verifyAllUnpublished(hash, targets); err != nil {
		return "", err
	}
	out, err = r.Command("rev-parse", "--verify", "HEAD")
	if err != nil || strings.TrimSpace(string(out)) != hash {
		return "", fmt.Errorf("HEAD changed; refresh history and try again")
	}
	out, err = r.commandInput(strings.NewReader(message), "commit", "--amend", "--only", "--file=-")
	if err != nil {
		return "", CommandError(out, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func (r Repo) amendTargets(remotes []string) ([]amendRemoteTarget, error) {
	var targets []amendRemoteTarget
	seen := make(map[string]bool)
	for _, remote := range remotes {
		pushOut, urlErr := r.Command("remote", "get-url", "--push", "--all", remote)
		if urlErr != nil {
			return nil, fmt.Errorf("cannot verify push URLs for remote %q: %w", remote, CommandError(pushOut, urlErr))
		}
		fetchOut, fetchErr := r.Command("remote", "get-url", "--all", remote)
		if fetchErr != nil {
			if !seen[remote] {
				seen[remote] = true
				targets = append(targets, amendRemoteTarget{remote: remote, url: remote})
			}
		} else {
			fetchURLs := nonEmptyLines(string(fetchOut))
			if len(fetchURLs) == 0 && !seen[remote] {
				seen[remote] = true
				targets = append(targets, amendRemoteTarget{remote: remote, url: remote})
			}
			for i, u := range fetchURLs {
				if seen[u] {
					continue
				}
				seen[u] = true
				target := u
				if i == 0 {
					// Keep the remote name for the primary fetch URL so per-remote
					// Git configuration (proxy, uploadpack) still applies.
					target = remote
				}
				targets = append(targets, amendRemoteTarget{remote: remote, url: target})
			}
		}
		for _, u := range nonEmptyLines(string(pushOut)) {
			if seen[u] {
				continue
			}
			seen[u] = true
			targets = append(targets, amendRemoteTarget{remote: remote, url: u})
		}
	}
	return targets, nil
}

func (r Repo) verifyAllUnpublished(hash string, targets []amendRemoteTarget) error {
	if len(targets) == 0 {
		return nil
	}
	if len(targets) == 1 {
		return r.verifyUnpublished(hash, targets[0].remote, targets[0].url)
	}
	parentCtx := r.Context
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var firstErr error
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Add(1)
		go func(t amendRemoteTarget) {
			defer wg.Done()
			repo := r
			repo.Context = ctx
			if err := repo.verifyUnpublished(hash, t.remote, t.url); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
			}
		}(target)
	}
	wg.Wait()
	return firstErr
}

func (r Repo) verifyUnpublished(hash, remote, url string) error {
	refs, err := r.CommandStdout("ls-remote", "--refs", "--heads", "--tags", url)
	if err != nil {
		return fmt.Errorf("cannot verify remote %q: %w", remote, err)
	}
	var oids []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(strings.TrimSpace(string(refs)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		oid := fields[0]
		if oid == hash {
			return fmt.Errorf("commit is already reachable from remote %q", remote)
		}
		if _, ok := seen[oid]; ok {
			continue
		}
		seen[oid] = struct{}{}
		oids = append(oids, oid)
	}
	if len(oids) == 0 {
		return nil
	}

	// Dereference tags and require every remote ref's history locally in one batch.
	var batchIn strings.Builder
	for _, oid := range oids {
		batchIn.WriteString(oid)
		batchIn.WriteString("^{commit}\n")
	}
	resolvedOut, resolveErr := r.commandInputStdout(strings.NewReader(batchIn.String()), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if resolveErr != nil {
		return fmt.Errorf("cannot verify remote %q; fetch its branches and tags first", remote)
	}
	resolvedLines := strings.Split(strings.TrimSuffix(string(resolvedOut), "\n"), "\n")
	if len(resolvedLines) != len(oids) {
		return fmt.Errorf("cannot verify remote %q; fetch its branches and tags first", remote)
	}
	commits := make([]string, 0, len(oids))
	seenCommits := make(map[string]struct{}, len(oids))
	for _, line := range resolvedLines {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != "commit" {
			return fmt.Errorf("cannot verify remote %q; fetch its branches and tags first", remote)
		}
		commit := fields[0]
		if commit == hash {
			return fmt.Errorf("commit is already reachable from remote %q", remote)
		}
		if _, ok := seenCommits[commit]; ok {
			continue
		}
		seenCommits[commit] = struct{}{}
		commits = append(commits, commit)
	}

	// Check ancestry against all remote commit tips in a single revision walk:
	// hash is excluded iff it is reachable from at least one remote tip.
	var revIn strings.Builder
	revIn.WriteString(hash)
	revIn.WriteByte('\n')
	for _, commit := range commits {
		revIn.WriteByte('^')
		revIn.WriteString(commit)
		revIn.WriteByte('\n')
	}
	out, err := r.commandInputStdout(strings.NewReader(revIn.String()), "rev-list", "--max-count=1", "--stdin")
	if err != nil {
		return fmt.Errorf("cannot verify remote %q: %w", remote, err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return fmt.Errorf("commit is already reachable from remote %q", remote)
	}
	return nil
}

func (r Repo) commandInputStdout(input io.Reader, args ...string) ([]byte, error) {
	cmd := r.gitCommand(args...)
	cmd.Stdin = input
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, CommandError(stderr.Bytes(), err)
	}
	return out, nil
}

func nonEmptyLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}
