package cli

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dropshelf/dropshelf/internal/client"
	"github.com/dropshelf/dropshelf/internal/migrate"
)

// dropshelf migrate <source> data: moves a page's uploads and documents into its drop. Each thing
// moved is recorded as it is moved, so a run that stops goes on where it was, and one that is
// repeated moves nothing twice. The drop may be in use by then: what is in it is never overwritten.

type dataReport struct {
	Drop        string            `json:"drop"`
	DryRun      bool              `json:"dryRun"`
	Uploads     uploadsMoved      `json:"uploads"`
	Unknown     []unknownPerson   `json:"unknownPeople"`
	Collections []collectionMoved `json:"collections"`
	Notes       []string          `json:"notes,omitempty"`
}

type uploadsMoved struct {
	Moved  int               `json:"moved"`
	Before int               `json:"before"` // by an earlier run
	Left   []migrate.Skipped `json:"left"`
}

type unknownPerson struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Why  string `json:"why"`
}

type collectionMoved struct {
	Name      string            `json:"name"`
	From      string            `json:"from"`
	Moved     int               `json:"moved"`
	Before    int               `json:"before"`
	Given     int               `json:"given"`     // moved before, and to its member's id now
	Updated   int               `json:"updated"`   // moved before, and the ids in it are new
	Importers int               `json:"importers"` // someone's who is a member, and its author is not
	Strangers int               `json:"strangers"` // whose person is no member
	Share     bool              `json:"share"`     // everyone changes it there
	Renamed   []string          `json:"renamed,omitempty"`
	Skipped   []migrate.Skipped `json:"skipped"`
	Left      string            `json:"left,omitempty"` // why none of it is moved
	Notes     []string          `json:"notes,omitempty"`
}

// A mover is one run of the command.
type mover struct {
	*app
	c       *client.Client
	f       *migrate.Folder
	st      *migrate.State
	src     migrate.Source
	drop    *client.Drop
	me      *client.Me
	dry     bool
	maxBody int
	people  map[string]bool
	report  dataReport
}

func (a *app) migrateData(src migrate.Source, args []string) error {
	flags := a.flags("migrate " + src.Name() + " data")
	dry := flags.Bool("dry-run", false, "say what would be moved, and write nothing")
	pos, err := parse(flags, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("name the folder the page was exported to: dropshelf migrate %s data <folder>", src.Name())
	}
	f, st, err := a.scanned(src, pos[0])
	if err != nil {
		return err
	}
	m := &mover{app: a, f: f, st: st, src: src, dry: *dry, people: map[string]bool{}}
	// Everything that can be wrong in the folder is found before the first thing is sent.
	sets, err := src.Documents(f, st)
	if err != nil {
		return folderErr(err)
	}
	known, err := f.People()
	if err != nil {
		return folderErr(err)
	}
	if err := m.open(pos[0]); err != nil {
		return err
	}
	if err := m.settled(); err != nil {
		return err
	}
	if len(sets) > 0 {
		if err := m.canMove(); err != nil {
			return err
		}
	}
	if !m.dry {
		m.st.Drop, m.st.Instance, m.st.DropMade = m.drop.Slug, m.c.BaseURL, m.drop.CreatedAt
	}
	if err := m.stopped(m.uploads()); err != nil {
		return err
	}
	if err := m.stopped(m.match(sets, known)); err != nil {
		return err
	}
	for _, set := range sets {
		if err := m.stopped(m.collection(set)); err != nil {
			return err
		}
	}
	return a.out(m.report, m.text())
}

