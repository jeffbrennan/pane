package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/jeffbrennan/pane/internal/git"
	"github.com/jeffbrennan/pane/internal/syntax"
)

// wrapWords wraps s at spaces where possible, falling back to wrapLine for
// words wider than width.
func wrapWords(s string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case stringWidth(line)+1+stringWidth(word) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
		for stringWidth(line) > width {
			parts := wrapLine(line, width)
			lines = append(lines, parts[:len(parts)-1]...)
			line = parts[len(parts)-1]
		}
	}
	return append(lines, line)
}

func (m model) showHelpDialog(lines []string) {
	if m.keyEditor.open {
		m.showKeyEditor(lines)
		return
	}
	if m.width < 8 || len(lines) < 6 {
		return
	}
	boxWidth := min(helpBoxWidth, m.width-2)
	entries := m.helpLines()
	visible := min(len(entries), helpVisibleRows(len(lines)))
	pos := min(m.help.selected, max(0, len(entries)-visible))
	info := ""
	if pos > 0 {
		info += "↑"
	}
	if pos+visible < len(entries) {
		info += "↓"
	}
	placeDialog(lines, m.width, dialog{
		width: boxWidth,
		title: "Keyboard shortcuts",
		info:  info,
		body:  entries[pos : pos+visible],
		hint:  keyHints(activeKeys.pair("down", "up"), "scroll", activeKeys.label("search"), "filter", activeKeys.label("help.edit-keys"), "customize", activeKeys.label("back"), "close"),
	}.render())
}

func (m model) hasMixedChanges() bool {
	return m.amendHash == "" && len(m.snapshot.Staged) > 0 && len(m.snapshot.Unstaged) > 0
}

