package changelog

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Pull is one pull request as the credits need it: its number, the GitHub account that opened it,
// and the accounts its merged commit names as co-authors.
type Pull struct {
	Number    int
	Author    string
	CoAuthors []string
}

// Credits are the people a release's notes thank, by GitHub account, with the maintainers left out.
type Credits struct {
	// ByPull is the people of each pull request an item names.
	ByPull map[int][]string
	// Others are the people of the release's other pull requests, who are thanked on no item.
	Others []string
}

// thanks is the end of an item's line: " Thanks to @a and @b.", or nothing.
func (c Credits) thanks(ch Change) string {
	var who []string
	seen := map[string]bool{}
	for _, n := range ch.PRs {
		for _, p := range c.ByPull[n] {
			if !seen[p] {
				seen[p] = true
				who = append(who, p)
			}
		}
	}
	if len(who) == 0 {
		return ""
	}
	return " Thanks to " + people(who) + "."
}

// people is "@a", "@a and @b" or "@a, @b and @c".
func people(who []string) string {
	at := make([]string, len(who))
	for i, w := range who {
		at[i] = "@" + w
	}
	if len(at) == 1 {
		return at[0]
	}
	return strings.Join(at[:len(at)-1], ", ") + " and " + at[len(at)-1]
}

var (
	// A squash merge ends its subject with the pull request's number, and a merge commit starts with it.
	squashed = regexp.MustCompile(`\(#(\d+)\)\s*$`)
	merged   = regexp.MustCompile(`^Merge pull request #(\d+) `)
	coAuthor = regexp.MustCompile(`(?im)^co-authored-by:.*<([^>]+)>\s*$`)
	// GitHub's no-reply address carries the account's name: 123+name@ or name@.
	noReply = regexp.MustCompile(`^(?:\d+\+)?([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)@users\.noreply\.github\.com$`)
)

// PullsInLog reads the pull requests merged in a stretch of history from git's log of it, each commit
// as its whole message followed by a record separator (git log --format=%B%x1e). A commit that
// names no pull request was pushed directly and is nobody's to thank here. A co-author is kept
// only when their address is GitHub's no-reply one, which names their account.
func PullsInLog(log string) []Pull {
	var out []Pull
	for _, msg := range strings.Split(log, "\x1e") {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			continue
		}
		subject, _, _ := strings.Cut(msg, "\n")
		m := squashed.FindStringSubmatch(subject)
		if m == nil {
			m = merged.FindStringSubmatch(subject)
		}
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		p := Pull{Number: n}
		for _, c := range coAuthor.FindAllStringSubmatch(msg, -1) {
			if a := noReply.FindStringSubmatch(strings.ToLower(c[1])); a != nil {
				p.CoAuthors = append(p.CoAuthors, a[1])
			}
		}
		out = append(out, p)
	}
	return out
}

// Thank works out whom r's notes thank. merged are the pull requests merged since the release before
// it, from PullsInLog, and author looks up the account that opened a pull request. Every pull
// request an item names is looked up too, merged in this stretch or not. maintainers are left out,
// and so is an account GitHub runs (name[bot]). Someone thanked on an item is not thanked again
// in the closing line.
func Thank(r Release, merged []Pull, author func(int) (string, error), maintainers map[string]bool) (Credits, error) {
	pulls := map[int]Pull{}
	var order []int
	for _, p := range merged {
		if _, ok := pulls[p.Number]; !ok {
			order = append(order, p.Number)
		}
		pulls[p.Number] = p
	}
	named := map[int]bool{}
	for _, c := range r.Items {
		for _, n := range c.PRs {
			named[n] = true
			if _, ok := pulls[n]; !ok {
				pulls[n] = Pull{Number: n}
				order = append(order, n)
			}
		}
	}
	outside := func(who string) bool {
		w := strings.ToLower(who)
		return w != "" && !maintainers[w] && !strings.HasSuffix(w, "[bot]")
	}
	people := map[int][]string{}
	for _, n := range order {
		p := pulls[n]
		a, err := author(n)
		if err != nil {
			return Credits{}, fmt.Errorf("pull request %d: %w", n, err)
		}
		seen := map[string]bool{}
		for _, w := range append([]string{a}, p.CoAuthors...) {
			if l := strings.ToLower(w); outside(w) && !seen[l] {
				seen[l] = true
				people[n] = append(people[n], w)
			}
		}
	}
	c := Credits{ByPull: map[int][]string{}}
	thanked := map[string]bool{}
	for n := range named {
		c.ByPull[n] = people[n]
		for _, w := range people[n] {
			thanked[strings.ToLower(w)] = true
		}
	}
	others := map[string]string{}
	for _, n := range order {
		if named[n] {
			continue
		}
		for _, w := range people[n] {
			if l := strings.ToLower(w); !thanked[l] {
				others[l] = w
			}
		}
	}
	for _, w := range others {
		c.Others = append(c.Others, w)
	}
	sort.Slice(c.Others, func(i, j int) bool { return strings.ToLower(c.Others[i]) < strings.ToLower(c.Others[j]) })
	return c, nil
}

// ReadMaintainers reads the maintainers file: one GitHub account a line, with # starting a comment.
// They are thanked in no release, since the release is theirs.
func ReadMaintainers(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return parseMaintainers(f)
}

func parseMaintainers(r io.Reader) (map[string]bool, error) {
	out := map[string]bool{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if line = strings.TrimSpace(line); line != "" {
			out[strings.ToLower(strings.TrimPrefix(line, "@"))] = true
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("names no maintainer")
	}
	return out, nil
}
