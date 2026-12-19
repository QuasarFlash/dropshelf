package changelog

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestPullsInLog(t *testing.T) {
	log := strings.Join([]string{
		"feat(cli): show comment reactions (#13)\n\nBody.\n\nCo-authored-by: Someone <176662401+Kanalia7355@users.noreply.github.com>\nCo-authored-by: Other <other@example.com>\n",
		"Merge pull request #21 from someone/branch\n\nA merge commit.\n",
		"connectors: a change pushed directly\n\nCo-authored-by: Someone <someone@users.noreply.github.com>\n",
		"",
	}, "\x1e\n")
	got := PullsInLog(log)
	want := []Pull{{Number: 13, CoAuthors: []string{"kanalia7355"}}, {Number: 21}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PullsInLog = %+v, want %+v", got, want)
	}
}

func TestThank(t *testing.T) {
	r := sound()
	r.Items = append([]Change(nil), r.Items...)
	r.Items[1].PRs = []int{13}
	r.Items[2].PRs = []int{13, 30}
	merged := []Pull{
		{Number: 13, CoAuthors: []string{"pair"}},
		{Number: 21},
		{Number: 22},
		{Number: 23},
	}
	authors := map[int]string{13: "kanalia7355", 30: "Arman", 21: "zed", 22: "dependabot[bot]", 23: "pair"}
	maintainers := map[string]bool{"arman": true}
	c, err := Thank(r, merged, func(n int) (string, error) { return authors[n], nil }, maintainers)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.thanks(r.Items[1]); got != " Thanks to @kanalia7355 and @pair." {
		t.Errorf("item 2 ends %q", got)
	}
	// A maintainer's pull request thanks nobody, and someone already thanked is not repeated.
	if got := c.thanks(r.Items[2]); got != " Thanks to @kanalia7355 and @pair." {
		t.Errorf("item 3 ends %q", got)
	}
	if got := c.thanks(r.Items[0]); got != "" {
		t.Errorf("an item with no pull request ends %q", got)
	}
	// The closing line has the other pull requests' people: no bot, and nobody an item thanked.
	if want := []string{"zed"}; !reflect.DeepEqual(c.Others, want) {
		t.Errorf("Others = %v, want %v", c.Others, want)
	}
	notes := Notes(r, false, c)
	for _, want := range []string{
		"- **A faster list.** The list opens at once. Thanks to @kanalia7355 and @pair.\n",
		"\nAlso thanks to @zed for their contributions to this release.\n\n## Get it",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes lack %q:\n%s", want, notes)
		}
	}

	if _, err := Thank(r, merged, func(int) (string, error) { return "", errors.New("offline") }, maintainers); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("a failed lookup gives %v", err)
	}
}

func TestPeople(t *testing.T) {
	for in, want := range map[string]string{"a": "@a", "a b": "@a and @b", "a b c": "@a, @b and @c"} {
		if got := people(strings.Fields(in)); got != want {
			t.Errorf("people(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestParseMaintainers(t *testing.T) {
	got, err := parseMaintainers(strings.NewReader("# who\n@Arman  # the first\n\nbea\n"))
	if err != nil || !reflect.DeepEqual(got, map[string]bool{"arman": true, "bea": true}) {
		t.Errorf("parseMaintainers = %v, %v", got, err)
	}
	if _, err := parseMaintainers(strings.NewReader("# nobody\n")); err == nil {
		t.Error("a file that names nobody is read")
	}
}

// The repository's own file names someone, so a release is never thanked to its maintainers.
func TestTheMaintainersFileIsSound(t *testing.T) {
	if _, err := ReadMaintainers(repoRoot(t) + "/contributing/release/maintainers"); err != nil {
		t.Fatal(err)
	}
}
