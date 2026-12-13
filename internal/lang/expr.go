package lang

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// IsIdent reports whether s can be written as a bare HCL identifier.
func IsIdent(s string) bool { return identRe.MatchString(s) }

// Expr validates src as a single HCL expression and normalizes references
// (a leading "resource." is removed).
func Expr(src string) (string, error) {
	src = strings.TrimSpace(src)
	// Wrapping in parentheses lets an expression span several lines.
	probe := src
	if strings.Contains(src, "\n") && !strings.Contains(src, "<<") {
		probe = "(" + src + ")"
	}
	if _, diags := hclsyntax.ParseExpression([]byte(probe), "expr", hcl.InitialPos); diags.HasErrors() {
		return "", fmt.Errorf("invalid expression %q: %s", src, diags[0].Detail)
	}
	return stripResourcePrefix(src), nil
}

func stripResourcePrefix(src string) string {
	toks, _ := hclsyntax.LexExpression([]byte(src), "expr", hcl.InitialPos)
	var b strings.Builder
	last := 0
	for i := 0; i+1 < len(toks); i++ {
		t := toks[i]
		if t.Type != hclsyntax.TokenIdent || string(t.Bytes) != "resource" || toks[i+1].Type != hclsyntax.TokenDot {
			continue
		}
		if i > 0 && toks[i-1].Type == hclsyntax.TokenDot {
			continue
		}
		b.WriteString(src[last:t.Range.Start.Byte])
		last = toks[i+1].Range.End.Byte
	}
	b.WriteString(src[last:])
	return b.String()
}

// closeBrace returns the index of the "}" matching the "{" at s[open], skipping
// over quoted strings, or -1.
func closeBrace(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				} else if (s[i] == '$' || s[i] == '%') && i+1 < len(s) && s[i+1] == '{' {
					end := closeBrace(s, i+1)
					if end < 0 {
						return -1
					}
					i = end
				}
			}
		}
	}
	return -1
}

// WholeExpr reports whether s is exactly one "${ ... }" and returns its inside.
func WholeExpr(s string) (string, bool) {
	if !strings.HasPrefix(s, "${") {
		return "", false
	}
	if closeBrace(s, 1) != len(s)-1 {
		return "", false
	}
	return s[2 : len(s)-1], true
}

type segment struct {
	text string
	code bool // an interpolation or template directive, kept verbatim
}

func segments(s string) ([]segment, error) {
	var out []segment
	lit := 0
	flush := func(end int) {
		if end > lit {
			out = append(out, segment{text: s[lit:end]})
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '$' && c != '%' {
			continue
		}
		// "$${" and "%%{" are HCL's escapes for a literal "${" and "%{".
		if i+2 < len(s) && s[i+1] == c && s[i+2] == '{' {
			flush(i)
			out = append(out, segment{text: s[i : i+3], code: true})
			i += 2
			lit = i + 1
			continue
		}
		if i+1 >= len(s) || s[i+1] != '{' {
			continue
		}
		end := closeBrace(s, i+1)
		if end < 0 {
			return nil, fmt.Errorf("unterminated %q in %q (write $${ for a literal ${)", s[i:i+2], s)
		}
		flush(i)
		code := s[i : end+1]
		if c == '$' {
			code = "${" + stripResourcePrefix(s[i+2:end]) + "}"
		}
		out = append(out, segment{text: code, code: true})
		i = end
		lit = i + 1
	}
	flush(len(s))
	return out, nil
}

func escapeLiteral(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// Quoted renders s as a quoted HCL string; ${...} and %{...} stay live.
func Quoted(s string) (string, error) {
	segs, err := segments(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, g := range segs {
		if g.code {
			b.WriteString(g.text)
		} else {
			b.WriteString(escapeLiteral(g.text))
		}
	}
	b.WriteByte('"')
	out := b.String()
	if _, diags := hclsyntax.ParseExpression([]byte(out), "string", hcl.InitialPos); diags.HasErrors() {
		return "", fmt.Errorf("invalid template string %q: %s", s, diags[0].Detail)
	}
	return out, nil
}

// String renders a YAML string: a whole "${...}" becomes a bare expression, a
// newline-terminated multi-line string a heredoc, anything else a quoted string.
func String(s string) (string, error) {
	if inner, ok := WholeExpr(s); ok {
		return Expr(inner)
	}
	if strings.HasSuffix(s, "\n") && !strings.Contains(s, "\r") {
		segs, err := segments(s)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, g := range segs {
			b.WriteString(g.text)
		}
		body := b.String()
		delim := "EOT"
		for n := 1; regexp.MustCompile(`(?m)^\s*` + delim + `\s*$`).MatchString(body); n++ {
			delim = fmt.Sprintf("EOT%d", n)
		}
		return "<<" + delim + "\n" + body + delim, nil
	}
	return Quoted(s)
}