// scanned opens an export that was scanned, with what the scan recorded. With the error of one that
// was not scanned come the folder and the empty state.
func (a *app) scanned(src migrate.Source, folder string) (*migrate.Folder, *migrate.State, error) {
	f, err := migrate.Open(a.abs(folder))
	if err != nil {
		return nil, nil, folderErr(err)
	}
	if f.Artifact.Source != src.Name() {
		return nil, nil, usage("%s holds a page from %q, not from %s", folder, f.Artifact.Source, src.Name())
	}
	st, err := migrate.LoadState(f.Dir)
	if err != nil {
		return nil, nil, folderErr(err)
	}
	switch {
	case st.Kind == "":
		return f, st, usage("scan the page first: dropshelf migrate %s scan %s", src.Name(), shellQuote(folder))
	case st.Page != f.Artifact.Slug:
		return nil, nil, usage("%s holds another page than the one that was scanned: scan it first: dropshelf migrate %s scan %s", folder, src.Name(), shellQuote(folder))
	case st.Kind == migrate.ExportTyped:
		return nil, nil, usage("this is a %s artifact, which this command does not convert", oneLine(f.Artifact.Type))
	}
	return f, st, nil
}

// open finds the drop: the one named with -d, or the one <folder>/drop is linked to.
func (m *mover) open(folder string) error {
	m.env.Dir = filepath.Join(m.f.Dir, "drop")
	l, err := m.folderLink()
	if err != nil {
		return err
	}
	slug := m.app.drop
	if slug == "" {
		if l == nil {
			return usage("push the rewritten page first, and nothing is published by it: cd %s && dropshelf push --draft --type site --slug <slug>", shellQuote(filepath.Join(folder, "drop")))
		}
		slug = l.Slug
	}
	if m.c, _, err = m.client(); err != nil {
		return err
	}
	if m.st.Drop != "" && m.st.Instance != m.c.BaseURL {
		return movedElsewhere(m.st)
	}
	if m.drop, err = m.c.Drop(m.ctx, slug); err != nil {
		return err
	}
	if m.st.Drop != "" && !m.drop.CreatedAt.Equal(m.st.DropMade) {
		if m.st.Drop == slug {
			return usage("%s is another drop than the one this page was moved to, which is gone. To move the page into this one, delete migration.json, then scan, answer and move again", slug)
		}
		return movedElsewhere(m.st)
	}
	if m.st.Drop != "" && m.st.Drop != slug && m.st.DropMade.IsZero() {
		return movedElsewhere(m.st)
	}
	m.report = dataReport{Drop: slug, DryRun: m.dry, Uploads: uploadsMoved{Left: []migrate.Skipped{}}, Unknown: []unknownPerson{}, Collections: []collectionMoved{}}
	m.me, err = m.c.Me(m.ctx)
	return err
}

func movedElsewhere(st *migrate.State) error {
	return usage("this export was moved to the drop %s on %s, and its ids are that drop's. To move the page to another drop, export it to a new folder", st.Drop, st.Instance)
}

// settled holds the move until the owner has answered everything.
func (m *mover) settled() error {
	if open := m.st.Open(); len(open) > 0 {
		return failure("%s, and nothing is moved before that: %s", decisions(len(open), "still "), strings.Join(open, ", "))
	}
	for _, d := range m.st.Decisions {
		if d.Answer == migrate.AnswerNo {
			return failure("its owner decided not to move this page: %s is answered %s", d.ID, d.Answer)
		}
	}
	return nil
}

// canMove checks that an import of this member's keeps who made each document.
func (m *mover) canMove() error {
	if m.drop.Owner.ID != m.me.ID && !m.me.Admin {
		return failure("only the drop's owner or an admin can move the documents in and keep whose each is: %s has to run this", m.drop.Owner.Name)
	}
	usage, err := m.c.DB(m.ctx, m.drop.Slug)
	if err != nil {
		return err
	}
	if m.maxBody = int(usage.Limits.MaxImportBytes); m.maxBody <= 0 {
		m.maxBody = 1 << 20
	}
	return nil
}

func (m *mover) save() error {
	if m.dry {
		return nil
	}
	return m.st.Save(m.f.Dir)
}

// stopped is an error that ends a run part way, with what it leaves.
func (m *mover) stopped(err error) error {
	if err == nil || m.dry {
		return err
	}
	next := "run it again to go on"
	switch exitFor(err) {
	case ExitLimit:
		next = "make room in the drop or ask an admin for a higher limit, then run it again"
	case ExitUsage:
		return err
	}
	return detailed(fmt.Errorf("%w. What was moved before this is recorded: %s", err, next), map[string]any{"moved": m.report})
}

