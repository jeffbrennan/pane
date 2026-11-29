package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jeffbrennan/pane/internal/git"
	"github.com/jeffbrennan/pane/internal/syntax"
)

type historyState struct {
	commitContext                  context.Context
	commitCancel                   context.CancelFunc
	streamPaths                    []string
	streamError                    string
	streamLoaded, streamGutter     int
	streamActive, streamEndPending bool
	stream                         *git.HistoryStream
	commits                        []git.CommitInfo
	statsCache                     map[string]git.CommitInfo
	mergeCounts                    map[string]int
	mergeCountsFetching            bool
	// reselect lists the selected commit and those above it, newest last, so
	// a reload can land on the same commit or the nearest one still shown.
	reselect                          []string
	reselectRow                       int
	changes                           []git.Change
	rows                              []row
	viewedFiles, totalFiles           int
	gutterWidth                       int
	list                              listState
	pos, horizontal, viewTop, request int
	stashCount                        int
	path                              string
	since                             string
	author                            string
	authorPatterns                    []string
	loading, stale, more, fetching    bool
	commitLoadingVisible              bool
	statsFetching                     bool
	directCommit                      bool
	current                           git.CommitInfo
	meta                              git.CommitInfo
	moved                             *movedIndex
	headerCollapsed, bodyExpanded     bool
	positions                         map[string]commitPosition
	pendingPosition                   *commitPosition
	pendingStep                       int
	visualActive                      bool
	visualAnchor                      int
	expandedDeleted                   map[string]bool
	jumps                             []jumpLocation
	jumpIndex                         int
}

func (m *model) startCommitLoad() git.Repo {
	if m.history.commitCancel != nil {
		m.history.commitCancel()
	}
	m.history.commitContext, m.history.commitCancel = context.WithCancel(context.Background())
	return m.commitRepository()
}

func (m model) commitRepository() git.Repo {
	repo := m.repo
	repo.Context = m.history.commitContext
	return repo
}

func (m *model) cancelCommitLoad() {
	if m.history.commitCancel != nil {
		m.history.commitCancel()
		m.history.commitCancel = nil
		m.history.commitContext = nil
	}
	m.history.streamActive = false
}

func (m *model) appendCommitChanges(changes []git.Change, done bool) {
	if len(changes) == 0 {
		return
	}
	seeded := *m
	if m.screen == "base" {
		seeded.contextCommit, seeded.contextBase = m.base.hash, true
		seeded.viewIdentity = "base:" + m.base.hash + ":" + m.base.revision
	} else {
		seeded.contextCommit, seeded.contextBase = m.history.current.Hash, false
		seeded.viewIdentity = "commit:" + m.history.current.Hash
	}
	seeded.staged = false
	seeded.collapseGenerated(changes)
	seeded.seedViewedCollapse(changes)
	m.collapsedFiles, m.generatedHandled = seeded.collapsedFiles, seeded.generatedHandled
	if m.screen == "commit" {
		if m.history.moved == nil {
			m.history.moved = newMovedIndex()
		}
		m.history.moved.addChanges(changes)
	}
	width := m.history.streamGutter
	if width == 0 && !done {
		width = 4
		// On very large commits a late wide gutter can force a second build
		// of hundreds of thousands of wrapped rows.
		if len(m.history.streamPaths) >= 5000 {
			width = 5
		}
	}
	for _, c := range changes {
		width = max(width, lineNumberWidth(strings.Split(c.Diff, "\n")))
	}
	previousWidth := m.history.streamGutter
	m.history.streamGutter = width
	m.history.changes = append(m.history.changes, changes...)
	if len(m.history.rows) == 0 || width > previousWidth {
		m.rebuildCommit()
		return
	}
	view := m.commitModel()
	changes = view.applySyntaxDemand(git.Context{Commit: view.contextCommit, Staged: view.staged, Base: view.contextBase}, changes)
	if len(view.contextFiles) == 0 && len(view.collapsedFiles) == 0 {
		parts := make([][]row, len(changes))
		parallelEach(len(changes), func(i int) {
			parts[i] = changeRows(changes[i], true, view.diffContentWidth(), view.wrap, view.expandedDeleted[changes[i].Path], false, width, view.shortPaths)
		})
		total := 0
		for _, part := range parts {
			total += len(part)
		}
		if cap(m.history.rows) >= 100000 && len(m.history.rows)+total > cap(m.history.rows) {
			runtime.GC()
		}
		rows := m.history.rows
		required := len(rows) + total
		if required > cap(rows) && len(m.history.streamPaths) >= 5000 && m.history.streamLoaded >= 500 {
			estimate := int(min(int64(2000000), int64(required)*int64(len(m.history.streamPaths))/int64(m.history.streamLoaded)))
			estimate = min(estimate, required*4)
			if estimate > required+required/4 {
				grown := make([]row, len(rows), estimate)
				copy(grown, rows)
				rows = grown
			}
		}
		rows = slices.Grow(rows, total)
		header := rows[len(rows)-1].headerRow()
		if rows[len(rows)-1].kind == 'f' {
			header = len(rows)
		}
		for _, part := range parts {
			for i := range part {
				if part[i].kind == 'f' {
					header = len(rows) + i + 1
				} else {
					part[i].setHeaderRow(header)
				}
			}
			viewed, total := viewedCountRows(part)
			m.history.viewedFiles += viewed
			m.history.totalFiles += total
			rows = append(rows, part...)
		}
		m.history.rows = rows
		return
	}
	part, _ := buildRowsDisplayCollapsed(changes, view.diffContentWidth(), view.wrap, view.expandedDeleted, width, view.shortPaths, view.collapsedPaths(changes))
	view.applyViewed(part, changes)
	part = view.localContextRows(part, changes)
	part = view.foldContextFiles(part)
	if len(part) == 0 {
		return
	}
	rows := m.history.rows
	last := rows[len(rows)-1]
	header := last.headerRow()
	if last.kind == 'f' {
		header = len(rows)
	}
	separator := row{path: changes[0].Path, lineIndex: -2, kind: 's'}
	separator.setHeaderRow(header)
	rows = append(rows, separator)
	offset := len(rows)
	for i := range part {
		if header := part[i].headerRow(); header > 0 {
			part[i].setHeaderRow(header + offset)
		}
	}
	viewed, total := viewedCountRows(part)
	m.history.viewedFiles += viewed
	m.history.totalFiles += total
	m.history.rows = append(rows, part...)
}

