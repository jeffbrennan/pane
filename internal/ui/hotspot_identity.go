package ui

import (
	"sort"
	"strings"
	"unicode"

	"github.com/jeffbrennan/pane/internal/git"
)

// hotPerson is everyone one person has committed as: the names and emails
// that were merged into the name shown.
type hotPerson struct {
	names  []string
	emails []string
}

type authorIdentityInput struct {
	author string
	email  string
}

// hotIdentities merges author names that belong to one person. Names join
// when they commit with the same email (ignoring +tags and GitHub's numeric
// noreply ID prefix), when a name is itself an email or embeds one in angle
// brackets, when an email's local part spells out a full name (such as
// john.doe@company.com matching John Doe), or when names differ only in case
// and spacing. Each group shows its most used real name. A .mailmap, which
// Git already applies, is the precise fix; this covers repositories without one.
func hotIdentities(commits []git.HotCacheCommit) (map[string]string, map[string]*hotPerson) {
	entries := make([]authorIdentityInput, len(commits))
	for i, c := range commits {
		entries[i] = authorIdentityInput{author: c.Author, email: c.Email}
	}
	return resolveAuthorIdentities(entries)
}

func historyAuthorIdentities(commits []git.CommitInfo) map[string]string {
	entries := make([]authorIdentityInput, len(commits))
	for i, c := range commits {
		entries[i] = authorIdentityInput{author: c.Author, email: c.Email}
	}
	canonical, _ := resolveAuthorIdentities(entries)
	return canonical
}

func resolveAuthorIdentities(entries []authorIdentityInput) (map[string]string, map[string]*hotPerson) {
	parent := make(map[string]string)
	var find func(string) string
	find = func(key string) string {
		if parent[key] == "" || parent[key] == key {
			parent[key] = key
			return key
		}
		root := find(parent[key])
		parent[key] = root
		return root
	}
	union := func(a, b string) {
		if ra, rb := find(a), find(b); ra != rb {
			parent[rb] = ra
		}
	}
	linkEmail := func(nameKey, rawEmail string) string {
		email := hotEmailKey(rawEmail)
		if email == "" {
			return ""
		}
		union(nameKey, "e:"+email)
		if localName := hotEmailLocalName(email); localName != "" {
			union(nameKey, "n:"+localName)
		}
		return email
	}
	counts := make(map[string]int)
	// emails keeps each address as written, since git log --author matches
	// case-sensitively.
	emails := make(map[string]map[string]string)
	for _, entry := range entries {
		counts[entry.author]++
		name := "n:" + authorNameKey(entry.author)
		find(name)
		if linkEmail(name, entry.email) != "" {
			if emails[entry.author] == nil {
				emails[entry.author] = make(map[string]string)
			}
			raw := strings.TrimSpace(entry.email)
			emails[entry.author][strings.ToLower(raw)] = raw
		}
		embeddedName, embeddedEmail := splitAuthorAddress(entry.author)
		if embeddedEmail != "" {
			linkEmail(name, embeddedEmail)
		}
		if embeddedName != "" && embeddedName != strings.TrimSpace(entry.author) {
			if norm := authorNameKey(embeddedName); norm != "" {
				union(name, "n:"+norm)
			}
		}
	}
	groups := make(map[string][]string)
	for name := range counts {
		root := find("n:" + authorNameKey(name))
		groups[root] = append(groups[root], name)
	}
	canonical := make(map[string]string, len(counts))
	people := make(map[string]*hotPerson, len(groups))
	for _, names := range groups {
		sort.Slice(names, func(i, j int) bool {
			left, right := names[i], names[j]
			if leftAddress, rightAddress := strings.ContainsAny(left, "@<>"), strings.ContainsAny(right, "@<>"); leftAddress != rightAddress {
				return !leftAddress
			}
			if counts[left] != counts[right] {
				return counts[left] > counts[right]
			}
			return left < right
		})
		person := &hotPerson{names: names}
		seen := make(map[string]bool)
		for _, name := range names {
			canonical[name] = names[0]
			for key, email := range emails[name] {
				if !seen[key] {
					seen[key] = true
					person.emails = append(person.emails, email)
				}
			}
		}
		sort.Strings(person.emails)
		people[names[0]] = person
	}
	return canonical, people
}

