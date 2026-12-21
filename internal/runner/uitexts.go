package runner

import "github.com/pelletier/go-toml/v2"

// UITexts lists the English texts runner hands to the GUI for t(): the
// common verbs' notes and every source's note (all of runners.toml's
// sources, whichever architecture this machine is). The i18n tests require
// a translation for each of them in zh.js.
func UITexts() []string {
	var out []string
	for _, d := range Common {
		out = append(out, d.En)
	}
	var doc struct {
		Source []Source `toml:"source"`
	}
	if err := toml.Unmarshal(catalogTOML, &doc); err != nil {
		return out
	}
	for _, s := range doc.Source {
		if s.Note != "" {
			out = append(out, s.Note)
		}
	}
	return out
}
