package migrate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// The kinds of a call site.
const (
	KindMapped     = "mapped"     // it has a counterpart here
	KindDecision   = "decision"   // the owner has to decide
	KindLost       = "lost"       // nothing here does it
	KindUnresolved = "unresolved" // the scan cannot say what it is
)

// The kinds of an export.
const (
	ExportPlain     = "plain"     // a page that asks the platform for nothing
	ExportAPI       = "api"       // a page that uses the platform's page API
	ExportDashboard = "dashboard" // a dashboard, whose queries are stored as documents
	ExportTyped     = "typed"     // an artifact of a type that is not converted
)

// A CallSite is one call on the platform's page API. File is relative to the scanned directory.
type CallSite struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Call    string `json:"call"`
	Row     string `json:"row,omitempty"` // the call table's row, empty when none fits
	Becomes string `json:"becomes"`
	Kind    string `json:"kind"`
}

// A Collection is one of the page's collections: Path on the platform, Name here.
type Collection struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Rule     string `json:"rule,omitempty"` // the access rule as declared
	Becomes  string `json:"becomes,omitempty"`
	Share    bool   `json:"share,omitempty"` // it needs dropshelf db share
	Private  bool   `json:"private,omitempty"`
	Decision string `json:"decision,omitempty"` // a Decision's ID
}

// The states of a connector.
const (
	ConnectorMatched = "matched"
	ConnectorSeveral = "several"
	ConnectorNone    = "none"
	ConnectorUnknown = "unknown"
	ConnectorRemoved = "removed" // its owner leaves out what it is for
)

// A Connector is a server the page calls, and the source of the instance that answers for it.
type Connector struct {
	Server     string   `json:"server"`
	Tools      []string `json:"tools"`
	State      string   `json:"state"`
	Source     string   `json:"source,omitempty"`
	SQL        bool     `json:"sql,omitempty"` // the source is a database, which is asked in SQL
	Candidates []string `json:"candidates,omitempty"`
	// Asked is set when the owner's answer does not hold any more: one source that fits is then not
	// taken without asking, since they may have passed it over.
	Asked bool `json:"asked,omitempty"`
}

// A Decision is something only the page's owner can settle.
type Decision struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	About    string   `json:"about,omitempty"`
	Question string   `json:"question"`
	Answers  []string `json:"answers"`
	Answer   string   `json:"answer,omitempty"`
}

// An ImportedDoc is a document that was imported: its id on the platform, and its id here.
type ImportedDoc struct {
	SourceID string `json:"sourceId"`
	Path     string `json:"path"` // there, which tells two with one id apart
	ID       string `json:"id"`
}

// State is migration.json: what the scan found, what the owner answered, and what was moved.
type State struct {
	Version  int    `json:"version"`
	Page     string `json:"page,omitempty"` // the platform's id of the page
	Source   string `json:"source"`
	Kind     string `json:"kind"`
	Drop     string `json:"drop,omitempty"`
	Instance string `json:"instance,omitempty"` // the one the drop is on, whose ids IDs holds
	// DropMade is when the drop was made. One with the name it had can be another drop.
	DropMade    time.Time    `json:"dropMade,omitzero"`
	Sites       []CallSite   `json:"sites,omitempty"`
	Collections []Collection `json:"collections,omitempty"`
	Connectors  []Connector  `json:"connectors,omitempty"`
	Decisions   []Decision   `json:"decisions,omitempty"`
	// IDs are the platform's ids of people and uploads, and what each is here.
	IDs map[string]string `json:"ids"`
	// Imported are the documents moved, by the collection's name here.
	Imported map[string][]ImportedDoc `json:"imported"`
	// Left are the paths of the documents that the last move left behind and said why, by the same.
	Left map[string][]string `json:"left,omitempty"`
	// Refused are the uploads the instance does not take, by their ids there, and why.
	Refused map[string]string `json:"refused,omitempty"`

	// Placed are the uploads that are only the data of a dashboard, by their ids there, and the sha256 of
	// each. They are pushed with the page as a file, or a query stands for them, so none is uploaded here.
	Placed map[string]string `json:"placed,omitempty"`
	// Written are the files of the drop that scans wrote, and the sha256 of each as it was written.
	Written map[string]string `json:"written,omitempty"`

	// listed are the instance's sources, when the scan could ask for them.
	listed map[string]InstanceSource
}

const (
	stateFile    = "migration.json"
	stateVersion = 1
)

// NewState is a state with nothing in it.
func NewState() *State {
	return &State{Version: stateVersion, IDs: map[string]string{}, Imported: map[string][]ImportedDoc{}}
}

// LoadState reads the folder's migration.json, or answers an empty state when there is none.
func LoadState(dir string) (*State, error) {
	b, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return nil, err
	}
	s := &State{}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, &FolderError{File: stateFile, Msg: "cannot be read: " + err.Error()}
	}
	switch {
	case s.Version > stateVersion:
		return nil, &FolderError{File: stateFile, Msg: "was written by a newer dropshelf: run dropshelf upgrade"}
	case s.Version < 1:
		return nil, &FolderError{File: stateFile, Msg: "has no version: it is not a file dropshelf migrate wrote"}
	}
	if s.IDs == nil {
		s.IDs = map[string]string{}
	}
	if s.Imported == nil {
		s.Imported = map[string][]ImportedDoc{}
	}
	return s, nil
}

// Save writes the folder's migration.json whole: a temporary file beside it, then a rename, so a
// write cut short leaves the one before.
func (s *State) Save(dir string) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, stateFile+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b.Bytes())
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, stateFile))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
