package cli

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dropshelf/dropshelf/internal/client"
)

// dropshelf comments (design 2026-11-14 section 1): a drop's feedback, by the number every comment
// has on its drop (#4), so an agent reads change requests, answers them and resolves them where the
// people who wrote them see it.

func init() {
	commands["comments"] = command{(*app).comments, "a drop's feedback: comments [--all] | comments add <text> [--change-request] [--on SELECTOR] | comments reply <n> <text> [--resolve] | comments resolve <n,...> [--reopen]"}
}

func (a *app) comments(args []string) error {
	sub, rest := a.subcommand(args)
	switch sub {
	case "":
		return a.commentsList(args)
	case "add":
		return a.commentsAdd(rest)
	case "reply":
		return a.commentsReply(rest)
	case "resolve":
		return a.commentsResolve(rest)
	}
	return usage("unknown comments command %q: comments, comments add <text>, comments reply <n> <text>, comments resolve <n,...>", sub)
}

func (a *app) commentsList(args []string) error {
	fs := a.flags("comments")
	all := fs.Bool("all", false, "every comment, conversation and resolved ones included, not only the open change requests")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	list, err := c.Comments(a.ctx, slug, *all)
	if err != nil {
		return err
	}
	if list == nil {
		list = []client.Comment{}
	}
	var text strings.Builder
	for _, x := range list {
		a.writeThread(&text, x)
	}
	switch {
	case len(list) == 0 && *all:
		text.WriteString("No comments on " + slug + ".")
	case len(list) == 0:
		text.WriteString("No open change requests on " + slug + ".")
	case *all:
		text.WriteString(plural(len(list), "1 comment", strconv.Itoa(len(list))+" comments") + " on " + slug + ".")
	default:
		text.WriteString(plural(len(list), "1 open change request", strconv.Itoa(len(list))+" open change requests") + " on " + slug + ".")
	}
	return a.out(list, text.String())
}

// writeThread writes a top-level comment, its pin and its replies, as comments lists them.
func (a *app) writeThread(w io.Writer, x client.Comment) {
	head := fmt.Sprintf("#%d  %s, %s", val(x.Number), x.Author.Display(), ago(a.env.Now(), x.CreatedAt))
	if x.Version != nil {
		head += fmt.Sprintf(", on v%d", *x.Version)
	}
	if x.ChangeRequest {
		head += ", change request"
	}
	if x.Resolved != nil {
		head += ", resolved by " + x.Resolved.By.Display()
	}
	_, _ = fmt.Fprintln(w, head)
	if where := pinWhere(x.Anchor); where != "" {
		_, _ = fmt.Fprintln(w, indent(where, "    "))
	}
	_, _ = fmt.Fprintln(w, indent(x.Body, "    "))
	if line := reactionLine(x.Reactions); line != "" {
		_, _ = fmt.Fprintln(w, indent(line, "    "))
	}
	for _, r := range x.Replies {
		_, _ = fmt.Fprintf(w, "      ↳ %s, %s: %s\n", r.Author.Display(), ago(a.env.Now(), r.CreatedAt), indent(r.Body, "        ")[8:])
		if line := reactionLine(r.Reactions); line != "" {
			_, _ = fmt.Fprintln(w, indent(line, "        "))
		}
	}
}

// reactionGlyphs is each reaction name's emoji, as the web app draws it (web/src/lib/reactions.ts).
var reactionGlyphs = map[string]string{
	"thumbsup": "👍", "heart": "❤️", "laugh": "😂", "tada": "🎉",
	"surprised": "😮", "eyes": "👀", "pray": "🙏", "rocket": "🚀",
}

// reactionLine is a comment's reactions in one compact line, such as "👍 2  🎉 1", in the order
// the API sends them. "" when there are none, so the listing is unchanged without reactions.
func reactionLine(reactions []client.Reaction) string {
	var parts []string
	for _, r := range reactions {
		if r.Count <= 0 {
			continue
		}
		glyph, ok := reactionGlyphs[r.Emoji]
		if !ok {
			glyph = r.Emoji
		}
		parts = append(parts, glyph+" "+strconv.Itoa(r.Count))
	}
	return strings.Join(parts, "  ")
}

func val(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

// indent puts prefix before every line of s.
func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+prefix)
}

