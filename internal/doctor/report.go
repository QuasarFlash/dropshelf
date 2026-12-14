package doctor

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Header is the report's first line: the program, its version and the platform it runs on.
type Header struct{ Name, Version, OS, Arch string }

// Report is a run's outcomes in their groups, ready to print.
type Report struct {
	Header   Header
	Groups   []Group
	Failures int
	Warnings int
	Footer   []string // lines printed after the counts, in text output only
}

// Group is the checks of one group, in the order they ran.
type Group struct {
	Name   string
	Label  string // public, printed as "Name (Label)" when not empty
	Checks []Outcome
}

// NewReport groups outcomes. The groups named in order come first, in that order, and any other
// group follows, sorted by name. Within a group the checks keep the order they were given in.
func NewReport(h Header, outcomes []Outcome, order []string, labels map[string]string) Report {
	r := Report{Header: h, Groups: []Group{}}
	byName := map[string]int{}
	var others []string
	for _, o := range outcomes {
		if _, ok := byName[o.Group]; !ok {
			byName[o.Group] = -1
			if !slices.Contains(order, o.Group) {
				others = append(others, o.Group)
			}
		}
		switch o.Status {
		case Fail:
			r.Failures++
		case Warn:
			r.Warnings++
		}
	}
	slices.Sort(others)
	for _, name := range append(slices.Clone(order), others...) {
		if i, ok := byName[name]; ok && i < 0 {
			byName[name] = len(r.Groups)
			r.Groups = append(r.Groups, Group{Name: name, Label: labels[name]})
		}
	}
	for _, o := range outcomes {
		g := &r.Groups[byName[o.Group]]
		g.Checks = append(g.Checks, o)
	}
	return r
}

// ExitCode is 1 when a check failed and 0 otherwise: warnings and notes do not fail a run.
func (r Report) ExitCode() int {
	if r.Failures > 0 {
		return 1
	}
	return 0
}

var marks = map[Status]string{OK: "ok", Warn: "warn", Fail: "FAIL", Note: "note", Skip: "skip"}

// WriteText prints the report for a person. With full, each check's detail follows it.
func (r Report) WriteText(w io.Writer, full bool) error {
	b := bufio.NewWriter(w)
	head := r.Header.Name
	if r.Header.Version != "" {
		head += " " + r.Header.Version
	}
	if r.Header.OS != "" {
		head += ", " + r.Header.OS + "/" + r.Header.Arch
	}
	_, _ = fmt.Fprintf(b, "%s\n\n", oneLine(head))
	for _, g := range r.Groups {
		name := g.Name
		if g.Label != "" {
			name += " (" + g.Label + ")"
		}
		_, _ = fmt.Fprintln(b, oneLine(name))
		for _, c := range g.Checks {
			mark, ok := marks[c.Status]
			if !ok {
				mark = string(c.Status)
			}
			_, _ = fmt.Fprintf(b, "  %-4s  %s\n", mark, oneLine(c.Summary))
			for _, it := range c.Items {
				_, _ = fmt.Fprintf(b, "          %s\n", oneLine(it))
			}
			if c.Fix != "" {
				_, _ = fmt.Fprintf(b, "        fix: %s\n", indent(c.Fix, 13))
			}
			if full && c.Detail != "" {
				_, _ = fmt.Fprintf(b, "        detail: %s\n", indent(c.Detail, 16))
			}
		}
	}
	_, _ = fmt.Fprintf(b, "\n%s, %s.\n", plural(r.Failures, "failure"), plural(r.Warnings, "warning"))
	for _, l := range r.Footer {
		_, _ = fmt.Fprintln(b, l)
	}
	return b.Flush()
}

type jsonReport struct {
	Name     string      `json:"name"`
	Version  string      `json:"version"`
	OS       string      `json:"os"`
	Arch     string      `json:"arch"`
	Groups   []jsonGroup `json:"groups"`
	Failures int         `json:"failures"`
	Warnings int         `json:"warnings"`
}

type jsonGroup struct {
	Name   string      `json:"name"`
	Label  string      `json:"label,omitempty"`
	Checks []jsonCheck `json:"checks"`
}

type jsonCheck struct {
	ID      string   `json:"id"`
	Status  Status   `json:"status"`
	Summary string   `json:"summary"`
	Items   []string `json:"items,omitempty"`
	Fix     string   `json:"fix,omitempty"`
	Detail  string   `json:"detail,omitempty"`
}

// WriteJSON prints the report as one object. With full, each check carries its detail, except
// detail marked sensitive, which JSON never carries.
func (r Report) WriteJSON(w io.Writer, full bool) error {
	out := jsonReport{Name: r.Header.Name, Version: r.Header.Version, OS: r.Header.OS, Arch: r.Header.Arch,
		Groups: make([]jsonGroup, 0, len(r.Groups)), Failures: r.Failures, Warnings: r.Warnings}
	for _, g := range r.Groups {
		jg := jsonGroup{Name: g.Name, Label: g.Label, Checks: make([]jsonCheck, 0, len(g.Checks))}
		for _, c := range g.Checks {
			jc := jsonCheck{ID: c.ID, Status: c.Status, Summary: c.Summary, Items: c.Items, Fix: c.Fix}
			switch {
			case full && c.Sensitive && c.Detail != "":
				jc.Detail = HiddenDetail
			case full:
				jc.Detail = c.Detail
			}
			jg.Checks = append(jg.Checks, jc)
		}
		out.Groups = append(out.Groups, jg)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // placeholders such as <issuer> stay readable when pasted
	return enc.Encode(out)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// oneLine escapes control characters, so that a value with a line break cannot break the report.
func oneLine(s string) string {
	if !strings.ContainsFunc(s, isControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isControl(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// indent keeps line breaks, aligning each following line under the first, and escapes any other
// control character.
func indent(s string, width int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = oneLine(l)
	}
	return strings.Join(lines, "\n"+strings.Repeat(" ", width))
}

// HiddenDetail stands in for a detail that may quote a secret, where output can travel further
// than the terminal of the person who asked for it: JSON, a pipe, a file.
const HiddenDetail = "left out here, since it may quote a secret: run the command on a terminal to see it"

// WithoutSensitive is the report with every sensitive detail left out, for full output going
// somewhere other than the terminal of the person who asked for it.
func (r Report) WithoutSensitive() Report {
	groups := make([]Group, len(r.Groups))
	for i, g := range r.Groups {
		g.Checks = slices.Clone(g.Checks)
		for j := range g.Checks {
			if g.Checks[j].Sensitive && g.Checks[j].Detail != "" {
				g.Checks[j].Detail = HiddenDetail
			}
		}
		groups[i] = g
	}
	r.Groups = groups
	return r
}
