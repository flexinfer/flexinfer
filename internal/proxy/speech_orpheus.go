package proxy

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Orpheus-3B speech tokens and their SNAC framing.
//
// An Orpheus lane is a Llama-3.2-3B fine-tune behind /v1/completions. Given
// "<|audio|>{voice}: {text}<|eot_id|>" it answers a run of <custom_token_N>
// pieces: markers (N < 10) around audio tokens (N >= 10). Seven audio tokens
// make one frame of the 24 kHz SNAC codec, 2048 samples (85.3 ms):
//
//	N = 10 + slot*4096 + code      slot 0..6, code 0..4095
//	frame slots -> SNAC codebooks  [0] | [1 4] | [2 3 5 6]   (1:2:4 rates)
//
// The slot is carried by the token itself, so a frame is checked as it is
// assembled instead of guessing a phase for the whole utterance: a token whose
// slot is not the next one drops the partial frame and assembly resumes at the
// next slot 0.

const (
	// speechSampleRate is SNAC 24 kHz's output rate, the rate of every
	// response.
	speechSampleRate = 24000
	// speechFrameSamples is one Orpheus frame decoded: 4 fine codes x 512.
	speechFrameSamples = 2048
	// speechFrameTokens is the audio tokens in one frame.
	speechFrameTokens = 7

	orpheusAudioTokenBase = 10
	orpheusCodebookSize   = 4096
	// orpheusEndOfSpeech is <custom_token_2>. The model keeps generating
	// after it (a next "human" turn), so the request stops on it.
	orpheusEndOfSpeech    = 2
	orpheusEndOfSpeechStr = "<custom_token_2>"

	orpheusTokenPrefix = "<custom_token_"
)

// speechFrameDuration is the playing time of one frame.
const speechFrameSeconds = float64(speechFrameSamples) / speechSampleRate

// orpheusFrame is one frame's seven codes in slot order.
type orpheusFrame [speechFrameTokens]int32

// orpheusPrompt is the completion prompt for one utterance.
func orpheusPrompt(voice, text string) string {
	return "<|audio|>" + voice + ": " + text + "<|eot_id|>"
}

// orpheusMaxTokens bounds one utterance's generation: about 5.5 audio tokens
// per character at speaking pace, budgeted generously and kept inside the
// lane's 4096-token context.
func orpheusMaxTokens(text string) int {
	return min(3500, 600+30*utf8.RuneCountInString(text))
}

// orpheusParser turns streamed completion text into frames. Text may arrive
// split anywhere; feed keeps an unfinished token for the next call.
type orpheusParser struct {
	pending string
	frame   orpheusFrame
	filled  int
	// ended is set once the end-of-speech marker was read; later text is
	// ignored.
	ended bool
	// dropped counts audio tokens discarded for arriving out of slot order.
	dropped int
}

// feed consumes text and returns the frames it completed.
func (p *orpheusParser) feed(text string) []orpheusFrame {
	if p.ended || text == "" {
		return nil
	}
	buf := p.pending + text
	p.pending = ""
	var frames []orpheusFrame
	for {
		start := strings.Index(buf, orpheusTokenPrefix)
		if start < 0 {
			// Keep a tail that could be the start of a token.
			p.pending = partialTokenTail(buf)
			return frames
		}
		rest := buf[start+len(orpheusTokenPrefix):]
		end := strings.IndexByte(rest, '>')
		if end < 0 {
			if len(rest) > 12 {
				// Not a token: no id is this long. Skip the prefix.
				buf = rest
				continue
			}
			p.pending = buf[start:]
			return frames
		}
		n, err := strconv.Atoi(rest[:end])
		buf = rest[end+1:]
		if err != nil {
			continue
		}
		if n == orpheusEndOfSpeech {
			p.ended = true
			p.dropped += p.filled
			p.filled = 0
			return frames
		}
		if f, ok := p.token(n); ok {
			frames = append(frames, f)
		}
	}
}

// token places one <custom_token_N> and reports a completed frame.
func (p *orpheusParser) token(n int) (orpheusFrame, bool) {
	v := n - orpheusAudioTokenBase
	if v < 0 {
		return orpheusFrame{}, false // a marker
	}
	slot, code := v/orpheusCodebookSize, v%orpheusCodebookSize
	if slot >= speechFrameTokens {
		return orpheusFrame{}, false
	}
	if slot != p.filled {
		p.dropped += p.filled
		p.filled = 0
		if slot != 0 {
			p.dropped++
			return orpheusFrame{}, false
		}
	}
	p.frame[slot] = int32(code)
	p.filled++
	if p.filled < speechFrameTokens {
		return orpheusFrame{}, false
	}
	p.filled = 0
	return p.frame, true
}

// partialTokenTail returns the suffix of s that is a proper prefix of the
// token opener, so a token split across two writes is not lost.
func partialTokenTail(s string) string {
	for n := min(len(orpheusTokenPrefix)-1, len(s)); n > 0; n-- {
		if strings.HasPrefix(orpheusTokenPrefix, s[len(s)-n:]) {
			return s[len(s)-n:]
		}
	}
	return ""
}

// snacDecodeFrames is the snac lane's /v1/audio/decode `frames` field for a
// run of frames: three base64 little-endian int32 streams at 1:2:4 rates
// (build/server-snac.py).
func snacDecodeFrames(frames []orpheusFrame) [3]string {
	c0 := make([]byte, 0, len(frames)*4)
	c1 := make([]byte, 0, len(frames)*8)
	c2 := make([]byte, 0, len(frames)*16)
	put := func(b []byte, v int32) []byte { return binary.LittleEndian.AppendUint32(b, uint32(v)) }
	for _, f := range frames {
		c0 = put(c0, f[0])
		c1 = put(put(c1, f[1]), f[4])
		c2 = put(put(put(put(c2, f[2]), f[3]), f[5]), f[6])
	}
	enc := base64.StdEncoding.EncodeToString
	return [3]string{enc(c0), enc(c1), enc(c2)}
}