type historyLoaded struct {
	commits     []git.CommitInfo
	err         error
	request     int
	skip, limit int
	stashCount  int
}
type commitLoadingDelay struct{ request int }

type commitStreamLoaded struct {
	chunk   git.CommitChunk
	stream  <-chan git.CommitChunk
	request int
}

func startCommitStream(repo git.Repo, hash string, request, height int) tea.Cmd {
	return startStream(repo, hash, request, height, repo.StreamCommit)
}

func startBaseStream(repo git.Repo, hash string, request, height int) tea.Cmd {
	return startStream(repo, hash, request, height, repo.StreamBase)
}

func startStream(repo git.Repo, hash string, request, height int, open func(context.Context, string, int) <-chan git.CommitChunk) tea.Cmd {
	return func() tea.Msg {
		ctx := repo.Context
		if ctx == nil {
			ctx = context.Background()
		}
		stream := open(ctx, hash, max(height, git.StartupSyntaxLines))
		return waitCommitStream(stream, request)()
	}
}

func waitCommitStream(stream <-chan git.CommitChunk, request int) tea.Cmd {
	return func() tea.Msg {
		chunk, ok := <-stream
		if !ok {
			chunk = git.CommitChunk{Done: true, Err: fmt.Errorf("commit stream ended unexpectedly")}
		}
		return commitStreamLoaded{chunk: chunk, stream: stream, request: request}
	}
}

func commitLoadingTimer(request int) tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg {
		return commitLoadingDelay{request: request}
	})
}

type historyStatsLoaded struct {
	commits []git.CommitInfo
	hashes  []string
	err     error
	request int
}

const (
	historyStatsLookahead = 5
	historyStatsCacheSize = 20
)

func (m *model) cacheHistoryStats() {
	cache := make(map[string]git.CommitInfo)
	for _, c := range m.history.commits[:min(len(m.history.commits), historyStatsCacheSize)] {
		if c.StatsLoaded {
			cache[c.Hash] = c
		}
	}
	m.history.statsCache = cache
}

func (m model) openHistory() (tea.Model, tea.Cmd) {
	m.screen = "history"
	m.history.path = ""
	m.fileHistoryReturn = nil
	m.pickerReturn, m.pickerBackToHistory = false, false
	m.history.commits = nil
	m.history.list = listState{}
	m.history.reselect = nil
	m.pending = ""
	m, cmd := m.reloadHistory()
	return m, tea.Batch(cmd, m.loadWorktreeHeads())
}

func (m model) reloadHistory() (model, tea.Cmd) {
	m.history.stream.Close()
	m.history.loading = true
	m.history.stale = false
	m.history.fetching = false
	m.history.statsFetching = false
	m.history.mergeCountsFetching = false
	m.history.request++
	if prefetch := m.prefetch; prefetch != nil && m.history.path == "" {
		m.prefetch = nil
		m.history.stream = prefetch.stream
		return m, prefetch.loadHistory(m.history.request)
	}
	m.history.stream = git.NewHistoryStream(m.repo, m.history.path, m.history.since).WithAuthors(m.history.authorPatterns...)
	return m, m.fetchHistory(0, max(git.HistoryPage, len(m.history.commits)))
}

type worktreeHeadsLoaded struct {
	heads   map[string]string
	request int
}

// loadWorktreeHeads decorates history commits that are checked out elsewhere.
func (m model) loadWorktreeHeads() tea.Cmd {
	m.worktreeHeadRequest++
	repo, request := m.repo, m.worktreeHeadRequest
	return func() tea.Msg {
		entries, err := repo.Worktrees()
		if err != nil {
			return worktreeHeadsLoaded{request: request}
		}
		heads := make(map[string]string, len(entries))
		root := repo.Root
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		for _, entry := range entries {
			if entry.Head == "" || entry.Path == root {
				continue
			}
			name := entry.Branch
			if name == "" {
				name = shortHash(entry.Head)
			}
			heads[entry.Head] = name
		}
		return worktreeHeadsLoaded{heads: heads, request: request}
	}
}

