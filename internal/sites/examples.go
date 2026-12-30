package sites

import (
	"embed"
	"io/fs"
)

//go:embed builtin/*.yml
var builtin embed.FS

type Example struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	YAML        string `json:"yaml"`
}

// Examples are definitions that ship with qelzar and can be added with one click.
func Examples() []Example {
	out := []Example{}
	files, _ := fs.Glob(builtin, "builtin/*.yml")
	for _, f := range files {
		b, err := builtin.ReadFile(f)
		if err != nil {
			continue
		}
		if d, err := Parse(b); err == nil {
			out = append(out, Example{string(d.ID), string(d.Name), string(d.Description), string(b)})
		}
	}
	return out
}