func (m *mover) uploads() error {
	host := ""
	for _, x := range m.f.Artifact.Assets {
		if m.st.Placed[x.ID] != "" {
			continue // it is a file of the drop, and goes with the push
		}
		if m.st.IDs[x.ID] != "" {
			m.report.Uploads.Before++
			continue
		}
		at := filepath.Join(m.f.Dir, filepath.FromSlash(x.File))
		why, err := unfit(at, x.SHA256)
		if err != nil {
			return err
		}
		if why != "" {
			delete(m.st.Refused, x.ID) // what is wrong now is the file, which can be put right
			if err := m.save(); err != nil {
				return err
			}
			m.report.Uploads.Left = append(m.report.Uploads.Left, migrate.Skipped{Path: x.File, Why: why})
			continue
		}
		if !m.dry {
			if host == "" {
				if host, err = m.dropHost(m.c, m.drop, ""); err != nil {
					return err
				}
			}
			up, err := m.uploadAssetFile(m.c, host, at, filepath.Base(at), x.ContentType)
			if why := refusedFile(err); why != "" {
				m.report.Uploads.Left = append(m.report.Uploads.Left, migrate.Skipped{Path: x.File, Why: why})
				if m.st.Refused == nil {
					m.st.Refused = map[string]string{}
				}
				m.st.Refused[x.ID] = why
				if err := m.save(); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return fmt.Errorf("%s: %w", oneLine(x.File), err)
			}
			m.st.IDs[x.ID] = up.ID
			delete(m.st.Refused, x.ID)
			if err := m.save(); err != nil {
				return err
			}
		}
		m.report.Uploads.Moved++
	}
	return nil
}

// refusedFile is why the instance does not take this file, when no other try can change that.
func refusedFile(err error) string {
	var p *client.Problem
	if !errors.As(err, &p) || !slices.Contains([]int{413, 415, 422}, p.Status) {
		return ""
	}
	if p.Detail != "" {
		return p.Detail
	}
	return p.Error()
}

// unfit is why the file at path is not the upload it is said to be.
func unfit(path, sha string) (string, error) {
	i, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "it is not in the folder: save it there, then run this again", nil
	case err != nil:
		return "", err
	case !i.Mode().IsRegular():
		return "it is not a file", nil
	case sha == "":
		return "", nil
	}
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, in); err != nil {
		return "", err
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), sha) {
		return "it is not the file the platform has, by its sha256: save it again, then run this again", nil
	}
	return "", nil
}

// match finds the member each person in the documents is, by an email that is theirs to the letter.
// That holds for the one who exported the page too: whoever is signed in here can be someone else.
func (m *mover) match(sets []migrate.Documents, known map[string]migrate.Person) error {
	var docs []migrate.Doc
	given := false
	for _, set := range sets {
		if m.leaves(set.Collection) == "" {
			docs = append(docs, set.Docs...)
		}
		given = given || len(m.st.Imported[set.Collection.Name]) > 0
	}
	exporter := m.f.Artifact.ExportedBy
	ids := slices.Collect(maps.Keys(known))
	if exporter != "" {
		ids = append(ids, exporter)
	}
	found := m.src.People(docs, ids)
	for _, id := range slices.Concat(ids, found) {
		m.people[id] = true
	}
	for _, id := range found {
		who, had := known[id], m.st.IDs[id]
		email := strings.TrimSpace(who.Email)
		why := "people.json has no email for them"
		if email == "" {
			if id == exporter {
				why += fmt.Sprintf(". They saved the page: if they are you, their email here is %s", m.me.Email)
			}
		} else {
			member, not, err := m.member(email)
			if err != nil {
				return err
			}
			if member != "" && had != "" && member != had && given {
				return usage("people.json says %s is %s, and what is theirs was given to another member before. This command takes no document back from anyone, and nothing was changed. Put the email back that was there, or start over: remove the drop and push it again, delete migration.json, then scan, answer and move", oneLine(id), oneLine(email))
			}
			if member != "" {
				had = member
				m.st.IDs[id] = member
			}
			why = not
			if member == "" && had != "" {
				m.report.Notes = append(m.report.Notes, fmt.Sprintf("%s: %s. What is theirs stays with the member it was given to.", id, not))
			}
		}
		if had == "" {
			m.report.Unknown = append(m.report.Unknown, unknownPerson{ID: id, Name: who.Name, Why: why})
		}
	}
	return m.save()
}

