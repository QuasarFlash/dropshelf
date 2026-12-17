package migrate

import (
	"fmt"
	"slices"
	"strings"
)

// An InstanceSource is a server the instance connects, as the one who scans sees it.
type InstanceSource struct {
	Name    string
	Tools   []string // the tools a drop may call
	Blocked []string // the tools it has and a drop may not call
	Unread  bool     // its tools could not be read, so nothing is known of them
	SQL     bool     // it is a database, which has no tools: only a person can say it is the one
}

// has says whether every one of tools is in the lists.
func has(tools []string, lists ...[]string) bool {
	all := slices.Concat(lists...)
	return !slices.ContainsFunc(tools, func(t string) bool { return !slices.Contains(all, t) })
}

// List says which sources the instance has.
func (s *State) List(sources []InstanceSource) {
	s.listed = map[string]InstanceSource{}
	for _, x := range sources {
		s.listed[x.Name] = x
	}
}

// ToolDecision is the id of the decision to leave out what one tool of a server was for. The scan does
// not ask it: it is there for the owner to make when the page is rewritten without that tool.
func (s *State) ToolDecision(server, tool string) string {
	var all State
	for _, c := range s.Connectors {
		for _, t := range c.Tools {
			if id := all.decide(DecideTool, c.Server+" "+t, c.Server+": "+t, "The page called "+t+" on "+c.Server+". Is what it was for left out?"); c.Server == server && t == tool {
				return id
			}
		}
	}
	return ""
}

// Removed says whether the owner left out what a tool was for.
func (s *State) Removed(server, tool string) bool {
	return slices.ContainsFunc(s.Decisions, func(d Decision) bool {
		return (d.Kind == DecideConnectorWrite || d.Kind == DecideTool) && d.About == server+": "+tool && d.Answer == AnswerRemove
	})
}

// Offered says whether the connector's source is held to the tools the page calls. One the owner named
// that does not have them stands for them in its own way.
func (s *State) Offered(c Connector) bool {
	d := s.connectorDecision(c.Server)
	return !c.SQL && (d == nil || slices.Contains(d.Answers, c.Source))
}

// Match finds the source that answers for each server the page calls: the one that has every tool the
// page calls on it. Where that is not one source it is a decision, unless one could not be read: then
// nothing is known.
func (s *State) Match(sources []InstanceSource) {
	s.List(sources)
	for i := range s.Connectors {
		c := &s.Connectors[i]
		var near []string
		unread := false
		for _, x := range sources {
			switch {
			case x.SQL:
			case x.Unread:
				unread = true
			case has(c.Tools, x.Tools):
				c.Candidates = append(c.Candidates, x.Name)
			default:
				// Only an admin is shown the tools a drop may not call, so a source with some of the
				// tools may well have the others.
				missing := slices.DeleteFunc(slices.Clone(c.Tools), func(t string) bool { return slices.Contains(x.Tools, t) })
				if len(missing) < len(c.Tools) || has(missing, x.Blocked) {
					near = append(near, fmt.Sprintf("allow %s on %s", strings.Join(missing, ", "), x.Name))
				}
			}
		}
		tools := "(" + strings.Join(c.Tools, ", ") + ")"
		switch {
		case len(c.Candidates) == 1 && len(c.Tools) > 0:
			c.State, c.Source = ConnectorMatched, c.Candidates[0]
		case len(c.Candidates) > 0:
			c.State = ConnectorSeveral
			q := fmt.Sprintf("These sources here all have the tools the page calls on %s %s: %s. Which one is it?", c.Server, tools, strings.Join(c.Candidates, ", "))
			if len(c.Tools) == 0 {
				q = fmt.Sprintf("The page names no tool of %s. The sources here are: %s. Which one is it?", c.Server, strings.Join(c.Candidates, ", "))
			}
			s.askConnector(c, q)
		case unread:
			c.State = ConnectorUnknown
		default:
			c.State = ConnectorNone
			what := "add that server on the Connectors page, or allow a drop to call these tools when it is there already"
			if len(near) > 0 {
				what = strings.Join(near, ", or ") + " if that is the server, or else add it on the Connectors page"
			}
			s.askConnector(c, fmt.Sprintf("No source here answers a drop for the tools the page calls on %s %s. An admin has to %s, and then you scan again. Or leave the feature out (remove).", c.Server, tools, what))
		}
	}
	s.sortDecisions()
}

