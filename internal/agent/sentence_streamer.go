package agent

import "strings"

// SentenceStreamer incrementally splits streamed LLM tokens into speakable sentences/clauses
// without breaking decimals (1.89), IP addresses (203.0.113.10), or domain names.
type SentenceStreamer struct {
	buf         strings.Builder
	inCodeBlock bool
	fenceTick   int
}

func (s *SentenceStreamer) Push(delta string) []string {
	if delta == "" {
		return nil
	}

	// Filter out fenced ``` code blocks incrementally across chunks.
	for i := 0; i < len(delta); i++ {
		ch := delta[i]
		if ch == '`' {
			s.fenceTick++
			if s.fenceTick == 3 {
				s.inCodeBlock = !s.inCodeBlock
				s.fenceTick = 0
			}
			continue
		}
		if s.fenceTick > 0 {
			if !s.inCodeBlock {
				for k := 0; k < s.fenceTick; k++ {
					s.buf.WriteByte('`')
				}
			}
			s.fenceTick = 0
		}
		if !s.inCodeBlock {
			s.buf.WriteByte(ch)
		}
	}

	return s.drainReady(false)
}

func (s *SentenceStreamer) Flush() string {
	if s.fenceTick > 0 && !s.inCodeBlock {
		for k := 0; k < s.fenceTick; k++ {
			s.buf.WriteByte('`')
		}
	}
	s.fenceTick = 0

	rem := strings.TrimSpace(s.buf.String())
	s.buf.Reset()
	return rem
}

func (s *SentenceStreamer) drainReady(force bool) []string {
	var out []string
	cur := s.buf.String()

	for {
		cut := findSentenceCut(cur)
		if cut < 0 {
			break
		}
		seg := strings.TrimSpace(cur[:cut])
		cur = strings.TrimLeft(cur[cut:], " \t\r\n")
		if seg != "" {
			out = append(out, seg)
		}
	}

	if force {
		if tail := strings.TrimSpace(cur); tail != "" {
			out = append(out, tail)
		}
		cur = ""
	}

	s.buf.Reset()
	s.buf.WriteString(cur)
	return out
}

func findSentenceCut(s string) int {
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '.', '?', '!':
			end := i + 1
			for end < len(s) && (s[end] == '.' || s[end] == '?' || s[end] == '!') {
				end++
			}
			// Require whitespace after punctuation so decimals, IPs, and domains never split mid-token.
			if end < len(s) && (s[end] == ' ' || s[end] == '\t' || s[end] == '\n' || s[end] == '\r') {
				return end
			}
		case ',', ';':
			if i+1 < len(s) && (s[i+1] == ' ' || s[i+1] == '\t' || s[i+1] == '\n') {
				if len(strings.Fields(s[:i+1])) >= 10 {
					return i + 1
				}
			}
		case '\n':
			if i > 0 && len(strings.Fields(s[:i])) >= 4 {
				return i
			}
		}
	}
	return -1
}
