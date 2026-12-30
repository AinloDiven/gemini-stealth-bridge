package webchannel

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Frame is one WebChannel item: [aid, payload]. Payload is either a status
// string ("noop", "c") or an array of base64 protobuf strings.
type Frame struct {
	AID     int64
	Payload []string
	Raw     json.RawMessage
}

// SplitFrames splits WebChannel's "<n>\n<payload>" framing. The length prefix
// counts UTF-16 code units, so the payload is walked in UTF-16 code units.
func SplitFrames(s string) []string {
	var out []string
	pos := 0
	for pos < len(s) {
		nl := strings.IndexByte(s[pos:], '\n')
		if nl < 0 {
			break
		}
		n, err := strconv.Atoi(strings.TrimSpace(s[pos : pos+nl]))
		if err != nil || n < 0 {
			break
		}
		start := pos + nl + 1
		units := 0
		end := start
		for end < len(s) && units < n {
			r, size := utf8.DecodeRuneInString(s[end:])
			if size == 0 {
				break
			}
			u := utf16.RuneLen(r)
			if u < 0 {
				u = 1
			}
			units += u
			end += size
		}
		if units != n {
			// Fall back to byte slicing only if the body appears byte-length-framed.
			if start+n <= len(s) {
				out = append(out, s[start:start+n])
				pos = start + n
				continue
			}
			break
		}
		out = append(out, s[start:end])
		pos = end
	}
	return out
}

// ParseFrames parses a complete WebChannel response body into frames.
func ParseFrames(body string) []Frame {
	var frames []Frame
	for _, chunk := range SplitFrames(body) {
		frames = append(frames, parseChunk(chunk)...)
	}
	return frames
}

// parseFramesFromBuffer parses as many complete frames as possible from an
// incrementally read buffer and returns the unparsed remainder. It counts
// UTF-16 code units accurately and defers incomplete trailing UTF-8 runes and
// split UTF-16 surrogate pairs until subsequent bytes arrive.
func parseFramesFromBuffer(buf []byte) ([]Frame, []byte) {
	return parseFramesFromBufferMode(buf, false)
}

func parseFramesFromBufferEOF(buf []byte) ([]Frame, []byte) {
	return parseFramesFromBufferMode(buf, true)
}

func parseFramesFromBufferMode(buf []byte, eof bool) ([]Frame, []byte) {
	var frames []Frame
	for len(buf) > 0 {
		nl := bytes.IndexByte(buf, '\n')
		if nl < 0 {
			return frames, buf
		}
		if nl > 24 {
			// No sane length prefix exceeds 24 bytes; discard corrupted prefix line.
			buf = buf[nl+1:]
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(buf[:nl])))
		if err != nil || n < 0 {
			buf = buf[nl+1:]
			continue
		}
		start := nl + 1
		if n == 0 {
			buf = buf[start:]
			continue
		}
		units := 0
		end := start
		incomplete := false
		for end < len(buf) && units < n {
			if !utf8.FullRune(buf[end:]) {
				incomplete = true
				break
			}
			r, size := utf8.DecodeRune(buf[end:])
			if size == 0 {
				incomplete = true
				break
			}
			u := utf16.RuneLen(r)
			if u < 0 {
				u = 1
			}
			units += u
			end += size
		}
		if units != n {
			// Wait for more bytes during streaming whenever we ran out of buffer
			// or hit a partial multi-byte UTF-8 sequence / surrogate pair.
			if !eof || incomplete || units < n {
				if eof && !incomplete && start+n <= len(buf) {
					// EOF fallback only when the remaining buffer cannot possibly
					// receive more bytes and byte-length matches.
					chunk := string(buf[start : start+n])
					frames = append(frames, parseChunk(chunk)...)
					buf = buf[start+n:]
					continue
				}
				return frames, buf
			}
			return frames, buf
		}
		chunk := string(buf[start:end])
		frames = append(frames, parseChunk(chunk)...)
		buf = buf[end:]
	}
	return frames, buf
}

func parseChunk(chunk string) []Frame {
	chunk = strings.TrimSpace(chunk)
	if chunk == "" {
		return nil
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(chunk), &arr); err != nil {
		return nil
	}
	var frames []Frame
	for _, item := range arr {
		var pair []json.RawMessage
		if err := json.Unmarshal(item, &pair); err != nil || len(pair) < 2 {
			continue
		}
		var aid int64
		if err := json.Unmarshal(pair[0], &aid); err != nil {
			continue
		}
		f := Frame{AID: aid, Raw: item}
		var payload []string
		if err := json.Unmarshal(pair[1], &payload); err == nil {
			f.Payload = payload
		} else {
			var one string
			if err := json.Unmarshal(pair[1], &one); err == nil {
				f.Payload = []string{one}
			}
		}
		frames = append(frames, f)
	}
	return frames
}
