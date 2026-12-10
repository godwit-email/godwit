package caldav

import (
	"errors"
	"strings"
)

// iCalendar (RFC 5545) as Godwit reads it: content lines unfolded and split
// into a name, parameters and a value, nested in components. Values stay as
// the server wrote them; Text unescapes a TEXT value.

// maxLine bounds one unfolded content line, maxComponents a document's
// components: a hostile or broken server cannot make the parser hold more.
const (
	maxLine       = 1 << 20
	maxComponents = 20000
)

// ErrICalendar is a document that is not iCalendar at all.
var ErrICalendar = errors.New("caldav: not an iCalendar document")

// Prop is one content line.
type Prop struct {
	Name   string              // upper case
	Params map[string][]string // by upper-case name, values unquoted
	Value  string              // as written (escaped for TEXT)
}

// Param is the first value of parameter name, "" when absent.
func (p Prop) Param(name string) string {
	if v := p.Params[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// Text is the value unescaped as TEXT (RFC 5545 3.3.11).
func (p Prop) Text() string { return unescapeText(p.Value) }

// Component is a BEGIN … END block.
type Component struct {
	Name     string // upper case: VCALENDAR, VEVENT, VTIMEZONE, STANDARD, …
	Props    []Prop
	Children []*Component
}

// Get is the first property called name, nil when there is none.
func (c *Component) Get(name string) *Prop {
	for i := range c.Props {
		if c.Props[i].Name == name {
			return &c.Props[i]
		}
	}
	return nil
}

// All is every property called name.
func (c *Component) All(name string) []Prop {
	var out []Prop
	for _, p := range c.Props {
		if p.Name == name {
			out = append(out, p)
		}
	}
	return out
}

// Text is the unescaped value of the first property called name.
func (c *Component) Text(name string) string {
	if p := c.Get(name); p != nil {
		return p.Text()
	}
	return ""
}

// Parse reads an iCalendar document: its top-level components, normally one
// VCALENDAR. Lines are unfolded (CRLF or LF followed by a space or tab); a
// line too long, a component left open or an END without its BEGIN is an
// error, other malformed lines are skipped.
func Parse(doc string) ([]*Component, error) {
	var (
		top   []*Component
		stack []*Component
		count int
	)
	var cur strings.Builder
	flush := func() error {
		line := cur.String()
		cur.Reset()
		if strings.TrimSpace(line) == "" {
			return nil
		}
		p, ok := parseLine(line)
		if !ok {
			return nil
		}
		switch p.Name {
		case "BEGIN":
			count++
			if count > maxComponents {
				return errors.New("caldav: too many components")
			}
			c := &Component{Name: strings.ToUpper(strings.TrimSpace(p.Value))}
			if n := len(stack); n > 0 {
				stack[n-1].Children = append(stack[n-1].Children, c)
			} else {
				top = append(top, c)
			}
			stack = append(stack, c)
		case "END":
			name := strings.ToUpper(strings.TrimSpace(p.Value))
			n := len(stack)
			if n == 0 || stack[n-1].Name != name {
				return ErrICalendar
			}
			stack = stack[:n-1]
		default:
			if n := len(stack); n > 0 {
				stack[n-1].Props = append(stack[n-1].Props, p)
			}
		}
		return nil
	}
	for len(doc) > 0 {
		line := doc
		if i := strings.IndexByte(doc, '\n'); i >= 0 {
			line, doc = doc[:i], doc[i+1:]
		} else {
			doc = ""
		}
		line = strings.TrimSuffix(line, "\r")
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			if cur.Len()+len(line) > maxLine {
				return nil, errors.New("caldav: line too long")
			}
			cur.WriteString(line[1:])
			continue
		}
		if err := flush(); err != nil {
			return nil, err
		}
		if len(line) > maxLine {
			return nil, errors.New("caldav: line too long")
		}
		cur.WriteString(line)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(stack) > 0 || len(top) == 0 {
		return nil, ErrICalendar
	}
	return top, nil
}

// parseLine splits name *(";" param) ":" value. Parameter values may be
// quoted (holding ";", ":" and ","), and carry RFC 6868's ^-escapes.
func parseLine(line string) (Prop, bool) {
	i := strings.IndexAny(line, ";:")
	if i <= 0 {
		return Prop{}, false
	}
	p := Prop{Name: strings.ToUpper(line[:i])}
	rest := line[i:]
	for len(rest) > 0 && rest[0] == ';' {
		rest = rest[1:]
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 {
			return Prop{}, false
		}
		name := strings.ToUpper(rest[:eq])
		rest = rest[eq+1:]
		var vals []string
		for {
			var v string
			if len(rest) > 0 && rest[0] == '"' {
				end := strings.IndexByte(rest[1:], '"')
				if end < 0 {
					return Prop{}, false
				}
				v, rest = rest[1:1+end], rest[2+end:]
			} else {
				end := strings.IndexAny(rest, ",;:")
				if end < 0 {
					return Prop{}, false
				}
				v, rest = rest[:end], rest[end:]
			}
			vals = append(vals, unescapeParam(v))
			if len(rest) > 0 && rest[0] == ',' {
				rest = rest[1:]
				continue
			}
			break
		}
		if p.Params == nil {
			p.Params = map[string][]string{}
		}
		p.Params[name] = append(p.Params[name], vals...)
	}
	if len(rest) == 0 || rest[0] != ':' {
		return Prop{}, false
	}
	p.Value = rest[1:]
	return p, true
}

func unescapeParam(v string) string {
	if !strings.Contains(v, "^") {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '^' && i+1 < len(v) {
			switch v[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case '\'':
				b.WriteByte('"')
				i++
				continue
			case '^':
				b.WriteByte('^')
				i++
				continue
			}
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

func unescapeText(v string) string {
	if !strings.Contains(v, "\\") {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) {
			switch v[i+1] {
			case 'n', 'N':
				b.WriteByte('\n')
			default: // \\ \; \, and anything else: the character itself
				b.WriteByte(v[i+1])
			}
			i++
			continue
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

// splitList splits a TEXT list value on unescaped commas (CATEGORIES, EXDATE values are plain).
func splitValues(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
