package convert

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// tools_input_stream.go decodes the string inside a lowered custom-tool input
// while argument fragments arrive. The normal wrapper contains one input
// string. Its prefix and incomplete JSON escapes are held across fragments,
// while complete text is returned immediately for downstream delivery.
//
// Completed decoded text remains available for the mandatory input.done event.
// The encoded argument is not retained alongside that text. Unusual wrappers
// use the existing terminal compatibility conversion until a string has been
// recognized; after delivery begins, malformed or inconsistent content fails
// the stream because already delivered bytes cannot be replaced safely.

// customInputStream owns one argument decoder and its terminal decoded value.
// Callers serialize writes with the enclosing Responses stream event consumer.
type customInputStream struct {
	prefix  strings.Builder // unrecognized wrapper prefix bytes
	text    strings.Builder // decoded terminal input text
	tail    string          // incomplete escape or UTF-8 bytes
	stage   int             // wrapper prefix position
	started bool            // input string opening observed
	closed  bool            // input string closing observed
	ended   bool            // wrapper closing brace observed
	compat  bool            // terminal compatibility decoding selected
}

// Write returns complete decoded input from the supplied argument fragment.
// An incomplete wrapper or escape produces an empty string until enough bytes
// arrive. Before string recognition, unexpected wrapper shapes use terminal
// conversion; after recognition, invalid escapes return an error.
//
// Unicode surrogate pairs and UTF-8 runes are emitted together even when their
// bytes span events. Only the undecodable suffix is carried into the next call,
// and decoded text is retained once for the protocol's full terminal input.
func (s *customInputStream) Write(fragment string) (string, error) {
	if s.compat {
		_, _ = s.prefix.WriteString(fragment)
		return "", nil
	}
	const wrapper = `{"input":"`
	for !s.started && fragment != "" {
		b := fragment[0]
		_ = s.prefix.WriteByte(b)
		fragment = fragment[1:]
		// Whitespace is legal between JSON tokens, but not inside the input key.
		// Keeping key bytes exact leaves alternative wrappers to terminal conversion.
		between := s.stage == 0 || s.stage == 1 || s.stage == 8 || s.stage == 9
		if between && strings.ContainsRune(" \t\r\n", rune(b)) {
			if s.prefix.Len() > 256 {
				s.compat = true
			}
		} else if b != wrapper[s.stage] {
			s.compat = true
		} else {
			s.stage++
			s.started = s.stage == len(wrapper)
		}
		if s.compat {
			_, _ = s.prefix.WriteString(fragment)
			return "", nil
		}
	}
	if !s.started {
		return "", nil
	}
	if s.closed {
		return "", s.finishSuffix(fragment)
	}
	s.prefix.Reset()
	encoded := s.tail + fragment
	s.tail = ""
	end := 0
	for end < len(encoded) {
		switch encoded[end] {
		case '"':
			s.closed = true
			if err := s.finishSuffix(encoded[end+1:]); err != nil {
				return "", err
			}
			goto decode
		case '\\':
			if end+1 >= len(encoded) {
				goto decode
			}
			size := 2
			if encoded[end+1] == 'u' {
				size = 6
				if end+size > len(encoded) {
					goto decode
				}
				// A high surrogate may pair with the next JSON escape. Hold both
				// until their complete representation can be decoded in one operation.
				if (encoded[end+2] == 'd' || encoded[end+2] == 'D') && strings.ContainsRune("89aAbB", rune(encoded[end+3])) {
					if end+size == len(encoded) || (encoded[end+size] == '\\' && end+size+6 > len(encoded)) {
						goto decode
					}
					if strings.HasPrefix(encoded[end+size:], `\u`) {
						size += 6
					}
				}
			}
			end += size
		default:
			if !utf8.FullRuneInString(encoded[end:]) {
				goto decode
			}
			_, size := utf8.DecodeRuneInString(encoded[end:])
			end += size
		}
	}
decode:
	if !s.closed {
		s.tail = encoded[end:]
	}
	if end == 0 {
		return "", nil
	}
	var decoded string
	if err := unmarshalPermissive([]byte(`"`+encoded[:end]+`"`), &decoded); err != nil {
		return "", fmt.Errorf("decode custom tool input fragment: %w", err)
	}
	_, _ = s.text.WriteString(decoded)
	return decoded, nil
}

// Input returns decoded input for terminal events lacking a full argument.
// Unrecognized wrappers use the same conversion as buffered responses. A
// recognized but unfinished string returns an error instead of completing it.
func (s *customInputStream) Input() (string, error) {
	if !s.started {
		return unwrapCustomToolInput(s.prefix.String()), nil
	}
	if !s.closed || !s.ended || s.tail != "" {
		return "", fmt.Errorf("incomplete custom tool input string")
	}
	return s.text.String(), nil
}

// finishSuffix checks the remainder of a recognized single-input wrapper.
// It accepts whitespace and one closing brace across arbitrary fragments;
// unexpected members fail after streaming has made replacement impossible.
// The ended flag belongs to this tool call and survives empty fragments, so
// another closing brace cannot be accepted as a fresh wrapper. A closing quote
// can arrive separately from the brace; Input requires both before declaring
// the accumulated value complete.
func (s *customInputStream) finishSuffix(fragment string) error {
	for _, b := range fragment {
		if strings.ContainsRune(" \t\r\n", b) {
			continue
		}
		if b != '}' || s.ended {
			return fmt.Errorf("invalid custom tool input wrapper suffix")
		}
		s.ended = true
	}
	return nil
}
