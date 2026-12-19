// Command changelognotes checks the release files in docs/changelog/ and prints one release's notes,
// the text of its GitHub release. The release workflow runs it for the tag it is building, and
// make release-notes runs it for a person who wants to read the notes before tagging.
//
//	go run ./internal/changelog/changelognotes -version v0.2.0
//
// Without -version it only checks the files.
//
// The notes thank the people of the release's pull requests (entry.md, "Credit"). The pull requests
// are read from git's log since the release before, and the account that opened each from GitHub
// with the gh command, which needs to be signed in or to have GH_TOKEN. -credits=false leaves the
// thanks out and asks nothing of git or GitHub.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dropshelf/dropshelf/internal/changelog"
)

func main() {
	dir := flag.String("dir", "docs/changelog", "the directory of release files")
	docs := flag.String("docs", "docs", "the documentation tree an href leads into")
	tag := flag.String("version", "", "print the notes of this release, such as v0.2.0")
	credits := flag.Bool("credits", true, "thank the people of the release's pull requests")
	repo := flag.String("repo", "dropshelf/dropshelf", "the GitHub repository the pull requests are in")
	maintainers := flag.String("maintainers", "contributing/release/maintainers", "the file of maintainers, who are not thanked")
	flag.Parse()

	releases, err := changelog.Load(*dir, *docs)
	if err != nil {
		fail(err)
	}
	if *tag == "" {
		fmt.Fprintf(os.Stderr, "changelognotes: %d release files in %s are sound\n", len(releases), *dir)
		return
	}
	r, first, ok := changelog.Find(releases, *tag)
	if !ok {
		fail(fmt.Errorf("%s has no changelog entry: write %s before tagging it",
			*tag, filepath.Join(*dir, trimV(*tag)+".json")))
	}
	if newest := releases[0]; newest.Tag() != r.Tag() {
		// A patch to an older line is a release too, so this is said and not refused.
		fmt.Fprintf(os.Stderr, "changelognotes: %s is not the newest entry, which is %s\n", r.Tag(), newest.Tag())
	}
	var c changelog.Credits
	if *credits {
		if c, err = thank(releases, r, *repo, *maintainers); err != nil {
			fail(fmt.Errorf("the credits: %w (run with -credits=false to leave them out)", err))
		}
		if len(c.Others) > 0 {
			fmt.Fprintf(os.Stderr, "changelognotes: thanked only in the closing line, since no item names their pull request: %s\n", strings.Join(c.Others, ", "))
		}
	}
	fmt.Print(changelog.Notes(r, first, c))
}

// thank reads the pull requests merged since the release before r, up to r's tag or, before it is
// made, the checked-out commit, and asks GitHub who opened each.
func thank(releases []changelog.Release, r changelog.Release, repo, maintainersFile string) (changelog.Credits, error) {
	maintainers, err := changelog.ReadMaintainers(maintainersFile)
	if err != nil {
		return changelog.Credits{}, fmt.Errorf("%s: %w", maintainersFile, err)
	}
	upTo := "HEAD"
	if exec.Command("git", "rev-parse", "--verify", "--quiet", r.Tag()+"^{commit}").Run() == nil {
		upTo = r.Tag()
	}
	var merged []changelog.Pull
	if prev := previous(releases, r); prev != "" {
		out, err := exec.Command("git", "log", "--format=%B%x1e", prev+".."+upTo).Output()
		if err != nil {
			return changelog.Credits{}, fmt.Errorf("git log %s..%s: %w", prev, upTo, stderr(err))
		}
		merged = changelog.PullsInLog(string(out))
	}
	author := func(n int) (string, error) {
		out, err := exec.Command("gh", "api", "repos/"+repo+"/pulls/"+strconv.Itoa(n), "--jq", ".user.login").Output()
		if err != nil {
			return "", fmt.Errorf("gh api: %w", stderr(err))
		}
		login := strings.TrimSpace(string(out))
		if login == "" {
			return "", errors.New("GitHub gave no author")
		}
		return login, nil
	}
	return changelog.Thank(r, merged, author, maintainers)
}

// previous is the tag of the release before r, among the files, or none for the first release.
func previous(releases []changelog.Release, r changelog.Release) string {
	for i, x := range releases {
		if x.Tag() == r.Tag() && i+1 < len(releases) {
			return releases[i+1].Tag()
		}
	}
	return ""
}

func stderr(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return err
}

func trimV(tag string) string {
	if len(tag) > 0 && tag[0] == 'v' {
		return tag[1:]
	}
	return tag
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "changelognotes:", err)
	os.Exit(1)
}