// wavPCM16 returns the samples of a 16-bit mono WAV document.
func wavPCM16(doc []byte) ([]byte, error) {
	if len(doc) < 12 || string(doc[0:4]) != "RIFF" || string(doc[8:12]) != "WAVE" {
		return nil, fmt.Errorf("not a RIFF/WAVE document (%d bytes)", len(doc))
	}
	var channels, bits uint16
	var rate uint32
	for off := 12; off+8 <= len(doc); {
		id := string(doc[off : off+4])
		size := int(binary.LittleEndian.Uint32(doc[off+4 : off+8]))
		body := off + 8
		if size < 0 || body+size > len(doc) {
			size = len(doc) - body // a streamed header declares no length
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return nil, fmt.Errorf("short fmt chunk (%d bytes)", size)
			}
			channels = binary.LittleEndian.Uint16(doc[body+2 : body+4])
			rate = binary.LittleEndian.Uint32(doc[body+4 : body+8])
			bits = binary.LittleEndian.Uint16(doc[body+14 : body+16])
		case "data":
			if channels != 1 || bits != 16 || rate != speechSampleRate {
				return nil, fmt.Errorf("decoder answered %d Hz, %d channel(s), %d bit; want %d Hz mono 16 bit",
					rate, channels, bits, speechSampleRate)
			}
			return doc[body : body+size], nil
		}
		off = body + size + size%2
	}
	return nil, fmt.Errorf("no data chunk")
}

// wavStreamHeader is a 16-bit mono WAV header for a stream whose length is
// not known when it starts: both sizes are 0xFFFFFFFF, which players read as
// "until the end".
func wavStreamHeader() []byte {
	const unknown = 0xFFFFFFFF
	h := make([]byte, 0, 44)
	h = append(h, "RIFF"...)
	h = binary.LittleEndian.AppendUint32(h, unknown)
	h = append(h, "WAVEfmt "...)
	h = binary.LittleEndian.AppendUint32(h, 16)
	h = binary.LittleEndian.AppendUint16(h, 1) // PCM
	h = binary.LittleEndian.AppendUint16(h, 1) // mono
	h = binary.LittleEndian.AppendUint32(h, speechSampleRate)
	h = binary.LittleEndian.AppendUint32(h, speechSampleRate*2)
	h = binary.LittleEndian.AppendUint16(h, 2)
	h = binary.LittleEndian.AppendUint16(h, 16)
	h = append(h, "data"...)
	h = binary.LittleEndian.AppendUint32(h, unknown)
	return h
}

// Text is spoken one segment at a time: a generation is bounded by the lane's
// context (about 40 s of audio) and Orpheus is steadier on a sentence or two
// than on a page.
const (
	// speechSegmentTarget is the length a segment is filled up to with whole
	// sentences.
	speechSegmentTarget = 220
	// speechSegmentMax is the longest segment; a longer sentence is cut at a
	// clause or word boundary.
	speechSegmentMax = 320
	// speechSegmentMin is the length below which a segment takes the next
	// sentence even past the target (never past the maximum). The lane starts
	// each segment with a prompt and two frames of look-ahead, about 0.4 s
	// without audio, which the audio of the segment before has to cover; a
	// three-word opener does not.
	speechSegmentMin = 60
)

// speechSegments splits text into utterances at sentence ends, joining short
// sentences and cutting long ones.
func speechSegments(text string) []string {
	var segments []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			segments = append(segments, s)
		}
		cur.Reset()
	}
	for _, sentence := range splitSentences(text) {
		for _, piece := range cutLong(sentence, speechSegmentMax) {
			limit := speechSegmentTarget
			if cur.Len() < speechSegmentMin {
				limit = speechSegmentMax
			}
			if cur.Len() > 0 && cur.Len()+1+len(piece) > limit {
				flush()
			}
			if cur.Len() > 0 {
				cur.WriteByte(' ')
			}
			cur.WriteString(piece)
		}
	}
	flush()
	return segments
}

// splitSentences cuts text after sentence punctuation followed by space, and
// at line breaks.
func splitSentences(text string) []string {
	var out []string
	start := 0
	runes := []rune(text)
	emit := func(end int) {
		if s := strings.TrimSpace(string(runes[start:end])); s != "" {
			out = append(out, strings.Join(strings.Fields(s), " "))
		}
		start = end
	}
	for i, r := range runes {
		switch {
		case r == '\n':
			emit(i + 1)
		case strings.ContainsRune(".!?…", r):
			if i+1 == len(runes) || unicode.IsSpace(runes[i+1]) {
				emit(i + 1)
			}
		}
	}
	emit(len(runes))
	return out
}

// cutLong splits s into pieces of at most limit bytes, preferring a clause
// boundary and falling back to a space.
func cutLong(s string, limit int) []string {
	var out []string
	for len(s) > limit {
		cut := strings.LastIndexAny(s[:limit], ",;:")
		if cut < limit/2 {
			cut = strings.LastIndexByte(s[:limit], ' ')
		}
		if cut < limit/2 {
			cut = limit
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
		} else {
			cut++
		}
		out = append(out, strings.TrimSpace(s[:cut]))
		s = strings.TrimSpace(s[cut:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}