func (m model) loadHistoryStats() (model, tea.Cmd) {
	if m.screen != "history" || m.history.loading || m.history.statsFetching {
		return m, nil
	}
	matches := m.filteredHistory()
	start, visible := m.historyViewport(len(matches))
	available := max(0, m.height-m.historyHeaderHeight()-1)
	if available >= 4 && (available-1)%3 != 0 {
		visible++
	}
	var hashes []string
	for _, c := range matches[start:min(len(matches), start+visible+historyStatsLookahead)] {
		if !c.StatsLoaded && c.Hash != "" {
			hashes = append(hashes, c.Hash)
		}
	}
	if len(hashes) == 0 {
		return m, nil
	}
	m.history.statsFetching = true
	repo, request := m.repo, m.history.request
	return m, func() tea.Msg {
		commits, err := repo.HistoryStats(hashes)
		return historyStatsLoaded{commits: commits, hashes: hashes, err: err, request: request}
	}
}

type mergeCountsLoaded struct {
	counts  map[string]int
	hashes  []string
	request int
}

// loadMergeCounts counts the commits behind each visible collapsed merge.
func (m model) loadMergeCounts() (model, tea.Cmd) {
	if m.screen != "history" || m.history.loading || m.history.mergeCountsFetching || !m.repo.FirstParent {
		return m, nil
	}
	matches := m.filteredHistory()
	start, visible := m.historyViewport(len(matches))
	var hashes []string
	for _, c := range matches[start:min(len(matches), start+visible+historyStatsLookahead)] {
		if _, ok := m.history.mergeCounts[c.Hash]; !ok && len(c.Parents) > 1 {
			hashes = append(hashes, c.Hash)
		}
	}
	if len(hashes) == 0 {
		return m, nil
	}
	m.history.mergeCountsFetching = true
	repo, request := m.repo, m.history.request
	return m, func() tea.Msg {
		// A failed count only hides the badge.
		counts, _ := repo.MergedCounts(hashes)
		return mergeCountsLoaded{counts: counts, hashes: hashes, request: request}
	}
}

func (m model) loadHistoryBackground() (model, tea.Cmd) {
	var pages, stats, merges tea.Cmd
	m, pages = m.loadMoreHistory()
	m, stats = m.loadHistoryStats()
	m, merges = m.loadMergeCounts()
	return m, tea.Batch(pages, stats, merges)
}

func (m model) fetchHistory(skip, limit int) tea.Cmd {
	repo, request, path := m.repo, m.history.request, m.history.path
	since, authors := m.history.since, m.history.authorPatterns
	requestStream := m.history.stream
	return func() tea.Msg {
		stream := requestStream
		if stream == nil {
			stream = git.NewHistoryStream(repo, path, since).WithAuthors(authors...)
			defer stream.Close()
			if skip > 0 {
				if _, err := stream.NextPage(skip); err != nil {
					return historyLoaded{err: err, request: request, skip: skip, limit: limit}
				}
			}
		}
		commits, count, err := historyPageWithStashes(repo, stream, limit, skip == 0)
		return historyLoaded{commits: commits, err: err, request: request, skip: skip, limit: limit, stashCount: count}
	}
}

// historyPageWithStashes reads the next page from stream with stored line
// counts filled in, counting stashes alongside when stashes is set.
func historyPageWithStashes(repo git.Repo, stream *git.HistoryStream, limit int, stashes bool) ([]git.CommitInfo, int, error) {
	count := make(chan int, 1)
	if stashes {
		go func() {
			entries, err := repo.Stashes()
			if err != nil {
				count <- 0
				return
			}
			count <- len(entries)
		}()
	} else {
		count <- 0
	}
	commits, err := stream.NextPage(limit)
	repo.Stats.Fill(commits)
	return commits, <-count, err
}

// loadMoreHistory fetches the next page when the selection nears the end of
// the loaded commits, or continuously while a search is active.
func (m model) loadMoreHistory() (model, tea.Cmd) {
	if m.screen != "history" || m.history.loading || m.history.fetching || !m.history.more {
		return m, nil
	}
	if m.historyQuery() == "" && m.history.list.selected < len(m.filteredHistory())-git.HistoryPage/4 {
		return m, nil
	}
	m.history.fetching = true
	limit := git.HistoryPage
	if m.historyQuery() != "" {
		limit = 5 * git.HistoryPage
	}
	return m, m.fetchHistory(len(m.history.commits), limit)
}

// restoreSelection moves the cursor to the first reselect commit present in
// the list. It reports false when none is loaded yet.
func (m *model) restoreSelection() bool {
	index := make(map[string]int)
	for i, c := range m.filteredHistory() {
		index[c.Hash] = i
	}
	for _, hash := range m.history.reselect {
		if i, ok := index[hash]; ok {
			m.history.list.selected = i
			m.history.list.offset = max(0, i-m.history.reselectRow)
			m.history.reselect = nil
			return true
		}
	}
	return false
}

func (m model) historyQuery() string { return m.history.list.filter }

func (m model) filteredHistory() []git.CommitInfo {
	query := strings.ToLower(m.historyQuery())
	if query == "" && m.showBotCommits {
		return m.history.commits
	}
	var canonical map[string]string
	if query != "" {
		canonical = historyAuthorIdentities(m.history.commits)
	}
	var matches []git.CommitInfo
	for _, c := range m.history.commits {
		if !m.showBotCommits && isBotAuthor(c.Author) {
			continue
		}
		search := c.Search
		if search == "" {
			search = strings.ToLower(c.Hash + "\n" + c.Author + "\n" + c.Email + "\n" + c.Message + "\n" + c.Subject)
		}
		if strings.Contains(search, query) || (query != "" && strings.Contains(strings.ToLower(canonical[c.Author]), query)) {
			matches = append(matches, c)
		}
	}
	return matches
}

