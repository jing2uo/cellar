package winapp

import (
	"slices"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	for in, want := range map[string][]string{
		``:                              nil,
		`  -a   b `:                     {"-a", "b"},
		`-path "C:\Program Files\x" -q`: {"-path", `C:\Program Files\x`, "-q"},
		`a\\b "c\\" d`:                  {`a\\b`, `c\`, "d"},
		`\"x\" "say ""hi"""`:            {`"x"`, `say "hi"`},
		`--opt="a b" ""`:                {"--opt=a b", ""},
		`C:\dir\ trailing\\\"q`:         {`C:\dir\`, `trailing\"q`},
	} {
		if got := SplitArgs(in); !slices.Equal(got, want) {
			t.Errorf("SplitArgs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJoinArgsRoundTrip(t *testing.T) {
	for _, args := range [][]string{
		{"-a", "b"},
		{`C:\Program Files\x\`, `say "hi"`, ""},
		{`a\\b`, `\"`, "tab\there", `end\`},
	} {
		if got := SplitArgs(JoinArgs(args)); !slices.Equal(got, args) {
			t.Errorf("%q -> %q -> %q", args, JoinArgs(args), got)
		}
	}
}
