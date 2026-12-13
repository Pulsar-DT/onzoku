package server

import (
	"encoding/xml"
	"io"
	"strconv"
	"strings"
)

const (
	ttmlNS = "http://www.w3.org/ns/ttml"
	ttmNS  = "http://www.w3.org/ns/ttml#metadata"
)

type ttmlLineRef struct {
	Agent string
	Bg    bool
}

type ttmlDoc struct {
	AgentOrder []string
	ByStart    map[int]ttmlLineRef
}

type openP struct {
	agent string
	bgSet bool
}

func parseTtml(raw string) *ttmlDoc {
	doc := &ttmlDoc{ByStart: make(map[int]ttmlLineRef)}
	dec := xml.NewDecoder(strings.NewReader(raw))

	var (
		containerAgents []string
		curP            *openP
		spanStack       []bool
		xbgPending      int
	)
	inXbg := func() bool {
		for _, g := range spanStack {
			if g {
				return true
			}
		}
		return false
	}
	setRef := func(begin int, ref ttmlLineRef) {
		if ref.Agent == "" {
			return
		}
		if _, taken := doc.ByStart[begin]; !taken {
			doc.ByStart[begin] = ref
		}
	}

	for {
		tok, err := dec.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Local == "agent" && t.Name.Space == ttmNS:
				if id := ttmlAttr(t.Attr, "id"); id != "" {
					doc.AgentOrder = append(doc.AgentOrder, id)
				}
			case t.Name.Local == "body" && t.Name.Space == ttmlNS:
				containerAgents = append(containerAgents, ttmlAttr(t.Attr, "agent"))
			case t.Name.Local == "div" && t.Name.Space == ttmlNS:
				containerAgents = append(containerAgents, ttmlAttr(t.Attr, "agent"))
			case t.Name.Local == "p" && t.Name.Space == ttmlNS:
				if begin, ok := ttmlTimeMs(ttmlAttr(t.Attr, "begin")); ok {
					agent := ttmlAttr(t.Attr, "agent")
					if agent == "" {
						agent = nearestContainerAgent(containerAgents)
					}
					setRef(begin, ttmlLineRef{Agent: agent})
					curP = &openP{agent: agent}
				}
			case t.Name.Local == "span" && t.Name.Space == ttmlNS:
				if ttmlAttr(t.Attr, "role") == "x-bg" {
					spanStack = append(spanStack, true)
					xbgPending = 0
					if b, ok := ttmlTimeMs(ttmlAttr(t.Attr, "begin")); ok {
						xbgPending = b
					}
					break
				}
				spanStack = append(spanStack, false)
				if inXbg() && curP != nil && !curP.bgSet {
					if b, ok := ttmlTimeMs(ttmlAttr(t.Attr, "begin")); ok {
						setRef(b, ttmlLineRef{Agent: curP.agent, Bg: true})
						curP.bgSet = true
					} else if xbgPending > 0 {
						setRef(xbgPending, ttmlLineRef{Agent: curP.agent, Bg: true})
						curP.bgSet = true
					}
				}
			}
		case xml.EndElement:
			switch {
			case t.Name.Local == "p" && t.Name.Space == ttmlNS:
				curP = nil
			case t.Name.Local == "body" && t.Name.Space == ttmlNS,
				t.Name.Local == "div" && t.Name.Space == ttmlNS:
				if len(containerAgents) > 0 {
					containerAgents = containerAgents[:len(containerAgents)-1]
				}
			case t.Name.Local == "span" && t.Name.Space == ttmlNS && len(spanStack) > 0:
				wasGroup := spanStack[len(spanStack)-1]
				spanStack = spanStack[:len(spanStack)-1]
				if wasGroup {
					if !inXbg() && xbgPending > 0 && curP != nil && !curP.bgSet {
						setRef(xbgPending, ttmlLineRef{Agent: curP.agent, Bg: true})
						curP.bgSet = true
					}
					xbgPending = 0
				}
			}
		}
	}
	return doc
}

func nearestContainerAgent(agents []string) string {
	for i := len(agents) - 1; i >= 0; i-- {
		if agents[i] != "" {
			return agents[i]
		}
	}
	return ""
}

func ttmlAttr(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func ttmlTimeMs(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return 0, false
	}
	ms := 0
	for i, part := range parts {
		v, ok := ttmlClockPartMs(part)
		if !ok {
			return 0, false
		}
		switch len(parts) - 1 - i {
		case 0:
			ms += v
		case 1:
			ms += v * 60
		default:
			ms += v * 3600
		}
	}
	return ms, true
}

func ttmlClockPartMs(part string) (int, bool) {
	whole, frac := part, "0"
	if j := strings.IndexByte(part, '.'); j >= 0 {
		whole, frac = part[:j], part[j+1:]
	}
	if len(frac) > 3 {
		return 0, false
	}
	frac = (frac + "000")[:3]
	w, err := strconv.Atoi(whole)
	if err != nil || w < 0 {
		return 0, false
	}
	f, err := strconv.Atoi(frac)
	if err != nil {
		return 0, false
	}
	return w*1000 + f, true
}