func (m model) handleHistoryKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.screen == "commit" || m.screen == "base" {
		return m.handleCommitKey(key)
	}
	matches := m.filteredHistory()
	if m.history.list.filtering && key.String() == "enter" && len(matches) == 0 {
		// Keep the query editable when nothing matches.
		return m, nil
	}
	p := m.listPress(&m.history.list, key, scopeHistory)
	if m.handleListKey(&m.history.list, p, len(matches), m.historyVisible(), nil) {
		return m, nil
	}
	if next, cmd, ok := m.handleSharedAction(p); ok {
		return next, cmd
	}
	switch p.action {
	case actBack, actQuit:
		if m.history.visualActive {
			m.history.visualActive = false
			return m, nil
		}
		if m.history.path != "" {
			return m.leaveFileHistory()
		}
		if m.startsInHistory {
			// History is the screen pane started on; quit with q, or jump to
			// changes with Esc once working-tree changes exist.
			if p.action == actQuit {
				m.closeHistoryStreams()
				return m, tea.Quit
			}
			if m.hasWorkingChanges() {
				return m.showChanges()
			}
			m.flash = activeKeys.label("quit") + " quits · " + activeKeys.label("history.changes") + " changes"
			return m, nil
		}
		return m.showChanges()
	case actChanges:
		return m.showChanges()
	case actInterrupt:
		m.closeHistoryStreams()
		return m, tea.Quit
	case actPush:
		if !m.busy {
			return m.startPush()
		}
	case actPull:
		if !m.busy {
			return m.startPull()
		}
	case actStashes:
		if m.history.path != "" {
			m.flash = "Return to history to open stashes"
			break
		}
		if !m.busy {
			return m.openStashes()
		}
	case actRefresh:
		var refreshCmd, historyCmd tea.Cmd
		m, refreshCmd = m.refresh()
		m, historyCmd = m.reloadHistory()
		return m, tea.Batch(refreshCmd, historyCmd)
	case actReviewBase:
		if len(matches) == 0 || m.history.loading {
			break
		}
		return m.openBaseFrom(matches[min(m.history.list.selected, len(matches)-1)].Hash)
	case actBranches:
		if m.history.path != "" {
			m.flash = "Return to history to browse branches"
			break
		}
		return m.openBranches()
	case actHotspots:
		return m.openHotspots(hotSinceDefault(), "")
	case actNewBranch:
		if len(matches) == 0 || m.history.loading {
			break
		}
		return m.promptNewBranch(matches[min(m.history.list.selected, len(matches)-1)].Hash)
	case actCopy:
		if len(matches) > 0 {
			hash := matches[min(m.history.list.selected, len(matches)-1)].Hash
			return m, copyCmd(hash, shortHash(hash))
		}
	case actCopyLocation:
		if len(matches) > 0 {
			commit := matches[min(m.history.list.selected, len(matches)-1)]
			if commit.FilePath != "" {
				return m, copyLocationCmd(m.repo, commit.Hash, commit.FilePath, 0)
			}
			return m, copyCmd(commit.Hash, shortHash(commit.Hash))
		}
	case actEditMessage:
		if m.history.path != "" {
			m.flash = "Return to history to edit the latest commit"
			break
		}
		if m.busy || m.history.loading || len(matches) == 0 || len(m.history.commits) == 0 {
			break
		}
		selected := matches[min(m.history.list.selected, len(matches)-1)]
		if selected.Hash != m.history.commits[0].Hash {
			m.flash = "Only the latest commit message can be edited"
			break
		}
		m.modal, m.amendHash, m.message, m.flash = "commit", selected.Hash, "", ""
		m.input, m.inputBody, _ = strings.Cut(strings.TrimRight(selected.Message, "\n"), "\n")
		if m.inputBody != "" {
			m.inputBody = "\n" + m.inputBody
		}
		m.inputCursor = len([]rune(m.input))
		m.recentCommits, m.recentCommitLoading, m.recentCommitError = nil, false, false
		m.recentCommitRequest++
		return m, nil
	case actOpen:
		if len(matches) == 0 || m.history.loading {
			break
		}
		if m.history.visualActive {
			lo, hi := m.history.visualAnchor, min(m.history.list.selected, len(matches)-1)
			if lo > hi {
				lo, hi = hi, lo
			}
			lo, hi = max(0, lo), min(hi, len(matches)-1)
			m.history.visualActive = false
			selected := append([]git.CommitInfo(nil), matches[lo:hi+1]...)
			// Review in the order the commits were written, as GitHub does.
			for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
				selected[i], selected[j] = selected[j], selected[i]
			}
			next, err := newSequenceModel(m.repo, selected)
			if err != nil {
				m.flash = err.Error()
				break
			}
			next.width, next.height, next.wrap = m.width, m.height, m.wrap
			next.viewed = m.viewed
			return next, next.Init()
		}
		return m.openCommit(matches[min(m.history.list.selected, len(matches)-1)])
	case actSelectRange:
		m.history.visualActive = !m.history.visualActive
		m.history.visualAnchor = m.history.list.selected
	case actCollapseMerges:
		m.repo.FirstParent = !m.repo.FirstParent
		m.flash = "Showing merged commits"
		if m.repo.FirstParent {
			m.flash = "Merges collapsed"
		}
		m.history.visualActive = false
		m.history.reselect, m.history.reselectRow = nil, 0
		if len(matches) > 0 {
			selected := min(m.history.list.selected, len(matches)-1)
			for i := selected; i >= 0; i-- {
				m.history.reselect = append(m.history.reselect, matches[i].Hash)
			}
			m.history.reselectRow = selected - min(m.history.list.offset, selected)
		}
		return m.reloadHistory()
	case actAuthorBadges:
		m.hideAuthorBadges = !m.hideAuthorBadges
		m.flash = "Author badges shown"
		if m.hideAuthorBadges {
			m.flash = "Author badges hidden"
		}
	case actBotCommits:
		m.showBotCommits = !m.showBotCommits
		m.flash = "Showing bot commits"
		if !m.showBotCommits {
			m.flash = "Bot commits hidden"
		}
		m.history.visualActive = false
		m.history.reselect, m.history.reselectRow = nil, 0
		if len(matches) > 0 {
			selected := min(m.history.list.selected, len(matches)-1)
			for i := selected; i >= 0; i-- {
				m.history.reselect = append(m.history.reselect, matches[i].Hash)
			}
			m.history.reselectRow = selected - min(m.history.list.offset, selected)
		}
		if !m.restoreSelection() {
			m.history.reselect = nil
			m.history.list.selected, m.history.list.offset = 0, 0
		}
		m.revealHistorySelection()
		return m.loadMoreHistory()
	}
	return m, nil
}

