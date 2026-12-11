package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jeffbrennan/pane/internal/git"
)

type commitEditorClosed struct {
	path string
	err  error
}

func (m model) openCommitEditor() (tea.Model, tea.Cmd) {
	path, err := m.prepareCommitEditor()
	if err != nil {
		m.message = "Editor: " + err.Error()
		return m, nil
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	args := editorArgs(editor, path, 0)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = m.repo.Root
	return m, tea.Exec(editorCommand{cmd}, func(err error) tea.Msg {
		return commitEditorClosed{path: path, err: err}
	})
}

func (m model) prepareCommitEditor() (string, error) {
	out, err := m.repo.Command("rev-parse", "--git-path", "PANE_COMMIT_EDITMSG")
	if err != nil {
		return "", git.CommandError(out, err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(m.repo.Root, path)
	}
	file, err := os.CreateTemp(filepath.Dir(path), "PANE_COMMIT_EDITMSG-*")
	if err != nil {
		return "", err
	}
	var content strings.Builder
	content.WriteString(strings.TrimRight(m.input+m.inputBody, "\n"))
	content.WriteString("\n\n# Lines starting with # are ignored. An empty message aborts.\n")
	if m.amendHash == "" {
		if m.commitAll || len(m.snapshot.Staged) == 0 {
			content.WriteString("# All changes to be committed:\n")
			seen := make(map[string]struct{}, len(m.snapshot.Staged)+len(m.snapshot.Unstaged))
			for _, change := range append(append([]git.Change(nil), m.snapshot.Staged...), m.snapshot.Unstaged...) {
				if _, ok := seen[change.Path]; ok {
					continue
				}
				seen[change.Path] = struct{}{}
				fmt.Fprintf(&content, "#   %s\n", strings.ReplaceAll(change.Path, "\n", "\\n"))
			}
		} else {
			content.WriteString("# Changes to be committed:\n")
			for _, change := range m.snapshot.Staged {
				fmt.Fprintf(&content, "#   %s\n", strings.ReplaceAll(change.Path, "\n", "\\n"))
			}
			if len(m.snapshot.Unstaged) > 0 {
				content.WriteString("#\n# Unstaged changes (not included):\n")
				for _, change := range m.snapshot.Unstaged {
					fmt.Fprintf(&content, "#   %s\n", strings.ReplaceAll(change.Path, "\n", "\\n"))
				}
			}
		}
	}
	_, err = file.WriteString(content.String())
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func cleanCommitMessage(text string) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "#") {
			lines = append(lines, strings.TrimRight(line, " \t\r"))
		}
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

func (m model) finishCommitEditor(msg commitEditorClosed) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.errorText = fmt.Sprintf("Editor: %v\nMessage retained at %s", msg.err, msg.path)
		m.errorPos = 0
		m.modal = "error"
		return m, nil
	}
	content, err := os.ReadFile(msg.path)
	if err != nil {
		m.errorText = fmt.Sprintf("Editor: %v\nMessage file: %s", err, msg.path)
		m.errorPos = 0
		m.modal = "error"
		return m, nil
	}
	message := cleanCommitMessage(string(content))
	if strings.TrimSpace(message) == "" {
		os.Remove(msg.path)
		m.modal = ""
		m.flash = "Commit message empty, aborted"
		return m, nil
	}
	m.commitEditorPath = msg.path
	return m.submitCommit(message)
}

func (m model) submitCommit(message string) (tea.Model, tea.Cmd) {
	amendHash := m.amendHash
	commitAll := m.commitAll && m.hasMixedChanges()
	postFlash := ""
	if amendHash == "" && !commitAll && len(m.snapshot.Staged) > 0 && len(m.snapshot.Unstaged) > 0 {
		postFlash = fmt.Sprintf("Committed %s staged · %d unstaged remain", countFiles(len(m.snapshot.Staged)), len(m.snapshot.Unstaged))
	}
	m.modal = ""
	m.commitAll = false
	m.busy = true
	if amendHash != "" {
		m.activeAction = "amend"
	}
	m.generation++
	repo := m.repo
	return m, func() tea.Msg {
		if amendHash != "" {
			output, err := repo.AmendMessage(amendHash, message)
			return completed{message: output, commitMessage: message, err: err}
		}
		var output string
		var err error
		if commitAll {
			output, err = repo.CommitAll(message)
		} else {
			output, err = repo.Commit(message)
		}
		return completed{message: output, commitMessage: message, postFlash: postFlash, err: err}
	}
}
