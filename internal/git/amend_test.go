package git

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func initBareRemote(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "remote with spaces.git")
	if out, err := exec.Command("git", "init", "--bare", path).CombinedOutput(); err != nil {
		t.Fatalf("init bare remote: %s: %v", out, err)
	}
	return path
}

func headHash(t *testing.T, r Repo) string {
	t.Helper()
	out, err := r.Command("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestAmendMessageBatchesRemoteChecks(t *testing.T) {
	r := testRepo(t)
	remote := initBareRemote(t)
	if _, err := r.Action("remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}

	commitFile(t, r, "a.txt", "1\n", "first")
	first := headHash(t, r)
	commitFile(t, r, "a.txt", "2\n", "second")
	second := headHash(t, r)

	// Populate the remote with many branches and annotated tags.
	for i := 0; i < 30; i++ {
		branch := fmt.Sprintf("refs/heads/branch-%02d", i)
		if _, err := r.Command("update-ref", branch, second); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Command("tag", "-a", "v1.0", "-m", "release", first); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Action("push", "origin", "--all"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Action("push", "origin", "--tags"); err != nil {
		t.Fatal(err)
	}

	// Create a local unpublished commit on top of second.
	commitFile(t, r, "a.txt", "3\n", "local")
	local := headHash(t, r)

	var mu sync.Mutex
	var commands []string
	r.CommandHook = func(args []string) {
		mu.Lock()
		commands = append(commands, strings.Join(args, " "))
		mu.Unlock()
	}

	if _, err := r.AmendMessage(local, "local amended"); err != nil {
		t.Fatalf("amend unpublished commit: %v", err)
	}

	var lsRemoteCount int
	for _, cmd := range commands {
		if strings.HasPrefix(cmd, "ls-remote ") {
			lsRemoteCount++
		}
	}
	if lsRemoteCount != 1 {
		t.Fatalf("expected 1 ls-remote call when fetch and push URLs match, got %d (%v)", lsRemoteCount, commands)
	}
	if len(commands) > 12 {
		t.Fatalf("expected O(1) git commands across 30+ remote refs, got %d: %v", len(commands), commands)
	}
}

func TestAmendMessageRejectsAncestorAnnotatedTagUnfetchedAndPushURL(t *testing.T) {
	r := testRepo(t)
	remote := initBareRemote(t)
	if _, err := r.Action("remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}

	commitFile(t, r, "a.txt", "1\n", "first")
	first := headHash(t, r)
	commitFile(t, r, "a.txt", "2\n", "second")
	if _, err := r.Action("push", "origin", "HEAD:refs/heads/main"); err != nil {
		t.Fatal(err)
	}

	// Reset HEAD back to first (strict ancestor of origin/main) and ensure amend rejects it.
	if _, err := r.Command("checkout", "--detach", first); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AmendMessage(first, "nope"); err == nil || !strings.Contains(err.Error(), "already reachable") {
		t.Fatalf("ancestor of remote branch not rejected: %v", err)
	}

	// Create a new local branch, tag it with an annotated tag on a second remote,
	// and ensure the annotated tag dereference catches it.
	if _, err := r.Command("checkout", "-B", "feature"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r, "b.txt", "tag\n", "tagged commit")
	tagged := headHash(t, r)
	if _, err := r.Command("tag", "-a", "ann-tag", "-m", "annotated", tagged); err != nil {
		t.Fatal(err)
	}
	tagRemote := initBareRemote(t)
	if _, err := r.Action("remote", "add", "tags", tagRemote); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Action("push", "tags", "refs/tags/ann-tag"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AmendMessage(tagged, "nope"); err == nil || !strings.Contains(err.Error(), "already reachable") {
		t.Fatalf("commit pointed to by remote annotated tag not rejected: %v", err)
	}

	// Remove the tag remote and test a distinct push URL.
	if _, err := r.Action("remote", "remove", "tags"); err != nil {
		t.Fatal(err)
	}
	pushOnlyRemote := initBareRemote(t)
	if _, err := r.Action("remote", "set-url", "--push", "origin", pushOnlyRemote); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Action("push", pushOnlyRemote, "HEAD:refs/heads/pushed"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AmendMessage(tagged, "nope"); err == nil || !strings.Contains(err.Error(), "already reachable") {
		t.Fatalf("commit pushed to distinct push URL not rejected: %v", err)
	}

	// Push an unfetched commit from another clone to origin and ensure amend fails closed.
	other := testRepo(t)
	if _, err := other.Action("remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}
	commitFile(t, other, "other.txt", "unfetched\n", "other commit")
	if _, err := other.Action("push", "origin", "HEAD:refs/heads/unfetched"); err != nil {
		t.Fatal(err)
	}
	// Create a fresh local commit that isn't on pushOnlyRemote.
	commitFile(t, r, "c.txt", "fresh\n", "fresh local")
	fresh := headHash(t, r)
	if _, err := r.AmendMessage(fresh, "nope"); err == nil || !strings.Contains(err.Error(), "fetch its branches and tags first") {
		t.Fatalf("unfetched remote ref did not fail closed: %v", err)
	}
}