// member is the id of the member with the email, or why there is none to name.
func (m *mover) member(email string) (id, why string, err error) {
	if strings.EqualFold(email, m.me.Email) {
		return m.me.ID, "", nil
	}
	list, err := m.c.Invitable(m.ctx, email)
	if err != nil {
		return "", "", err
	}
	for _, x := range list {
		if strings.EqualFold(x.Email, email) {
			return x.ID, "", nil
		}
	}
	// The instance names this many at most, so the one meant can be among those it did not name.
	if len(list) >= 8 {
		return "", "too many members match " + email + " to tell which one it is", nil
	}
	return "", "no member here has " + email, nil
}

// leaves is why the documents of a collection stay behind, by its owner's decision.
func (m *mover) leaves(c migrate.Collection) string { return staysBehind(m.st, c) }

func staysBehind(st *migrate.State, c migrate.Collection) string {
	i := slices.IndexFunc(st.Decisions, func(d migrate.Decision) bool { return d.ID == c.Decision })
	if i < 0 {
		return ""
	}
	switch st.Decisions[i].Answer {
	case migrate.AnswerBrowser:
		return "kept in each visitor's browser, as its owner decided"
	case migrate.AnswerLeaveOut:
		return "left out, as its owner decided"
	}
	return ""
}

// A moving is one document on its way: where it was, and its line of the import.
type moving struct {
	sourceID, path string
	line           map[string]any
}

// notThere is a rev no document has. A line with it makes a document and never changes one: the
// import takes it for a document read long ago, and refuses when another one is stored.
const notThere = 1<<53 - 1

func (m *mover) collection(set migrate.Documents) error {
	c := set.Collection
	out := collectionMoved{Name: c.Name, From: c.Path, Share: c.Share, Skipped: []migrate.Skipped{}}
	defer func() { m.report.Collections = append(m.report.Collections, out) }()
	had := map[string]bool{}
	for _, x := range m.st.Imported[c.Name] {
		had[x.Path] = true
	}
	out.Before = len(had)
	if why := m.leaves(c); why != "" {
		return m.stays(c.Name, why, &out)
	}
	conv := migrate.Convert(c, set.Docs, m.st.IDs, m.people)
	out.Renamed, out.Strangers = conv.Renamed, conv.Strangers
	for _, x := range conv.Skipped {
		if !had[x.Path] {
			out.Skipped = append(out.Skipped, x)
		}
	}
	if err := m.adopt(c.Name, conv, had); err != nil {
		return err
	}
	out.Before = len(had)
	if len(had) > 0 {
		if err := m.refresh(set, &out); err != nil {
			return err
		}
	}
	var list []moving
	for i, line := range conv.Lines {
		if !had[conv.Paths[i]] {
			line["rev"] = notThere
			list = append(list, moving{conv.SourceIDs[i], conv.Paths[i], line})
		}
	}
	err := m.send(c.Name, list, 0, func(sent []moving) error {
		out.Moved += len(sent)
		for _, x := range sent {
			m.st.Imported[c.Name] = append(m.st.Imported[c.Name], migrate.ImportedDoc{SourceID: x.sourceID, Path: x.path, ID: x.line["id"].(string)})
		}
		return m.save()
	}, func(x moving, why string) { out.Skipped = append(out.Skipped, migrate.Skipped{Path: x.path, Why: why}) })
	if err != nil {
		return err
	}
	delete(m.st.Left, c.Name)
	for _, x := range out.Skipped {
		if m.st.Left == nil {
			m.st.Left = map[string][]string{}
		}
		m.st.Left[c.Name] = append(m.st.Left[c.Name], x.Path)
	}
	return m.save()
}

