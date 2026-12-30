package sites

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/dlclark/regexp2"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// vars are the values templates such as "{{ .Keywords }}" can use.
type vars struct {
	Keywords   string
	Query      map[string]string
	Config     map[string]string
	Categories []string
	Result     map[string]string
	Today      map[string]string
	True       string
	False      string
}

// netBlocks translates .NET's names for alphabets.
var netBlocks = strings.NewReplacer("{IsCyrillic}", "{Cyrillic}", "{IsCJKUnifiedIdeographs}", "{Han}", "{IsHebrew}", "{Hebrew}", "{IsArabic}", "{Arabic}",
	"{IsThai}", "{Thai}", "{IsHiragana}", "{Hiragana}", "{IsKatakana}", "{Katakana}", "{IsGreek}", "{Greek}", "{IsGreekandCoptic}", "{Greek}", "{IsHangulSyllables}", "{Hangul}")

// regex compiles .NET-style patterns, which definitions are written for. The
// time limit guards against patterns that backtrack forever.
func regex(p string) (*regexp2.Regexp, error) {
	p = netBlocks.Replace(p)
	r, err := regexp2.Compile(p, regexp2.None)
	if err != nil {
		return nil, fmt.Errorf("bad pattern %q: %w", p, err)
	}
	r.MatchTimeout = 2 * time.Second
	return r, nil
}

func reReplace(s, p, with string) (string, error) {
	r, err := regex(p)
	if err != nil {
		return "", err
	}
	return r.Replace(s, with, -1, -1)
}

var funcs = template.FuncMap{
	"re_replace": func(s, p, w string) (string, error) { return reReplace(s, p, w) },
	"join":       func(l []string, sep string) string { return strings.Join(l, sep) },
}

var (
	reAction = regexp.MustCompile(`\{\{.*?\}\}`)
	reQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	reEscape = regexp.MustCompile(`\\[^"\\]`)
	reHyphen = regexp.MustCompile(`\.(Config|Query|Result)\.(\w+(?:-\w+)+)`)
)

// portable adapts templates to Go: names may contain hyphens, and backslashes in
// quoted patterns are meant literally.
func portable(s string) string {
	return reAction.ReplaceAllStringFunc(s, func(a string) string {
		a = reQuoted.ReplaceAllStringFunc(a, func(q string) string {
			return reEscape.ReplaceAllStringFunc(q, func(e string) string { return `\` + e })
		})
		return reHyphen.ReplaceAllString(a, `(index .$1 "$2")`)
	})
}

// expand fills in a template. escape is applied to inserted values only.
func (v *vars) expand(s string, escape func(string) string) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	t, err := template.New("").Funcs(funcs).Option("missingkey=zero").Parse(portable(s))
	if err != nil {
		return "", fmt.Errorf("template %q: %w", s, err)
	}
	x := *v
	if escape != nil {
		x.Keywords = escape(v.Keywords)
		esc := func(m map[string]string) map[string]string {
			o := map[string]string{}
			for k, y := range m {
				o[k] = escape(y)
			}
			return o
		}
		x.Query, x.Result = esc(v.Query), esc(v.Result)
	}
	var b strings.Builder
	if err := t.Execute(&b, x); err != nil {
		return "", fmt.Errorf("template %q: %w", s, err)
	}
	return b.String(), nil
}

func (v *vars) filter(s string, fs []filter) (string, error) {
	for _, f := range fs {
		args := make([]string, len(f.Args))
		for i, a := range f.Args {
			x, err := v.expand(string(a), nil)
			if err != nil {
				return "", err
			}
			args[i] = x
		}
		arg := func(i int) string {
			if i < len(args) {
				return args[i]
			}
			return ""
		}
		var err error
		switch f.Name {
		case "querystring":
			u, perr := url.Parse(s)
			if perr != nil {
				return "", perr
			}
			s = u.Query().Get(arg(0))
		case "regexp":
			r, rerr := regex(arg(0))
			if rerr != nil {
				return "", rerr
			}
			m, merr := r.FindStringMatch(s)
			if merr != nil {
				return "", merr
			}
			switch {
			case m == nil:
				s = ""
			case m.GroupCount() > 1:
				s = m.GroupByNumber(1).String()
			default:
				s = m.String()
			}
		case "re_replace":
			s, err = reReplace(s, arg(0), arg(1))
		case "replace":
			s = strings.ReplaceAll(s, arg(0), arg(1))
		case "split":
			parts := strings.Split(s, arg(0))
			i, cerr := strconv.Atoi(arg(1))
			if cerr != nil {
				return "", fmt.Errorf("split needs a position, not %q", arg(1))
			}
			if i < 0 {
				i += len(parts)
			}
			if i >= 0 && i < len(parts) {
				s = parts[i]
			} else {
				s = ""
			}
		case "trim":
			if arg(0) != "" {
				s = strings.Trim(s, arg(0))
			} else {
				s = strings.TrimSpace(s)
			}
		case "prepend":
			s = arg(0) + s
		case "append":
			s += arg(0)
		case "tolower":
			s = strings.ToLower(s)
		case "toupper":
			s = strings.ToUpper(s)
		case "urldecode":
			if u, uerr := url.QueryUnescape(s); uerr == nil {
				s = u
			}
		case "urlencode":
			s = url.QueryEscape(s)
		case "htmldecode":
			s = html.UnescapeString(s)
		case "htmlencode":
			s = html.EscapeString(s)
		case "validfilename":
			s = path.Base(strings.Map(func(r rune) rune {
				if strings.ContainsRune(`<>:"/\|?*`, r) {
					return '_'
				}
				return r
			}, s))
		case "diacritics":
			if x, _, terr := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s); terr == nil {
				s = x
			}
		case "jsonjoinarray":
			var root any
			if err := json.Unmarshal([]byte(s), &root); err != nil {
				return "", err
			}
			l, _ := lookup(root, arg(0)).([]any)
			parts := []string{}
			for _, x := range l {
				parts = append(parts, str(x))
			}
			s = strings.Join(parts, arg(1))
		case "validate":
			ok := map[string]bool{}
			for _, w := range strings.FieldsFunc(strings.ToLower(arg(0)), sep) {
				ok[w] = true
			}
			var keep []string
			for _, w := range strings.FieldsFunc(strings.ToLower(s), sep) {
				if ok[w] {
					keep = append(keep, w)
				}
			}
			s = strings.Join(keep, ",")
		case "dateparse", "timeparse", "timeago", "reltime", "fuzzytime":
			// Dates are only shown to the user, so the site's own wording is kept.
		case "andmatch", "hexdump", "strdump":
		default:
			return "", fmt.Errorf("the filter %q is not supported", f.Name)
		}
		if err != nil {
			return "", err
		}
	}
	return s, nil
}