// openCommit replaces the current view with a commit's read-only diff.
func (m model) openCommit(commit git.CommitInfo) (tea.Model, tea.Cmd) {
	m.saveCommitPosition()
	m.history.current = commit
	if m.history.fetching {
		m.history.stream.Close()
		m.history.stale = true
	}
	m.history.request++
	repo := m.startCommitLoad()
	m.history.loading = true
	m.history.commitLoadingVisible = false
	m.history.fetching = false
	m.history.statsFetching = false
	m.history.mergeCountsFetching = false
	m.history.changes, m.history.rows = nil, nil
	m.history.viewedFiles, m.history.totalFiles = 0, 0
	m.history.streamActive = true
	m.history.streamPaths, m.history.streamLoaded, m.history.streamGutter = nil, 0, 0
	m.history.streamError = ""
	m.history.streamEndPending = false
	m.history.meta = git.CommitInfo{}
	m.history.bodyExpanded = false
	m.history.moved = nil
	if position, ok := m.history.positions[commit.Hash]; ok && commit.FilePath == "" {
		m.history.pendingPosition = &position
	} else {
		m.history.pendingPosition = nil
	}
	m.picker.pendingPath = commit.FilePath
	m.history.expandedDeleted = nil
	m.history.jumps = nil
	m.history.jumpIndex = 0
	m.pickerReturn, m.pickerBackToHistory = false, false
	m.history.pos, m.history.horizontal, m.history.viewTop = 0, 0, 0
	m.screen = "commit"
	hash, request := commit.Hash, m.history.request
	return m, tea.Batch(startCommitStream(repo, hash, request, m.height), commitLoadingTimer(request))
}

// inDiff applies f to the diff currently on screen: the working tree, or the
// commit being viewed, whose diff state lives in m.history.
func (m model) inDiff(f func(*model)) model {
	if m.screen != "commit" && m.screen != "base" {
		f(&m)
		return m
	}
	view := m.commitModel()
	f(&view)
	m.history.rows, m.history.pos, m.history.horizontal, m.history.viewTop = view.rows, view.pos, view.horizontal, view.viewTop
	m.history.gutterWidth = view.gutterWidth
	m.collapsedFiles, m.generatedHandled = view.collapsedFiles, view.generatedHandled
	m.history.expandedDeleted = view.expandedDeleted
	m.pending, m.count, m.modal, m.picker, m.search, m.flash = view.pending, view.count, view.modal, view.picker, view.search, view.flash
	m.history.jumps, m.history.jumpIndex = view.jumps, view.jumpIndex
	return m
}