// adopt records the documents that are in the drop under the id they had there, and that no run
// recorded: the answer to the import that made them was lost. They are then given to their people like
// any other that was moved before, and not sent once more under another id.
func (m *mover) adopt(coll string, conv migrate.Converted, had map[string]bool) error {
	old := map[string]int{}
	for i, line := range conv.Lines {
		if !had[conv.Paths[i]] && line["id"] != conv.SourceIDs[i] {
			old[conv.SourceIDs[i]] = i
		}
	}
	if len(old) == 0 {
		return nil
	}
	return m.each(coll, func(d map[string]any) {
		id, _ := d["id"].(string)
		if i, ok := old[id]; ok {
			had[conv.Paths[i]] = true
			m.st.Imported[coll] = append(m.st.Imported[coll], migrate.ImportedDoc{SourceID: id, Path: conv.Paths[i], ID: id})
		}
	})
}

// stays is a collection whose owner keeps it out of the drop, for the reason why. What was moved
// under another answer is in the drop still, where everyone reads it, so that is said and not hidden.
func (m *mover) stays(coll, why string, out *collectionMoved) error {
	still := 0
	if out.Before > 0 {
		moved := map[string]bool{}
		for _, x := range m.st.Imported[coll] {
			moved[x.ID] = true
		}
		if err := m.each(coll, func(d map[string]any) {
			if id, _ := d["id"].(string); moved[id] {
				still++
			}
		}); err != nil {
			return err
		}
	}
	if still > 0 {
		were := "were"
		if still == 1 {
			were = "was"
		}
		out.Notes = append(out.Notes, fmt.Sprintf("it is to be %s, and %s of it %s moved before: everyone who can open the drop reads what is there. To take it out: dropshelf db wipe %s --yes -d %s, then run this again",
			why, count(still, "document", "documents"), were, coll, m.drop.Slug))
		return nil
	}
	out.Left, out.Before = why, 0
	delete(m.st.Imported, coll)
	delete(m.st.Left, coll)
	return m.save()
}

const otherThere = "the drop already has a document with its id, and it is another one: that one is kept"

// send imports documents in parts no larger than the instance takes, each checked by a dry run first.
// most is how many go in one part, 0 for any number; a part that the drop has no room for is then
// halved, since what follows it makes room. One the import refuses is left out and the others go: left is told why, and sent of each part.
func (m *mover) send(coll string, list []moving, most int, sent func([]moving) error, left func(moving, string)) error {
	for len(list) > 0 {
		var body bytes.Buffer
		n := 0
		for ; n < len(list) && (most == 0 || n < most); n++ {
			b, err := client.Encode(list[n].line)
			if err != nil {
				return err
			}
			if n > 0 && body.Len()+len(b) > m.maxBody {
				break
			}
			body.Write(b)
		}
		part := list[:n]
		r, err := m.c.Import(m.ctx, m.drop.Slug, coll, body.Bytes(), true, false)
		if err == nil && r.Status == 200 && !m.dry {
			r, err = m.c.Import(m.ctx, m.drop.Slug, coll, body.Bytes(), false, false)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", coll, err)
		}
		if r.Status == 200 {
			if err := sent(part); err != nil {
				return err
			}
			list = list[n:]
			continue
		}
		why := map[int]string{}
		for _, e := range r.Errors {
			why[e.Line-1] = e.Reason
		}
		for _, x := range r.Conflicts {
			if i := slices.IndexFunc(part, func(y moving) bool { return y.line["id"] == x.ID }); i >= 0 && why[i] == "" {
				why[i] = otherThere
			}
		}
		if len(why) == 0 {
			if r.Status == 507 && most > 0 && n > 1 {
				most = n / 2
				continue
			}
			if r.Status == 507 {
				return &exitError{code: ExitLimit, msg: fmt.Sprintf("%s: the drop would be over its limit of %s", coll, client.Val(r.Quota))}
			}
			return failure("%s: the import was refused and did not say why", coll)
		}
		var keep []moving
		for i, x := range part {
			if why[i] != "" {
				left(x, why[i])
			} else {
				keep = append(keep, x)
			}
		}
		list = append(keep, list[n:]...)
	}
	return nil
}