// pinWords names the elements a pin is most often on; any other is "the <tag>".
var pinWords = map[string]string{
	"h1": "the heading", "h2": "the heading", "h3": "the heading", "h4": "the heading", "h5": "the heading", "h6": "the heading",
	"img": "the image", "picture": "the image", "svg": "the image", "button": "the button", "a": "the link", "p": "the paragraph",
	"li": "the list item", "table": "the table", "td": "the table cell", "th": "the table heading", "input": "the field",
	"textarea": "the field", "select": "the menu", "video": "the video", "nav": "the menu", "form": "the form",
}

// pinMaxText is how much of the pinned element's text pinWhere shows, and pinMaxSelector the longest
// selector it shows.
const (
	pinMaxText     = 60
	pinMaxSelector = 60
)

// pinWhere is where a pinned comment points, in words: on /, the heading "Team lunch". "" without a pin.
func pinWhere(p *client.Anchor) string {
	if p == nil {
		return ""
	}
	first := pinElement(p.Tag, p.Text, p.Selector)
	if len(p.Additional) == 0 {
		return "on " + p.Path + ", " + first
	}
	spots := []string{first}
	for _, spot := range p.Additional {
		spots = append(spots, pinElement(spot.Tag, spot.Text, spot.Selector))
	}
	return fmt.Sprintf("on %s, %d spots\n  %s", p.Path, len(spots), strings.Join(spots, "\n  "))
}

func pinElement(tag, text, selector string) string {
	if tag == "html" || tag == "body" {
		// A pin on the page itself: its text is the whole page's.
		return "the page"
	}
	s, ok := pinWords[tag]
	if !ok {
		s = "the " + tag
	}
	if t := strings.TrimSpace(text); t != "" {
		if utf8.RuneCountInString(t) > pinMaxText {
			t = string([]rune(t)[:pinMaxText]) + "..."
		}
		s += ` "` + t + `"`
	}
	// A selector that names an id or a class is something to search the page's source for; a path
	// of nth-of-type steps is not.
	if strings.ContainsAny(selector, "#.") && len(selector) <= pinMaxSelector {
		s += " (" + selector + ")"
	}
	return s
}

// parseNumbers reads comment numbers as people write them: 4,5,6 or #4, one each, in order.
func parseNumbers(s string) ([]int, error) {
	var out []int
	seen := map[int]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimPrefix(strings.TrimSpace(part), "#")
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 || strings.HasPrefix(part, "+") {
			return nil, usage("%q is not a comment number: give them as 4 or 4,5,6", s)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// numbered is the drop's top-level comments by number, every one, resolved and conversation included.
func (a *app) numbered(c *client.Client, slug string) (map[int]client.Comment, error) {
	list, err := c.Comments(a.ctx, slug, true)
	if err != nil {
		return nil, err
	}
	out := map[int]client.Comment{}
	for _, x := range list {
		if x.Number != nil {
			out[*x.Number] = x
		}
	}
	return out, nil
}

// checkChangeRequests refuses, naming every one, numbers that are not change requests on the drop,
// or, with open, not open ones; nothing is written before it passes.
func (a *app) checkChangeRequests(c *client.Client, slug string, numbers []int, open bool) (map[int]client.Comment, error) {
	byNumber, err := a.numbered(c, slug)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, n := range numbers {
		x, ok := byNumber[n]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("there is no comment #%d on %s", n, slug))
		case !x.ChangeRequest:
			problems = append(problems, fmt.Sprintf("#%d is not a change request, and only change requests are resolved", n))
		case open && x.Resolved != nil:
			problems = append(problems, fmt.Sprintf("#%d is resolved already", n))
		}
	}
	if len(problems) > 0 {
		return nil, usage("%s; nothing was changed", strings.Join(problems, "; "))
	}
	return byNumber, nil
}