func (s *State) askConnector(c *Connector, question string) {
	id := s.decide(DecideConnector, c.Server, c.Server, question)
	d := s.decision(id)
	d.Answers = append(slices.Clone(c.Candidates), d.Answers...)
}

func (s *State) sortDecisions() {
	slices.SortFunc(s.Decisions, func(a, b Decision) int { return strings.Compare(a.ID, b.ID) })
}

func (s *State) decision(id string) *Decision {
	if i := slices.IndexFunc(s.Decisions, func(d Decision) bool { return d.ID == id }); i >= 0 {
		return &s.Decisions[i]
	}
	return nil
}

// Open are the ids of the decisions with no answer.
func (s *State) Open() []string {
	ids := []string{}
	for _, d := range s.Decisions {
		if d.Answer == "" {
			ids = append(ids, d.ID)
		}
	}
	return ids
}

// Answer records the owner's answer to a decision. A decision about a connector also takes the name of
// any of the others, which are the instance's sources.
func (s *State) Answer(id, answer string, others ...string) error {
	d := s.decision(id)
	for _, c := range s.Connectors {
		for _, t := range c.Tools {
			if d == nil && s.ToolDecision(c.Server, t) == id {
				s.Decisions = append(s.Decisions, Decision{ID: id, Kind: DecideTool, About: c.Server + ": " + t, Question: "The page called " + t + " on " + c.Server + ". Is what it was for left out?", Answers: slices.Clone(fixedAnswers[DecideTool])})
				d = &s.Decisions[len(s.Decisions)-1]
			}
		}
	}
	if d == nil {
		var ids []string
		for _, d := range s.Decisions {
			ids = append(ids, d.ID)
		}
		if len(ids) == 0 {
			return fmt.Errorf("there is no decision %q: the scan found nothing to decide", id)
		}
		return fmt.Errorf("there is no decision %q: they are %s", id, strings.Join(ids, ", "))
	}
	known := slices.Contains(d.Answers, answer) || d.Kind == DecideConnector && slices.Contains(others, answer)
	if !known {
		return fmt.Errorf("%q is no answer to %s: it takes %s", answer, id, strings.Join(d.Answers, ", "))
	}
	d.Answer = answer
	s.settleConnector(*d)
	return nil
}

// settleConnector gives a connector what its decision's answer says.
func (s *State) settleConnector(d Decision) {
	if d.Kind != DecideConnector || d.Answer == "" {
		return
	}
	for i := range s.Connectors {
		c := &s.Connectors[i]
		switch {
		case c.Server != d.About:
		case slices.Contains(fixedAnswers[DecideConnector], d.Answer):
			c.State, c.Source, c.SQL = ConnectorRemoved, "", false
		default:
			c.State, c.Source, c.SQL = ConnectorMatched, d.Answer, s.listed[d.Answer].SQL
		}
	}
}