func (m model) totalChangedFiles() int {
	seen := make(map[string]struct{}, len(m.snapshot.Staged)+len(m.snapshot.Unstaged))
	for _, c := range m.snapshot.Staged {
		seen[c.Path] = struct{}{}
	}
	for _, c := range m.snapshot.Unstaged {
		seen[c.Path] = struct{}{}
	}
	return len(seen)
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// commitScope describes which changes a commit will include.
func (m model) commitScope() string {
	if m.commitAll && m.hasMixedChanges() {
		return "all " + countFiles(m.totalChangedFiles())
	}
	if staged := len(m.snapshot.Staged); staged > 0 {
		return countFiles(staged) + " staged"
	}
	if n := len(m.snapshot.Unstaged); n > 0 {
		return "all " + countFiles(n)
	}
	return ""
}

func (m model) showCommitDialog(lines []string) {
	boxWidth := min(64, m.width-2)
	innerWidth := boxWidth - 4
	body := []string{"", renderInput(m.input, m.inputCursor, innerWidth)}
	if m.hasMixedChanges() {
		if m.commitAll {
			notice := fmt.Sprintf("All %s will be staged and committed", countFiles(m.totalChangedFiles()))
			body = append(body, m.accent()+fit(notice, innerWidth)+styleReset)
		} else {
			notice := fmt.Sprintf("%d staged · %d unstaged won't be committed", len(m.snapshot.Staged), len(m.snapshot.Unstaged))
			body = append(body, m.warning()+fit(notice, innerWidth)+styleReset)
		}
	}
	if m.inputBody != "" {
		body = append(body, styleDim+"Body preserved"+styleReset)
	}
	if m.message != "" {
		for _, line := range wrapLine(syntax.Clean(m.message), innerWidth)[:min(2, len(wrapLine(syntax.Clean(m.message), innerWidth)))] {
			body = append(body, m.danger()+line+styleReset)
		}
	}
	body = append(body, "")
	hint := keyHints("↵", "commit", "ctrl-g", "editor", "esc", "cancel")
	if m.hasMixedChanges() {
		toggleLabel := "all changes"
		if m.commitAll {
			toggleLabel = "staged only"
		}
		hint = keyHints("↵", "commit", "tab", toggleLabel, "ctrl-g", "editor", "esc", "cancel")
	}
	info := ""
	if scope := m.commitScope(); scope != "" && m.amendHash == "" {
		info = scope
	}
	title := "Commit changes"
	if m.amendHash != "" {
		title = "Edit commit message"
	}
	content := dialog{
		width: boxWidth,
		title: title,
		info:  info,
		body:  body,
		hint:  hint,
	}.render()
	room := max(0, len(lines)-2-len(content)-1)
	commits := m.recentCommits
	if room >= 1 && (m.recentCommitLoading || m.recentCommitError || commits != nil) {
		content = append(content, "")
		switch {
		case m.recentCommitLoading:
			content = append(content, styleDim+"  Loading…"+styleReset)
		case m.recentCommitError:
			content = append(content, styleDim+"  Recent commits unavailable"+styleReset)
		case len(commits) == 0:
			content = append(content, styleDim+"  No previous commits"+styleReset)
		default:
			count := min(5, len(commits), room)
			spaced := room >= 2*count-1
			twoLines := room >= 3*count-1
			for i, commit := range commits[:count] {
				metadata := git.RelativeCommitTime(commit.Date, time.Now()) + " · " + syntax.Clean(commit.Author)
				if twoLines {
					content = append(content, fit("  "+syntax.Clean(commit.Subject), boxWidth), styleDim+fit("  "+metadata, boxWidth)+styleReset)
				} else {
					metadata = fit(metadata, max(1, boxWidth/2))
					available := max(0, boxWidth-4-stringWidth(metadata))
					content = append(content, "  "+fit(syntax.Clean(commit.Subject), available)+"  "+styleDim+metadata+styleReset)
				}
				if spaced && i < count-1 {
					content = append(content, "")
				}
			}
		}
	}
	// Center the box itself; the recent commits hang below it.
	left := strings.Repeat(" ", max(0, (m.width-boxWidth)/2))
	top := 1 + max(0, (len(lines)-2-len(content))/2)
	for i, line := range content {
		if top+i < len(lines)-1 {
			lines[top+i] = left + line
		}
	}
}

// showDiscardDialog asks for confirmation before discarding changes.
func (m model) showDiscardDialog(lines []string) {
	title := "Discard hunk?"
	if m.discard.Whole {
		title = "Discard all unstaged changes in file?"
	}
	if m.discard.Change.Untracked {
		title = "Delete untracked file from disk?"
	}
	boxWidth := min(max(48, ansi.StringWidth(title)+6), m.width-2)
	placeDialog(lines, m.width, dialog{
		width:      boxWidth,
		title:      title,
		titleStyle: m.danger(),
		body:       []string{"", syntax.Clean(m.discard.Change.Path), styleDim + "This cannot be undone." + styleReset, ""},
		hint:       keyHints("y", "discard", "n/esc", "cancel"),
	}.render())
}

func (m model) showBranchDelete(lines []string) {
	title := "Delete branch " + m.branch.confirm.Name + "?"
	if m.branch.confirmForce {
		title = "Force delete branch " + m.branch.confirm.Name + "?"
	}
	boxWidth := min(max(48, ansi.StringWidth(title)+6), m.width-2)
	flag := "-d"
	if m.branch.confirmForce {
		flag = "-D"
	}
	command := "Pane runs git branch " + flag + "."
	if m.branch.leaveTo != "" {
		command = "Pane switches to " + syntax.Clean(m.branch.leaveTo) + ", then runs git branch " + flag + "."
		boxWidth = min(max(boxWidth, ansi.StringWidth(command)+4), m.width-2)
	}
	body := []string{""}
	if u := m.branch.unmerged; u != nil && m.branch.confirmForce {
		verb := "are"
		if u.count == 1 {
			verb = "is"
		}
		note := fmt.Sprintf("%s on %s %s not in %s.", commitCount(u.count), u.entry.Name, verb, u.head)
		boxWidth = min(max(boxWidth, ansi.StringWidth(note)+4), m.width-2)
		for _, line := range wrapWords(syntax.Clean(note), boxWidth-4) {
			body = append(body, line)
		}
		body = append(body, "")
	}
	for _, line := range wrapWords(command, boxWidth-4) {
		body = append(body, styleDim+line+styleReset)
	}
	body = append(body, "")
	placeDialog(lines, m.width, dialog{
		width: boxWidth, title: title, titleStyle: m.danger(), body: body,
		hint: keyHints("y", "delete", "n/esc", "cancel"),
	}.render())
}

// showPushUpstream asks how to push a branch with no upstream. The remote is
// only guessed when Git's own settings name one.
func (m model) showPushUpstream(lines []string) {
	boxWidth := min(max(48, ansi.StringWidth("Push "+m.push.branch+" and track it?")+6), m.width-2)
	title := "Push " + syntax.Clean(m.push.branch) + " and track it?"
	body := []string{""}
	command := "Pane runs git push --set-upstream " + m.push.remote + " " + m.push.branch + "."
	for _, line := range wrapWords(command, boxWidth-4) {
		body = append(body, styleDim+syntax.Clean(line)+styleReset)
	}
	body = append(body, "")
	hint := keyHints("↵", "push", "a", "always", "esc", "cancel")
	if m.push.remote == "" {
		title = "Push " + syntax.Clean(m.push.branch) + " to which remote?"
		body = []string{""}
		for i, remote := range m.push.remotes {
			body = append(body, fmt.Sprintf("  %d %s", i+1, syntax.Clean(remote)))
		}
		if len(m.push.remotes) == 0 {
			body = append(body, styleDim+"This repository has no remotes."+styleReset)
		}
		body = append(body, "")
		hint = keyHints("1/2", "choose", "esc", "cancel")
		boxWidth = min(max(48, ansi.StringWidth("Push "+m.push.branch+" to which remote?")+6), m.width-2)
	}
	placeDialog(lines, m.width, dialog{
		width: boxWidth, title: title, body: body, hint: hint,
	}.render())
}

// showRecovery renders a dialog offering to resolve a failed pull or push:
// what happened, any commits involved, and the commands pane would run.
func (m model) showRecovery(lines []string, r recovery) {
	boxWidth := min(max(60, ansi.StringWidth(r.title)+6), m.width-2)
	body := []string{""}
	for _, line := range wrapWords(syntax.Clean(r.explain), boxWidth-4) {
		body = append(body, line)
	}
	const shown = 5
	for i, commit := range r.commits {
		if i == shown {
			body = append(body, styleDim+fmt.Sprintf("  … and %d more", len(r.commits)-shown)+styleReset)
			break
		}
		body = append(body, fit("  "+syntax.Clean(commit), boxWidth-4))
	}
	body = append(body, "")
	for _, line := range wrapWords(syntax.Clean(r.command), boxWidth-4) {
		body = append(body, styleDim+line+styleReset)
	}
	body = append(body, "")
	box := dialog{width: boxWidth, title: syntax.Clean(r.title), body: body, hint: keyHints(r.hints...)}
	if r.danger {
		box.titleStyle = m.danger()
	}
	placeDialog(lines, m.width, box.render())
}

func (m model) showWorktreeDelete(lines []string) {
	title := "Remove worktree?"
	boxWidth := min(max(48, ansi.StringWidth(title)+6), m.width-2)
	body := []string{"", syntax.Clean(m.worktrees.confirm.Path), styleDim + "This cannot be undone." + styleReset, ""}
	if m.worktrees.confirmForce {
		title = "Force remove worktree?"
		note := "Uncommitted changes will be lost."
		if status := m.worktrees.status[m.worktrees.confirm.Path]; status.loaded && status.dirty > 0 {
			label := "files"
			if status.dirty == 1 {
				label = "file"
			}
			note = fmt.Sprintf("%d changed %s will be lost.", status.dirty, label)
		}
		body = []string{"", syntax.Clean(m.worktrees.confirm.Path), styleDim + note + styleReset, ""}
	}
	placeDialog(lines, m.width, dialog{
		width: boxWidth, title: title, titleStyle: m.danger(), body: body,
		hint: keyHints("y", "remove", "n/esc", "cancel"),
	}.render())
}

// errorLines wraps the error text for a dialog of inner width.
func (m model) errorLines(width int) []string {
	var content []string
	for _, line := range strings.Split(strings.TrimRight(m.errorText, "\n"), "\n") {
		content = append(content, wrapLine(syntax.Clean(line), max(1, width))...)
	}
	return content
}

// errorMaxPos is the last scroll position that still fills the error view.
func (m model) errorMaxPos() int {
	if m.width < 24 || m.height < 8 {
		return max(0, len(m.errorLines(m.width))-1)
	}
	return max(0, len(m.errorLines(min(100, m.width-2)-4))-max(1, m.height-6))
}

// blockedByChanges recognizes Git refusing a switch, pull, or merge because of
// uncommitted changes, which the changes view can stash or commit.
func blockedByChanges(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "commit your changes or stash them") || strings.Contains(text, "commit or stash changes")
}

func (m model) errorHint() string {
	if blockedByChanges(m.errorText) {
		return keyHints(activeKeys.pair("down", "up"), "scroll", activeKeys.label("open"), "show changes", activeKeys.label("back"), "dismiss")
	}
	return keyHints(activeKeys.pair("down", "up"), "scroll", activeKeys.pair("open", "back"), "dismiss")
}

func (m model) showErrorDialog(lines []string) {
	boxWidth := min(100, m.width-2)
	content := m.errorLines(boxWidth - 4)
	visible := min(len(content), max(1, len(lines)-6))
	start := min(m.errorPos, max(0, len(content)-visible))
	info := ""
	if start > 0 {
		info += "↑"
	}
	if start+visible < len(content) {
		info += "↓"
	}
	placeDialog(lines, m.width, dialog{
		width:      boxWidth,
		title:      "Git error",
		titleStyle: m.danger(),
		info:       info,
		body:       content[start : start+visible],
		hint:       m.errorHint(),
	}.render())
}
