package guard

import "strings"

type segment struct {
	words       []string
	pipesToNext bool
}

// split breaks a command line into simple commands at ; & | newline, parens
// and backticks, honouring quotes. It is deliberately small: it understands
// just enough shell to find command names and flags.
func split(cmd string) []segment {
	var (
		segs   []segment
		words  []string
		cur    strings.Builder
		inWord bool
	)
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endSeg := func(pipe bool) {
		endWord()
		if len(words) > 0 {
			segs = append(segs, segment{words: words, pipesToNext: pipe})
			words = nil
		}
	}
	rs := []rune(cmd)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\'':
			inWord = true
			for i++; i < len(rs) && rs[i] != '\''; i++ {
				cur.WriteRune(rs[i])
			}
		case c == '"':
			inWord = true
			for i++; i < len(rs) && rs[i] != '"'; i++ {
				if rs[i] == '\\' && i+1 < len(rs) {
					i++
				}
				cur.WriteRune(rs[i])
			}
		case c == '\\' && i+1 < len(rs):
			i++
			inWord = true
			cur.WriteRune(rs[i])
		case c == ' ' || c == '\t':
			endWord()
		case c == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				i++
				endSeg(false)
			} else {
				endSeg(true)
			}
		case c == ';' || c == '&' || c == '\n' || c == '(' || c == ')' || c == '`':
			endSeg(false)
		default:
			inWord = true
			cur.WriteRune(c)
		}
	}
	endSeg(false)
	return segs
}