// splitAuthorAddress extracts a real name and email when user.name is set to
// an address ("john.doe@company.com") or "Name <email>".
func splitAuthorAddress(author string) (name, email string) {
	trimmed := strings.TrimSpace(author)
	if trimmed == "" {
		return "", ""
	}
	if start := strings.IndexByte(trimmed, '<'); start >= 0 {
		if end := strings.IndexByte(trimmed[start+1:], '>'); end >= 0 {
			candidate := strings.TrimSpace(trimmed[start+1 : start+1+end])
			if strings.Contains(candidate, "@") {
				return strings.TrimSpace(trimmed[:start]), candidate
			}
		}
	}
	if strings.Contains(trimmed, "@") && !strings.ContainsAny(trimmed, " \t") {
		return "", trimmed
	}
	return trimmed, ""
}

// hotSharedMailboxes are local parts that many people commit with, such as a
// default config or a forge's placeholder, so they never merge names.
var hotSharedMailboxes = map[string]bool{
	"root": true, "noreply": true, "no-reply": true, "nobody": true, "none": true,
	"user": true, "you": true, "git": true, "admin": true, "unknown": true,
	"test": true, "dev": true, "developer": true,
}

// hotEmailKey normalizes an email for matching, or returns "" when it cannot
// tell people apart.
func hotEmailKey(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndex(email, "@")
	if at <= 0 || at == len(email)-1 || strings.ContainsAny(email, " <>") {
		return ""
	}
	local, domain := email[:at], email[at+1:]
	if domain == "users.noreply.github.com" {
		if id, user, ok := strings.Cut(local, "+"); ok && isAllDigits(id) && user != "" {
			local = user
		}
	} else if base, _, ok := strings.Cut(local, "+"); ok && base != "" {
		local = base
	}
	if hotSharedMailboxes[local] || domain == "localhost" || strings.HasSuffix(domain, ".local") ||
		domain == "example.com" || domain == "(none)" || !strings.Contains(domain, ".") {
		return ""
	}
	return local + "@" + domain
}

// hotEmailLocalName turns a dotted/delimited full-name email local part such
// as "john.doe@company.com" into "john doe" so it joins "John Doe" even when
// committed under a different email address. Single-token handles or initials
// return "" to avoid merging distinct people.
func hotEmailLocalName(normalizedEmail string) string {
	local, _, ok := strings.Cut(normalizedEmail, "@")
	if !ok || local == "" {
		return ""
	}
	parts := strings.FieldsFunc(local, func(r rune) bool {
		return r == '.' || r == '_' || r == '-'
	})
	if len(parts) < 2 {
		return ""
	}
	for _, part := range parts {
		if len([]rune(part)) < 2 {
			return ""
		}
		for _, r := range part {
			if !unicode.IsLetter(r) {
				return ""
			}
		}
	}
	joined := strings.Join(parts, " ")
	if isBotAuthor(joined) {
		return ""
	}
	return joined
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// hotAuthorPatterns matches every name and email a hotspot author merged, for
// git log --author.
func (m model) hotAuthorPatterns(name string) []string {
	var person *hotPerson
	if author := m.hotspots.authors[name]; author != nil {
		person = author.person
	}
	for _, author := range m.hotspots.scopeAuthors {
		if author.name == name && author.person != nil {
			person = author.person
		}
	}
	if person == nil {
		return []string{git.AuthorPattern(name)}
	}
	var patterns []string
	for _, alias := range person.names {
		patterns = append(patterns, git.AuthorPattern(alias))
	}
	for _, email := range person.emails {
		patterns = append(patterns, git.AuthorEmailPattern(email))
	}
	return patterns
}