// refresh gives documents moved before the ids found since: the one that was named after a person who
// was not known is moved to their id, and a field that names one is rewritten. It starts from what is
// in the drop now, so nothing anyone changed since is lost.
func (m *mover) refresh(set migrate.Documents, out *collectionMoved) error {
	coll, records := set.Collection.Name, m.st.Imported[set.Collection.Name]
	source := map[string]migrate.Doc{}
	for _, d := range set.Docs {
		source[d.Path] = d
	}
	now := map[string]map[string]any{}
	if err := m.each(coll, func(d map[string]any) {
		if id, ok := d["id"].(string); ok {
			now[id] = d
		}
	}); err != nil {
		return err
	}
	recorded := map[string]int{}
	for i, x := range records {
		recorded[x.ID] = i
	}
	// both says that a member has two documents that were one person's, or two people's, there.
	both := func(old, id string) {
		out.Notes = append(out.Notes, fmt.Sprintf("%s is %s's, who has another one in the drop, so both are kept. Look at both, and to remove this one: dropshelf db rm %s %s --yes -d %s", old, id, coll, old, m.drop.Slug))
	}
	taken := map[string]bool{}
	var list []moving
	for i, x := range records {
		d, ok := source[x.Path]
		if !ok {
			continue
		}
		if to := migrate.Rewritten(d.ID, m.st.IDs); now[x.ID] == nil && now[to] != nil {
			// A run that stopped after the move and before its record.
			if _, other := recorded[to]; !other {
				x.ID, records[i].ID, recorded[to] = to, to, i
			}
		}
		doc := now[x.ID]
		if doc == nil {
			continue
		}
		line, changed, why := migrate.Refresh(set.Collection, doc, d, m.st.IDs, m.people)
		if line["id"] == x.ID && line["createdBy"] != doc["createdBy"] && doc["createdBy"] == m.me.ID {
			out.Importers++
		}
		id := line["id"].(string)
		switch {
		case !changed:
			continue
		case why != "":
			out.Notes = append(out.Notes, d.Path+" keeps the old ids: "+why)
			continue
		case id != x.ID && taken[id]:
			both(x.ID, id)
			continue
		}
		taken[id] = true
		line["rev"] = notThere
		if id == x.ID {
			line["rev"] = revOf(doc)
		}
		list = append(list, moving{x.ID, d.Path, line})
	}
	return m.send(coll, list, maxDelete, func(sent []moving) error {
		var old []client.DeleteDocumentsDocuments
		for _, x := range sent {
			if x.line["id"] == x.sourceID {
				out.Updated++
				continue
			}
			if x.line["createdBy"] == now[x.sourceID]["createdBy"] {
				out.Updated++ // its id only holds the person's, so it is nobody's own
			} else {
				out.Given++
			}
			rev := revOf(now[x.sourceID])
			old = append(old, client.DeleteDocumentsDocuments{ID: x.sourceID, Rev: &rev})
		}
		if m.dry {
			return nil
		}
		if len(old) > 0 {
			r, err := m.c.DeleteDocs(m.ctx, m.drop.Slug, coll, nil, old, false)
			if err != nil {
				return err
			}
			if r.Status == 409 {
				return failure("%s: a document changed while it was given to its member", coll)
			}
		}
		for _, x := range sent {
			records[recorded[x.sourceID]].ID = x.line["id"].(string)
		}
		return m.save()
	}, func(x moving, why string) {
		if id := x.line["id"].(string); why == otherThere && id != x.sourceID {
			both(x.sourceID, id)
			return
		}
		out.Notes = append(out.Notes, x.path+" keeps the old ids: "+why)
	})
}

