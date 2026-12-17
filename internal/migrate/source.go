// Package migrate moves a page from another platform to a drop: it reads an exported page, finds
// what the page asks of the platform it was made for, and says what each of those is here.
package migrate

import (
	"maps"
	"slices"
)

// A Source is a platform that pages are moved from. A second one is a second table, not a second
// way of reading a page.
type Source interface {
	Name() string  // as the command takes it, such as claude
	Title() string // as a person says it
	// Steps is how a page is moved from it, for a person or an agent to follow.
	Steps() string
	// Sites are the calls on the platform's page API in files, which are named relative to root.
	Sites(root string, files []string) ([]CallSite, error)
	// Left is what is left of the platform in the rewritten page: files are those a push sends from root.
	Left(f *Folder, s *State, root string, files []string) ([]Leftover, error)
	// Unasked are the parts of the page that had data of their own there and have no query of these names,
	// and those that read a file there, with a query or without.
	Unasked(f *Folder, s *State, names []string) ([]Unasked, error)
	// Plan is everything a scan of the export finds without asking the instance.
	Plan(f *Folder) (*State, error)
	// Files are the files of the drop that follow from the scan alone, by their path in it, once the
	// connectors have their sources, and what the person has to know of them.
	Files(f *Folder, s *State) (files map[string][]byte, notes []string, err error)
	// Documents are the exported documents, in the collections the scan recorded.
	Documents(f *Folder, s *State) ([]Documents, error)
	// People are the ids of people in the documents: in their ids, their paths and their fields. known
	// are ids that are a person's, whatever they look like.
	People(docs []Doc, known []string) []string
}

// An Unasked is a part of the page whose data is not a query here, or was a file there.
type Unasked struct {
	ID string
	// File is where in the drop the file it reads goes, Upload that file's id there, and SHA256 what is
	// in it, when it is saved. They are empty when it was a query.
	File, Upload, SHA256 string
	Query                string // the one that stands for the file here
}

var sources = map[string]Source{}

// Register adds a source under its name.
func Register(s Source) { sources[s.Name()] = s }

// Lookup is the source with the name.
func Lookup(name string) (Source, bool) {
	s, ok := sources[name]
	return s, ok
}

// Names are the sources' names, sorted.
func Names() []string { return slices.Sorted(maps.Keys(sources)) }
