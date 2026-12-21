package winapp

import "strings"

// SplitArgs splits a Windows command line into arguments the way the C
// runtime does (CommandLineToArgvW's rules): spaces and tabs separate them
// outside double quotes; 2n backslashes before a quote are n backslashes
// and the quote opens or closes a quoted part, 2n+1 are n and a literal
// quote; "" inside quotes is a literal quote; other backslashes are kept.
// A .lnk's arguments and what the GUI's field holds are such a line.
func SplitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	in, have := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			n := 0
			for i < len(s) && s[i] == '\\' {
				n++
				i++
			}
			if i < len(s) && s[i] == '"' {
				cur.WriteString(strings.Repeat(`\`, n/2))
				if n%2 == 1 {
					cur.WriteByte('"')
				} else {
					in = !in
				}
			} else {
				cur.WriteString(strings.Repeat(`\`, n))
				i--
			}
			have = true
		case c == '"':
			if in && i+1 < len(s) && s[i+1] == '"' {
				cur.WriteByte('"')
				i++
			} else {
				in = !in
			}
			have = true
		case (c == ' ' || c == '\t') && !in:
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}

// JoinArgs is SplitArgs' inverse: the command line that splits back into
// args.
func JoinArgs(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		if a != "" && !strings.ContainsAny(a, " \t\"") {
			parts[i] = a
			continue
		}
		var b strings.Builder
		b.WriteByte('"')
		n := 0
		for j := 0; j < len(a); j++ {
			switch a[j] {
			case '\\':
				n++
				continue
			case '"':
				b.WriteString(strings.Repeat(`\`, 2*n+1))
			default:
				b.WriteString(strings.Repeat(`\`, n))
			}
			n = 0
			b.WriteByte(a[j])
		}
		b.WriteString(strings.Repeat(`\`, 2*n))
		b.WriteByte('"')
		parts[i] = b.String()
	}
	return strings.Join(parts, " ")
}