func (m model) handleCommitKey(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := m.press(key, scopeReview)
	followEnd := m.history.streamActive && p.action == actBottom && !p.hadCount
	if m.history.streamActive && (p.action == actNextFile || p.action == actNextChange) {
		followEnd = m.streamJumpBeyondEnd(p.action == actNextFile, p.count)
	}
	if !(p.action == actNone && m.pending != "") && p.action != actNextChange {
		m.history.streamEndPending = false
	}
	if next, cmd, ok := m.handleSharedAction(p); ok {
		return next, cmd
	}
	if p.action == actBlame {
		return m.startBlame()
	}
	if (p.action == actFold || p.action == actUnfold) && m.commitModel().onCommitHeader() {
		m.history.toggleCommitHeader(foldKey(p.action))
		m.rebuildCommit()
		return m, nil
	}
	if (p.action == actFold || p.action == actUnfold) && m.commitModel().onDiffFile() {
		return m.changeContext(foldKey(p.action))
	}
	handled := false
	m = m.inDiff(func(view *model) {
		handled = view.handleDiffNavigation(p) || view.handleDiffTool(p)
	})
	if handled {
		if followEnd {
			m.history.streamEndPending = true
			if len(m.history.rows) > 0 {
				m.history.pos = len(m.history.rows) - 1
				m.history.viewTop = max(0, m.history.pos-max(1, m.height-2)+1)
			}
		}
		return m, nil
	}
	view := m.commitModel()
	switch p.action {
	case actNextCommit, actPrevCommit:
		direction := 1
		if p.action == actPrevCommit {
			direction = -1
		}
		return m.stepCommit(direction)
	case actViewed:
		return m.toggleViewedCommit()
	case actEditor:
		opened, cmd := view.openEditor()
		m.flash = opened.flash
		return m, cmd
	case actCopy:
		if m.screen == "base" {
			return m, copyCmd(m.base.hash, shortHash(m.base.hash))
		}
		return m, copyCmd(m.history.current.Hash, shortHash(m.history.current.Hash))
	case actCopyLocation:
		hash := m.history.current.Hash
		if m.screen == "base" || m.stash.viewing {
			hash = ""
		}
		return m, view.copyDiffLocation(hash)
	case actBack, actQuit:
		if p.action == actBack && m.search.query != "" {
			m.search.query = ""
			return m, nil
		}
		if m.pickerReturn {
			m.restorePicker()
			return m, nil
		}
		return m.returnToHistory()
	case actInterrupt:
		m.closeHistoryStreams()
		return m, tea.Quit
	case actWrap:
		view.wrap = !view.wrap
		view.horizontal = 0
		view.rebuild()
		m.flash = wrapFlash(view.wrap)
	}
	if m.wrap != view.wrap {
		m.wrap = view.wrap
		m.rebuild()
	}
	m.history.rows, m.history.pos, m.history.horizontal, m.history.viewTop = view.rows, view.pos, view.horizontal, view.viewTop
	m.history.gutterWidth = view.gutterWidth
	m.collapsedFiles, m.generatedHandled = view.collapsedFiles, view.generatedHandled
	return m, nil
}

func (m model) streamJumpBeyondEnd(files bool, count int) bool {
	rows := m.history.rows
	if len(rows) == 0 {
		return true
	}
	i := max(0, min(m.history.pos, len(rows)-1))
	if files {
		path := rows[i].path
		for i++; i < len(rows); i++ {
			if rows[i].kind == 'f' && rows[i].path != path {
				path = rows[i].path
				count--
				if count == 0 {
					return false
				}
			}
		}
		return true
	}
	for count > 0 {
		if changedRow(rows[i]) {
			path := rows[i].path
			for i < len(rows) && changedRow(rows[i]) && rows[i].path == path {
				i++
			}
		} else {
			i++
		}
		for i < len(rows) && !changedRow(rows[i]) {
			i++
		}
		if i >= len(rows) {
			return true
		}
		count--
	}
	return false
}

func (m model) returnToHistory() (tea.Model, tea.Cmd) {
	m.cancelCommitLoad()
	m.releaseLargeCommitRows()
	if m.stash.viewing {
		return m.openStashes()
	}
	if m.history.directCommit {
		m.history.directCommit = false
		next, historyCmd := m.openHistory()
		refreshed, refreshCmd := next.(model).refresh()
		return refreshed, tea.Batch(historyCmd, refreshCmd)
	}
	m.screen = "history"
	m.pickerReturn, m.pickerBackToHistory = false, false
	m.history.request++
	m.history.loading = false
	m.history.fetching = false
	m, refreshCmd := m.refresh()
	if m.history.stale {
		next, historyCmd := m.reloadHistory()
		return next, tea.Batch(historyCmd, refreshCmd)
	}
	next, historyCmd := m.loadHistoryBackground()
	return next, tea.Batch(historyCmd, refreshCmd)
}

// releaseLargeCommitRows returns a finished huge commit's rows and patch to the
// OS so a forgotten pane does not hold them while showing history.
func (m *model) releaseLargeCommitRows() {
	// Diagnostic switch for the C4 measurement; not a user setting.
	if os.Getenv("PANE_KEEP_COMMIT_ROWS") == "1" {
		return
	}
	if len(m.history.rows) > 500000 {
		m.history.rows, m.history.changes = nil, nil
		debug.FreeOSMemory()
	}
}