// revOf is the rev of a document as an export gives it.
func revOf(doc map[string]any) int64 {
	n, _ := doc["rev"].(json.Number)
	rev, _ := n.Int64()
	return rev
}

// each reads the documents of a collection as they are in the drop.
func (m *mover) each(coll string, do func(map[string]any)) error {
	in, err := m.c.Export(m.ctx, m.drop.Slug, coll)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var d map[string]any
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.UseNumber()
			if derr := dec.Decode(&d); derr != nil {
				return fmt.Errorf("%s: the export could not be read: %w", coll, derr)
			}
			do(d)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// count is n things, in words.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func (m *mover) text() string {
	var b strings.Builder
	line := func(format string, args ...any) {
		for i, x := range args {
			if s, ok := x.(string); ok {
				args[i] = oneLine(s)
			}
		}
		fmt.Fprintf(&b, format+"\n", args...)
	}
	moved := "moved"
	if m.dry {
		moved = "to move"
		line("Nothing was written. Without --dry-run, this goes into %s:", m.drop.Slug)
	}
	up := m.report.Uploads
	if up.Moved+up.Before+len(up.Left) > 0 {
		said := "no uploads to move"
		if up.Moved > 0 {
			said = count(up.Moved, "upload", "uploads") + " " + moved
		}
		if up.Before > 0 {
			said += fmt.Sprintf(", %d moved before", up.Before)
		}
		line("%s", said)
		for _, x := range up.Left {
			line("  left behind: %s: %s", x.Path, x.Why)
		}
	}
	for _, c := range m.report.Collections {
		if c.Left != "" {
			line("%s stays behind: %s", c.Name, c.Left)
			continue
		}
		said := "nothing to move"
		if c.Moved > 0 {
			said = count(c.Moved, "document", "documents") + " " + moved
		}
		if c.Before > 0 {
			said += ", " + count(c.Before, "document", "documents") + " moved before"
		}
		if c.Given == 1 {
			said += ", 1 given to its member"
		} else if c.Given > 1 {
			said += fmt.Sprintf(", %d given to their members", c.Given)
		}
		if c.Updated > 0 {
			said += fmt.Sprintf(", %d updated with the ids found since", c.Updated)
		}
		line("%s: %s", c.Name, said)
		for _, x := range c.Skipped {
			line("  left behind: %s: %s", x.Path, x.Why)
		}
		if c.Importers == 1 {
			line("  1 document keeps you as its author, since it was moved before its person was known: they cannot change it")
		} else if c.Importers > 1 {
			line("  %d documents keep you as their author, since they were moved before their people were known: those cannot change them", c.Importers)
		}
		for _, n := range c.Notes {
			line("  %s", n)
		}
		for _, k := range c.Renamed {
			line("  the field %s is _%s here: a document in a drop has its own %s", k, k, k)
		}
		if c.Share {
			line("  everyone changes it there. For that here: dropshelf db share %s -d %s", c.Name, m.drop.Slug)
		}
	}
	for _, n := range m.report.Notes {
		line("%s", n)
	}
	if len(m.report.Unknown) > 0 {
		line("\nPeople who are not known here:")
		for _, p := range m.report.Unknown {
			who := p.ID
			if p.Name != "" {
				who = p.Name + " (" + p.ID + ")"
			}
			line("  %s: %s", who, p.Why)
		}
		for _, c := range m.report.Collections {
			switch {
			case c.Strangers == 1:
				line("%s: 1 document belongs to someone who is not a member here. You are its author here, so they cannot change it, and a page that counts each person's own leaves it out.", c.Name)
			case c.Strangers > 1:
				line("%s: %d documents belong to people who are not members here. You are their author here, so those cannot change them, and a page that counts each person's own leaves them out.", c.Name, c.Strangers)
			}
		}
		line("Add an email to people.json and run this again, and what is theirs is given to them.")
	}
	if b.Len() == 0 {
		return "The page has no uploads and no documents to move."
	}
	return b.String()
}