func sep(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' }

// row is one search result: an HTML element or a JSON object.
type row interface {
	value(sel selector, css string) (string, bool)
	matches(css, val string) bool
}

type htmlRow struct{ s *goquery.Selection }

func (r htmlRow) find(css string) *goquery.Selection {
	if css == "" || css == ":root" {
		return r.s
	}
	if r.s.Is(css) {
		return r.s.First()
	}
	return r.s.Find(css).First()
}

func (r htmlRow) value(sel selector, css string) (string, bool) {
	x := r.find(css)
	if x.Length() == 0 {
		return "", false
	}
	if sel.Attribute != "" {
		return x.Attr(string(sel.Attribute))
	}
	if sel.Remove != "" {
		x = x.Clone()
		x.Find(string(sel.Remove)).Remove()
	}
	return strings.Join(strings.Fields(x.Text()), " "), true
}

func (r htmlRow) matches(css, _ string) bool { return css == "*" || r.find(css).Length() > 0 }

type jsonRow struct{ v, parent any }

func (r jsonRow) value(_ selector, p string) (string, bool) {
	from := r.v
	if strings.HasPrefix(p, "..") {
		from, p = r.parent, p[2:]
	}
	x := lookup(from, p)
	if x == nil {
		return "", false
	}
	return str(x), true
}

func (r jsonRow) matches(want, val string) bool { return want == "*" || strings.EqualFold(want, val) }

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return map[bool]string{true: "True", false: "False"}[x]
	case []any:
		parts := []string{}
		for _, y := range x {
			parts = append(parts, str(y))
		}
		return strings.Join(parts, ",")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// lookup follows a path such as "$.data.items[0].name".
func lookup(v any, p string) any {
	p = strings.TrimPrefix(strings.TrimPrefix(p, "$"), ".")
	if i := strings.IndexByte(p, ':'); i >= 0 {
		p = p[:i] // conditions such as ":has(...)" are applied to rows
	}
	for _, k := range strings.FieldsFunc(p, func(r rune) bool { return r == '.' || r == '[' || r == ']' }) {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

// field extracts one value from a row.
func (v *vars) field(r row, sel selector) (string, error) {
	var s string
	ok := true
	if sel.Text != nil {
		x, err := v.expand(string(*sel.Text), nil)
		if err != nil {
			return "", err
		}
		s = x
	} else {
		css, err := v.expand(string(sel.Selector), nil)
		if err != nil {
			return "", err
		}
		if s, ok = r.value(sel, css); !ok && len(sel.Case) == 0 {
			if sel.Default != nil {
				return v.expand(string(*sel.Default), nil)
			}
			if sel.Optional {
				return "", nil
			}
			return "", fmt.Errorf("nothing matches %q", css)
		}
		s = strings.TrimSpace(s)
		for _, c := range sel.Case {
			if r.matches(c.Key, s) {
				if s, err = v.expand(string(c.Val), nil); err != nil {
					return "", err
				}
				break
			}
		}
	}
	s, err := v.filter(s, sel.Filters)
	if s == "" && err == nil && sel.Default != nil {
		return v.expand(string(*sel.Default), nil)
	}
	return s, err
}