func (m model) commitModel() model {
	view := m
	view.screen = ""
	view.helpContext = "history"
	view.relativeLines = true
	view.contextCommit = m.history.current.Hash
	view.viewIdentity = "commit:" + m.history.current.Hash
	view.gutterFloor = m.history.streamGutter
	view.gutterWidth = m.history.gutterWidth
	if m.screen == "base" {
		view.contextCommit, view.contextBase = m.base.hash, true
		view.viewIdentity = "base:" + m.base.hash + ":" + m.base.revision
	}
	view.jumps, view.jumpIndex = m.history.jumps, m.history.jumpIndex
	view.snapshot = git.Snapshot{Unstaged: m.history.changes}
	view.expandedDeleted = m.history.expandedDeleted
	view.staged = false
	view.rows, view.pos, view.horizontal, view.viewTop = m.history.rows, m.history.pos, m.history.horizontal, m.history.viewTop
	view.viewTitle = m.accent() + shortHash(m.history.current.Hash) + styleReset + "  " + syntax.Clean(m.history.current.Subject)
	position := ""
	if index, total := m.commitListPosition(); index > 0 && total > 1 {
		position = fmt.Sprintf("%d/%d", index, total)
	}
	view.viewBadge = stateBadges(position, "", m.whitespaceBadge())
	if m.screen == "commit" && m.history.streamActive && len(m.history.streamPaths) > 0 {
		view.viewBadge = stateBadges(position, fmt.Sprintf("loading %d/%d files", m.history.streamLoaded, len(m.history.streamPaths)), m.whitespaceBadge())
		view.searchProgress = "loading"
	}
	if m.screen == "base" {
		view.viewTitle = syntax.Clean(m.base.revision) + "…working tree"
		view.viewBadge = stateBadges(shortHash(m.base.hash), "", m.whitespaceBadge())
		if m.history.streamActive && len(m.history.streamPaths) > 0 {
			view.viewBadge = stateBadges(shortHash(m.base.hash), fmt.Sprintf("loading %d/%d files", m.history.streamLoaded, len(m.history.streamPaths)), m.whitespaceBadge())
			view.searchProgress = "loading"
		}
	}
	view.viewHints = footer(true)
	if m.history.viewedFiles > 0 {
		view.viewBadge = stateBadges(position, fmt.Sprintf("%d/%d viewed", m.history.viewedFiles, m.history.totalFiles), m.whitespaceBadge())
	}
	view.message = ""
	if m.history.loading && m.history.commitLoadingVisible {
		view.message = "Loading commit…"
	}
	if m.picker.pendingPath != "" {
		view.message = "Loading " + m.picker.pendingPath + "…"
	}
	if m.history.streamError != "" {
		view.message = m.history.streamError
	}
	return view
}

func (m *model) rebuildCommit() {
	if m.screen != "commit" && m.screen != "base" {
		return
	}
	if m.screen == "commit" && m.history.moved == nil && len(m.history.changes) > 0 {
		m.history.moved = newMovedIndex()
		m.history.moved.addChanges(m.history.changes)
	}
	view := m.commitModel()
	view.rebuild()
	m.history.rows, m.history.pos, m.history.viewTop = view.rows, view.pos, view.viewTop
	m.history.viewedFiles, m.history.totalFiles = viewedCountRows(view.rows)
	m.history.gutterWidth = view.gutterWidth
	m.collapsedFiles, m.generatedHandled = view.collapsedFiles, view.generatedHandled
}

func (m model) commitView() string { return m.commitModel().View() }

func shortHash(hash string) string {
	if len(hash) > 8 {
		return hash[:8]
	}
	return hash
}

func (m model) historyView() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	lines := m.historyHeader()
	available := max(0, m.height-len(lines)-1)
	matches := m.filteredHistory()
	selected := min(m.history.list.selected, max(0, len(matches)-1))
	spacing := 0
	if available >= 4 {
		spacing = 1
	}
	offset, _ := m.historyViewport(len(matches))
	visualLo, visualHi := -1, -1
	if m.history.visualActive {
		visualLo = max(0, min(m.history.visualAnchor, selected))
		visualHi = min(len(matches)-1, max(m.history.visualAnchor, selected))
	}
	var content []string
	if spacing > 0 && len(matches) > 0 {
		content = append(content, "")
	}
	now := time.Now()
	gutter := m.historyGutter()
	width := m.width - gutter
	canonical := historyAuthorIdentities(m.history.commits)
	resolveAuthor := func(c git.CommitInfo) git.CommitInfo {
		if name := canonical[c.Author]; name != "" {
			c.Author = name
		}
		return c
	}
	for i := offset; i < len(matches); i++ {
		c := resolveAuthor(matches[i])
		subject := styleDim + "  " + fit(syntax.Clean(c.Subject), max(0, width-2)) + styleReset
		if i == selected {
			subject = styleBold + m.accent() + "▸ " + styleReset + styleBold + fit(syntax.Clean(c.Subject), max(0, width-2)) + styleReset
		} else if i >= visualLo && i <= visualHi {
			subject = styleBold + m.accent() + "│ " + styleReset + styleBold + fit(syntax.Clean(c.Subject), max(0, width-2)) + styleReset
		}
		date := git.HistoryCommitTime(c.Date, now)
		merged := 0
		if m.repo.FirstParent {
			merged = m.history.mergeCounts[c.Hash]
		}
		authorStyle := ""
		if gutter > 0 {
			authorStyle = m.authorColor(c)
		}
		meta := historyMetadata(c, date, merged, width, i == selected, m.accent(), authorStyle, m.worktreeHeads)
		spacer := ""
		if gutter > 0 {
			var next *git.CommitInfo
			if i+1 < len(matches) {
				n := resolveAuthor(matches[i+1])
				next = &n
			}
			subject = m.authorGutter(c, 0, next, i == selected) + subject
			meta = m.authorGutter(c, 1, next, i == selected) + meta
			spacer = m.authorGutter(c, 2, next, i == selected)
		}
		content = append(content, subject, meta, spacer)
		if len(content) >= available {
			break
		}
	}
	if len(content) == 0 {
		text := " No matching commits"
		if m.history.loading {
			text = " Loading history…"
		} else if len(m.history.commits) == 0 {
			text = " No commits"
		}
		content = append(content, fit(text, m.width))
	}
	for i := 0; i < available; i++ {
		if i < len(content) {
			lines = append(lines, content[i])
		} else {
			lines = append(lines, "")
		}
	}
	status, hints := "", footer(m.history.path != "", hint("open", "open"), hint("range", "history.select-range"), hint("branches", "history.branches"))
	if m.history.path == "" && m.hasWorkingChanges() {
		hints = footer(false, hint("open", "open"), hint("changes", "history.changes"), hint("range", "history.select-range"), hint("branches", "history.branches"))
	}
	if m.history.visualActive {
		hints = footer(false, hint("review", "open"), hint("cancel", "back"))
	}
	if filter := m.history.list.listStatus(m.width); filter != "" {
		status = filter
	}
	if m.flash != "" {
		status = syntax.Clean(m.flash)
	}
	if m.modal == "branch-new" {
		status, hints = m.newBranchStatus()
	}
	if m.history.fetching && m.historyQuery() != "" {
		status += styleDim + "  searching older commits…" + styleReset
	}
	if m.modal == "help" || m.modal == "commit" {
		status, hints = "", ""
		if m.modal == "commit" && (m.width < 24 || m.height < 9) {
			status = prompt("Commit message: ", m.input)
		}
	}
	lines = append(lines, m.statusBar(status, hints))
	if m.modal == "help" {
		clearBody(lines)
		m.showHelpDialog(lines)
	} else if m.modal == "commit" {
		clearBody(lines)
		if m.width >= 24 && m.height >= 9 {
			m.showCommitDialog(lines)
		}
	}
	return strings.Join(lines, "\n")
}

