package config

import (
	"fmt"
	"reflect"

	"github.com/pelletier/go-toml/v2"
)

// Difference is one key two cellar.toml files disagree on. Path is where it
// is: a table's names and the key, or "apps", an app's id and its key (no
// key for an app only one of the files has). The values are TOML literals,
// "" for a file without the key; for a whole app, its program.
type Difference struct {
	Path []string `json:"path"`
	Now  string   `json:"now"`
	Then string   `json:"then"`
}

// Diff lists, key by key, what going from the file now to the file then
// changes. Comments and layout do not count, nor does a switch written off
// or a list written empty where the other file leaves it out: the settings
// dialog writes those, and they mean the same.
func Diff(now, then []byte) ([]Difference, error) {
	n, err := parse(now, "cellar.toml")
	if err != nil {
		return nil, err
	}
	t, err := parse(then, "cellar.toml")
	if err != nil {
		return nil, err
	}
	out := []Difference{}
	na, ta := appsByID(n["apps"]), appsByID(t["apps"])
	delete(n, "apps")
	delete(t, "apps")
	if err := diffTables(nil, n, t, &out); err != nil {
		return nil, err
	}
	for _, id := range keysOf(na, ta) {
		nm, nok := na[id].(map[string]any)
		tm, tok := ta[id].(map[string]any)
		if nok && tok {
			if err := diffTables([]string{"apps", id}, nm, tm, &out); err != nil {
				return nil, err
			}
			continue
		}
		d := Difference{Path: []string{"apps", id}}
		if nok {
			d.Now = fmt.Sprint(nm["exe"])
		} else {
			d.Then = fmt.Sprint(tm["exe"])
		}
		out = append(out, d)
	}
	return out, nil
}

func diffTables(path []string, now, then map[string]any, out *[]Difference) error {
	for _, k := range keysOf(now, then) {
		nv, tv := now[k], then[k]
		at := append(append([]string{}, path...), k)
		if isTable(nv) || isTable(tv) {
			if err := diffTables(at, table(nv), table(tv), out); err != nil {
				return err
			}
			continue
		}
		if reflect.DeepEqual(nv, tv) || nv == nil && isOff(tv) || tv == nil && isOff(nv) {
			continue
		}
		nl, err := literalOf(nv)
		if err != nil {
			return err
		}
		tl, err := literalOf(tv)
		if err != nil {
			return err
		}
		*out = append(*out, Difference{Path: at, Now: nl, Then: tl})
	}
	return nil
}

// isOff: false or an empty list.
func isOff(v any) bool {
	if l, ok := v.([]any); ok {
		return len(l) == 0
	}
	return v == false
}

// DependenciesOf is ReadDependencies for a text.
func DependenciesOf(text []byte) ([]string, error) {
	var c Config
	if err := toml.Unmarshal(text, &c); err != nil {
		return nil, err
	}
	return append([]string{}, c.Dependencies...), nil
}
