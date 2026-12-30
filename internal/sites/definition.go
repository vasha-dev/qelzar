// Package sites searches torrent sites described by YAML definition files in
// the Cardigann format, which Prowlarr and Jackett also use.
package sites

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// text accepts any YAML scalar as a string ("5", 5 and true alike).
type text string

func (t *text) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: expected a single value", n.Line)
	}
	if n.Tag != "!!null" {
		*t = text(n.Value)
	}
	return nil
}

// pairs is a YAML mapping that remembers its order.
type pair[T any] struct {
	Key string
	Val T
}
type pairs[T any] []pair[T]

func (p *pairs[T]) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: expected a mapping", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		var v T
		if err := n.Content[i+1].Decode(&v); err != nil {
			return err
		}
		*p = append(*p, pair[T]{n.Content[i].Value, v})
	}
	return nil
}

// list accepts one value or a sequence of values.
type list []text

func (l *list) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		return n.Decode((*[]text)(l))
	}
	var t text
	if err := n.Decode(&t); err != nil {
		return err
	}
	*l = list{t}
	return nil
}

type filter struct {
	Name text `yaml:"name"`
	Args list `yaml:"args"`
}

type selector struct {
	Selector  text        `yaml:"selector"`
	Attribute text        `yaml:"attribute"`
	Text      *text       `yaml:"text"`
	Remove    text        `yaml:"remove"`
	Optional  bool        `yaml:"optional"`
	Default   *text       `yaml:"default"`
	Case      pairs[text] `yaml:"case"`
	Filters   []filter    `yaml:"filters"`
}

type Setting struct {
	Name    text        `yaml:"name"`
	Type    text        `yaml:"type"`
	Label   text        `yaml:"label"`
	Default text        `yaml:"default"`
	Options pairs[text] `yaml:"options"`
}

type errorBlock struct {
	Selector text     `yaml:"selector"`
	Message  selector `yaml:"message"`
}

type searchPath struct {
	Path          text        `yaml:"path"`
	Method        text        `yaml:"method"`
	Inputs        pairs[text] `yaml:"inputs"`
	InheritInputs *bool       `yaml:"inheritinputs"`
	Categories    []text      `yaml:"categories"`
	Response      struct {
		Type             text `yaml:"type"`
		NoResultsMessage text `yaml:"noResultsMessage"`
	} `yaml:"response"`
}

type Definition struct {
	ID           text      `yaml:"id"`
	Name         text      `yaml:"name"`
	Description  text      `yaml:"description"`
	Type         text      `yaml:"type"`
	Links        []text    `yaml:"links"`
	RequestDelay float64   `yaml:"requestDelay"`
	Settings     []Setting `yaml:"settings"`
	Caps         struct {
		Categories       pairs[text] `yaml:"categories"`
		CategoryMappings []struct {
			ID  text `yaml:"id"`
			Cat text `yaml:"cat"`
		} `yaml:"categorymappings"`
	} `yaml:"caps"`
	Login *struct {
		Path    text            `yaml:"path"`
		Submit  text            `yaml:"submitpath"`
		Method  text            `yaml:"method"`
		Form    text            `yaml:"form"`
		Inputs  pairs[text]     `yaml:"inputs"`
		Headers pairs[list]     `yaml:"headers"`
		Error   []errorBlock    `yaml:"error"`
		Captcha *yaml.Node      `yaml:"captcha"`
		Hidden  pairs[selector] `yaml:"selectorinputs"`
		Test    struct {
			Path     text `yaml:"path"`
			Selector text `yaml:"selector"`
		} `yaml:"test"`
	} `yaml:"login"`
	Download struct {
		Method    text       `yaml:"method"`
		Selectors []selector `yaml:"selectors"`
		Selector  text       `yaml:"selector"`
		Attribute text       `yaml:"attribute"`
		Filters   []filter   `yaml:"filters"`
		InfoHash  *struct {
			Hash  selector `yaml:"hash"`
			Title selector `yaml:"title"`
		} `yaml:"infohash"`
	} `yaml:"download"`
	Search struct {
		Path            text         `yaml:"path"`
		Paths           []searchPath `yaml:"paths"`
		Inputs          pairs[text]  `yaml:"inputs"`
		Headers         pairs[list]  `yaml:"headers"`
		KeywordsFilters []filter     `yaml:"keywordsfilters"`
		Error           []errorBlock `yaml:"error"`
		Rows            struct {
			selector `yaml:",inline"`
			After    int  `yaml:"after"`
			Multiple bool `yaml:"multiple"`
			Count    *struct {
				Selector text `yaml:"selector"`
			} `yaml:"count"`
		} `yaml:"rows"`
		Fields pairs[selector] `yaml:"fields"`
	} `yaml:"search"`
}

// Parse reads a definition and checks that it can work.
func Parse(src []byte) (*Definition, error) {
	var d Definition
	if err := yaml.Unmarshal(src, &d); err != nil {
		return nil, fmt.Errorf("this is not a valid site definition: %w", err)
	}
	var missing []string
	for what, ok := range map[string]bool{"id": d.ID != "", "name": d.Name != "", "links": len(d.Links) > 0,
		"search.paths": len(d.Search.Paths) > 0 || d.Search.Path != "", "search.rows.selector": d.Search.Rows.Selector != "", "search.fields": len(d.Search.Fields) > 0} {
		if !ok {
			missing = append(missing, what)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("this site definition lacks: %s", strings.Join(missing, ", "))
	}
	for _, l := range d.Links {
		if u, err := url.Parse(string(l)); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("%q is not a web address", l)
		}
	}
	if len(d.Search.Paths) == 0 {
		d.Search.Paths = []searchPath{{Path: d.Search.Path}}
	}
	have := map[string]bool{}
	for _, f := range d.Search.Fields {
		have[strings.SplitN(f.Key, "|", 2)[0]] = true
	}
	if !have["title"] || !(have["download"] || have["magnet"] || have["infohash"]) {
		return nil, errors.New("the definition must provide a title and one of download, magnet or infohash")
	}
	for _, p := range d.Search.Paths {
		if t := p.Response.Type; t != "" && t != "json" && t != "html" && t != "xml" {
			return nil, fmt.Errorf("definitions with %s responses are not supported", t)
		}
	}
	return &d, nil
}

// kind maps one of the site's categories to "movie", "series", "other", or ""
// when the category is unknown or covers more than one of these.
func (d *Definition) kind(id string) string {
	found := map[string]bool{}
	for _, c := range d.Caps.CategoryMappings {
		if string(c.ID) == id {
			found[kindOf(string(c.Cat))] = true
		}
	}
	for _, c := range d.Caps.Categories {
		if c.Key == id {
			found[kindOf(string(c.Val))] = true
		}
	}
	if len(found) != 1 {
		return ""
	}
	for k := range found {
		return k
	}
	return ""
}

func kindOf(cat string) string {
	switch c := strings.ToLower(cat); {
	case cat == "":
		return ""
	case strings.HasPrefix(c, "movies"):
		return "movie"
	case strings.HasPrefix(c, "tv"):
		return "series"
	case strings.HasPrefix(c, "other"):
		return ""
	}
	return "other"
}

func (d *Definition) categories(kind string) []string {
	out, seen := []string{}, map[string]bool{}
	add := func(id, cat string) {
		if kindOf(cat) == kind && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, c := range d.Caps.CategoryMappings {
		add(string(c.ID), string(c.Cat))
	}
	for _, c := range d.Caps.Categories {
		add(c.Key, string(c.Val))
	}
	return out
}