// historyVisible is the number of commits that fit on screen.
func (m model) historyVisible() int {
	available := max(0, m.height-m.historyHeaderHeight()-1)
	spacing := 0
	if available >= 4 {
		spacing = 1
	}
	return max(1, (available-spacing)/3)
}

func (m model) historyViewport(count int) (int, int) {
	available := max(0, m.height-m.historyHeaderHeight()-1)
	spacing := 0
	if available >= 4 {
		spacing = 1
	}
	visible := max(1, (available-spacing)/3)
	selected := min(m.history.list.selected, max(0, count-1))
	offset := m.history.list.offset
	if selected < offset {
		offset = selected
	}
	if selected >= offset+visible {
		offset = selected - visible + 1
	}
	return min(offset, count), visible
}

func (m *model) revealHistorySelection() {
	if m.screen == "history" {
		m.history.list.offset, _ = m.historyViewport(len(m.filteredHistory()))
	}
}

// historyMetadata renders a commit's second row. authorStyle colors the
// author's name to match their badge; empty leaves it dim.
func historyMetadata(c git.CommitInfo, date string, merged, width int, selected bool, accent, authorStyle string, worktreeHeads map[string]string) string {
	type segment struct{ text, style string }
	green, red, cyan := "\x1b[32m", "\x1b[31m", accent
	if !selected {
		green, red, cyan = "\x1b[2;32m", "\x1b[2;31m", styleDim+accent
	}
	if authorStyle == "" {
		authorStyle = "\x1b[2m"
	}
	segments := []segment{{"  ", ""}}
	if c.StatsLoaded {
		segments = append(segments, segment{fmt.Sprintf("+%d", c.Added), green}, segment{fmt.Sprintf(" -%d", c.Deleted), red})
	} else {
		segments = append(segments, segment{"…", "\x1b[2m"})
	}
	if c.Binary > 0 {
		segments = append(segments, segment{fmt.Sprintf("  %d binary", c.Binary), "\x1b[2m"})
	}
	if merged > 0 {
		label := fmt.Sprintf("  (%d commits)", merged)
		if merged == 1 {
			label = "  (1 commit)"
		}
		segments = append(segments, segment{label, cyan})
	}
	segments = append(segments,
		segment{"  " + syntax.Clean(date), "\x1b[2m"},
		segment{"  " + syntax.Clean(c.Author), authorStyle},
		segment{"  " + shortHash(c.Hash), cyan},
	)
	if name := worktreeHeads[c.Hash]; name != "" {
		segments = append(segments, segment{"  ⌂ " + syntax.Clean(name), "\x1b[2m"})
	}
	var b strings.Builder
	remaining := width
	for _, part := range segments {
		if remaining <= 0 {
			break
		}
		text := fit(part.text, remaining)
		if part.style != "" {
			b.WriteString(part.style)
		}
		b.WriteString(text)
		if part.style != "" {
			b.WriteString("\x1b[0m")
		}
		remaining -= stringWidth(text)
	}
	return b.String()
}

func (m model) hasWorkingChanges() bool {
	return len(m.snapshot.Unstaged) > 0 || len(m.snapshot.Staged) > 0
}

// showChanges leaves history, or a screen opened from it, for the working-tree
// diff, selecting whichever tab has changes when only one side is non-empty.
func (m model) showChanges() (tea.Model, tea.Cmd) {
	m.screen = ""
	m.startsInHistory = false
	m.history.path = ""
	m.history.visualActive = false
	m.history.stream.Close()
	m.history.stream = nil
	m.history.request++
	if len(m.snapshot.Unstaged) == 0 && len(m.snapshot.Staged) > 0 {
		m.staged = true
	} else if len(m.snapshot.Staged) == 0 && len(m.snapshot.Unstaged) > 0 {
		m.staged = false
	}
	return m.refresh()
}