// Keep takes over from the scan before what was moved and what the owner answered. An answer holds
// while the same is asked in the same words. Which source answers for a connector was found with the
// instance, so it holds while the page calls the same tools on it and the instance, when it could be
// asked, does not say otherwise. again says of each answer that does not hold, and that is still
// about the page, why.
func (s *State) Keep(old *State) (again []string) {
	s.Drop, s.Instance, s.DropMade, s.IDs, s.Imported, s.Left, s.Refused, s.Written = old.Drop, old.Instance, old.DropMade, old.IDs, old.Imported, old.Left, old.Refused, old.Written
	for _, o := range old.Connectors {
		i := slices.IndexFunc(s.Connectors, func(c Connector) bool { return c.Server == o.Server })
		if i < 0 {
			continue // the page does not call it any more
		}
		c := &s.Connectors[i]
		same := slices.Equal(o.Tools, c.Tools)
		j := slices.IndexFunc(old.Decisions, func(d Decision) bool {
			return d.Kind == DecideConnector && d.About == o.Server && d.Answer != ""
		})
		// ask has the owner say which source it is, whatever was found.
		ask := func(question string) {
			if c.Source != "" {
				c.Candidates = []string{c.Source}
			}
			c.Source, c.Asked = "", true
			if c.State == ConnectorMatched {
				c.State = ConnectorUnknown
			}
			if s.connectorDecision(c.Server) == nil {
				s.askConnector(c, question)
			}
		}
		if j < 0 {
			if d := old.connectorDecision(o.Server); o.Asked && d != nil {
				ask(d.Question)
				continue
			}
			if x, there := s.listed[o.Source]; same && c.State == ConnectorUnknown && o.State == ConnectorMatched && (s.listed == nil || there && x.Unread) {
				*c = o
			}
			continue
		}
		d := old.Decisions[j]
		lost := ""
		if !same {
			lost = "the page calls other tools on it now"
		} else if !slices.Contains(fixedAnswers[DecideConnector], d.Answer) && s.listed != nil {
			switch x, there := s.listed[d.Answer]; {
			case !there:
				lost = "that source is gone"
			case !x.Unread && !has(c.Tools, x.Tools) && slices.Contains(d.Answers, d.Answer):
				lost = "that source does not have the tools any more"
			}
		}
		if lost != "" {
			again = append(again, fmt.Sprintf("[%s] %s: %s, so %s needs its answer again", d.ID, d.Answer, lost, d.About))
			ask(fmt.Sprintf("The answer for %s was %s, and %s. Which source answers for it now? Or leave the feature out (remove).", d.About, d.Answer, lost))
			continue
		}
		at := s.connectorDecision(c.Server)
		if at == nil {
			s.askConnector(c, d.Question)
			at = s.connectorDecision(c.Server)
			at.Answers = d.Answers
		} else if slices.Contains(d.Answers, d.Answer) && !slices.Contains(at.Answers, d.Answer) {
			// It was offered for its tools, so it stays held to them.
			at.Answers = append([]string{d.Answer}, at.Answers...)
		}
		at.Answer = d.Answer
		s.settleConnector(*at)
		if s.listed == nil {
			c.SQL = o.SQL && c.Source == o.Source
		}
	}
	for _, d := range old.Decisions {
		if d.Kind == DecideConnector || d.Answer == "" {
			continue
		}
		if d.Kind == DecideTool {
			if slices.ContainsFunc(s.Connectors, func(c Connector) bool {
				return slices.ContainsFunc(c.Tools, func(t string) bool { return d.About == c.Server+": "+t && s.ToolDecision(c.Server, t) == d.ID })
			}) {
				s.Decisions = append(s.Decisions, d)
			}
			continue
		}
		about := func(x Decision) bool { return x.Kind == d.Kind && x.About == d.About }
		if i := slices.IndexFunc(s.Decisions, func(x Decision) bool {
			return about(x) && sameRule(x.Question, d.Question) && slices.Contains(x.Answers, d.Answer)
		}); i >= 0 {
			s.Decisions[i].Answer = d.Answer
		} else if x := s.decision(d.ID); x != nil && about(*x) {
			again = append(again, fmt.Sprintf("[%s] %s: what is asked has changed, so answer it again", d.ID, d.Answer))
		}
	}
	s.sortDecisions()
	return again
}

func (s *State) connectorDecision(server string) *Decision {
	if i := slices.IndexFunc(s.Decisions, func(d Decision) bool { return d.Kind == DecideConnector && d.About == server }); i >= 0 {
		return &s.Decisions[i]
	}
	return nil
}