// numberList is #4, #5 and #6.
func numberList(ns []int) string {
	sorted := append([]int(nil), ns...)
	sort.Ints(sorted)
	var parts []string
	for _, n := range sorted {
		parts = append(parts, "#"+strconv.Itoa(n))
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// textArg is a comment's text as the command line gives it: the argument itself, or stdin for "-".
// Empty text is refused; what names it in the refusal, "comment" or "reply".
func (a *app) textArg(s, what string) (string, error) {
	if s == "-" {
		b, err := io.ReadAll(a.input())
		if err != nil {
			return "", err
		}
		s = string(b)
	}
	if strings.TrimSpace(s) == "" {
		return "", usage("the %s is empty", what)
	}
	return s, nil
}

// commentsAdd writes a comment on the drop: conversation, or with --change-request something to fix.
func (a *app) commentsAdd(args []string) error {
	fs := a.flags("comments add")
	request := fs.Bool("change-request", false, "ask for a fix: a change request stays open until someone resolves it")
	on := fs.String("on", "", "pin the comment to an element of the live page, named by a CSS selector such as '#title'")
	page := fs.String("page", "", "with --on, the page the element is on; / when omitted")
	tag := fs.String("tag", "", "with --on, the element's tag name, for one the page's script draws, which the CLI cannot see")
	pinned := fs.String("text", "", "with --on, how the element's text starts as a visitor sees it: the pin then shows only on an element whose text starts so, and follows it if the selector breaks")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *on == "" && (*page != "" || *tag != "" || *pinned != "") {
		return usage("--page, --tag and --text go with --on, which names the element to pin the comment to")
	}
	if len(pos) != 1 {
		return usage(`comments add takes the text: dropshelf comments add "The footer overlaps the form" --change-request (or - to read the text from stdin)`)
	}
	body, err := a.textArg(pos[0], "comment")
	if err != nil {
		return err
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	var anchor *client.Anchor
	checked := true
	if *on != "" {
		// The pin is settled before the comment is written: a selector that finds nothing posts nothing.
		if anchor, checked, err = a.pinFor(c, slug, *on, *page, *tag, *pinned); err != nil {
			return err
		}
	}
	x, err := c.AddComment(a.ctx, slug, body, *request, anchor)
	if p, ok := err.(*client.Problem); ok && anchor != nil && p.Status == http.StatusBadRequest && p.Title == "Invalid anchor" {
		return failure("this instance does not take a pin placed from the CLI yet, so the comment was not posted; post it without --on, or pin it in the dashboard")
	}
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Added #%d on %s", val(x.Number), slug)
	if x.ChangeRequest {
		text += ", a change request"
	}
	if where := pinWhere(x.Anchor); where != "" {
		text += ", pinned " + where
	}
	if !checked {
		a.note("The page as the drop serves it has no element for %s, so the pin is on your word: it shows once the page's script has drawn the element.", *on)
	}
	return a.out(x, text+".")
}

func (a *app) commentsReply(args []string) error {
	fs := a.flags("comments reply")
	resolve := fs.Bool("resolve", false, "also resolve it, when it is a change request")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usage(`comments reply takes a number and the text: dropshelf comments reply 4 "Fixed in v7" (or - to read the text from stdin)`)
	}
	ns, err := parseNumbers(pos[0])
	if err != nil {
		return err
	}
	if len(ns) != 1 {
		return usage("comments reply answers one comment at a time")
	}
	body, err := a.textArg(pos[1], "reply")
	if err != nil {
		return err
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	byNumber, err := a.numbered(c, slug)
	if err != nil {
		return err
	}
	n := ns[0]
	x, ok := byNumber[n]
	if !ok {
		return usage("there is no comment #%d on %s", n, slug)
	}
	r, err := c.Reply(a.ctx, slug, client.CommentRef(n), body)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Replied to #%d.", n)
	out := map[string]any{"reply": r, "resolved": false}
	if *resolve {
		if !x.ChangeRequest {
			a.note("#%d is not a change request, so it was not resolved; only change requests are.", n)
		} else {
			if _, err := c.Resolve(a.ctx, slug, client.CommentRef(n), false); err != nil {
				// The reply is in: saying so keeps a retry from posting it twice.
				return detailed(failure("replied to #%d, but resolving it failed (%v); dropshelf comments resolve %d resolves it", n, err, n), out)
			}
			text = fmt.Sprintf("Replied to #%d and resolved it.", n)
			out["resolved"] = true
		}
	}
	return a.out(out, text)
}

func (a *app) commentsResolve(args []string) error {
	fs := a.flags("comments resolve")
	reopen := fs.Bool("reopen", false, "reopen them instead")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("comments resolve takes the numbers: dropshelf comments resolve 4 or 4,5,6")
	}
	ns, err := parseNumbers(pos[0])
	if err != nil {
		return err
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	if _, err := a.checkChangeRequests(c, slug, ns, false); err != nil {
		return err
	}
	var done []*client.Comment
	for _, n := range ns {
		x, err := c.Resolve(a.ctx, slug, client.CommentRef(n), *reopen)
		if err != nil {
			return err
		}
		done = append(done, x)
	}
	verb := "Resolved"
	if *reopen {
		verb = "Reopened"
	}
	return a.out(done, verb+" "+numberList(ns)+".")
}
