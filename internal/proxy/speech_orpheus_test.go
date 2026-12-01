package proxy

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func orpheusToken(slot, code int) string {
	return fmt.Sprintf("<custom_token_%d>", orpheusAudioTokenBase+slot*orpheusCodebookSize+code)
}

func orpheusFrameText(codes [7]int) string {
	var b strings.Builder
	for slot, code := range codes {
		b.WriteString(orpheusToken(slot, code))
	}
	return b.String()
}

// The stream a live lane sent on 2026-12-01: markers 4, 5, 1, the frames, then
// 2, 6, 3 and a next turn of text.
func TestOrpheusParserReadsALaneStream(t *testing.T) {
	text := "<custom_token_4><custom_token_5><custom_token_1>" +
		orpheusFrameText([7]int{3919, 1685, 1823, 1514, 1685, 151, 883}) +
		orpheusFrameText([7]int{182, 3804, 9, 4095, 0, 17, 2500}) +
		"<custom_token_2><custom_token_6><custom_token_3>" + orpheusFrameText([7]int{1, 1, 1, 1, 1, 1, 1})

	var p orpheusParser
	frames := p.feed(text)

	require.Len(t, frames, 2, "nothing after end of speech is audio")
	assert.Equal(t, orpheusFrame{3919, 1685, 1823, 1514, 1685, 151, 883}, frames[0])
	assert.Equal(t, orpheusFrame{182, 3804, 9, 4095, 0, 17, 2500}, frames[1])
	assert.True(t, p.ended)
	assert.Zero(t, p.dropped)
	assert.Empty(t, p.feed(orpheusFrameText([7]int{5, 5, 5, 5, 5, 5, 5})), "text after end of speech is ignored")
}

// Text may be split anywhere, also inside a token.
func TestOrpheusParserSurvivesAnySplit(t *testing.T) {
	text := "<custom_token_1>" + orpheusFrameText([7]int{1, 2, 3, 4, 5, 6, 7}) + orpheusFrameText([7]int{8, 9, 10, 11, 12, 13, 14})
	for cut := 1; cut < len(text); cut++ {
		var p orpheusParser
		frames := append(p.feed(text[:cut]), p.feed(text[cut:])...)
		require.Len(t, frames, 2, "cut at %d", cut)
		assert.Equal(t, orpheusFrame{8, 9, 10, 11, 12, 13, 14}, frames[1], "cut at %d", cut)
	}
	var p orpheusParser
	var frames []orpheusFrame
	for i := 0; i < len(text); i++ {
		frames = append(frames, p.feed(text[i:i+1])...)
	}
	assert.Len(t, frames, 2, "one byte at a time")
}

// A token out of slot order drops the frame it broke; assembly resumes at the
// next frame start.
func TestOrpheusParserResyncsOnALostToken(t *testing.T) {
	good := [7]int{1, 2, 3, 4, 5, 6, 7}
	broken := orpheusToken(0, 9) + orpheusToken(1, 9) + orpheusToken(3, 9) + orpheusToken(4, 9) // slot 2 missing
	var p orpheusParser
	frames := p.feed(orpheusFrameText(good) + broken + orpheusFrameText(good) + "plain text <custom_token_99999999>")

	require.Len(t, frames, 2)
	assert.Equal(t, orpheusFrame{1, 2, 3, 4, 5, 6, 7}, frames[1])
	assert.Equal(t, 4, p.dropped)
}

func TestSNACDecodeFramesAreTheServersContract(t *testing.T) {
	enc := snacDecodeFrames([]orpheusFrame{{10, 11, 12, 13, 14, 15, 16}, {20, 21, 22, 23, 24, 25, 26}})

	ints := func(s string) []int32 {
		raw, err := base64.StdEncoding.DecodeString(s)
		require.NoError(t, err)
		out := make([]int32, len(raw)/4)
		for i := range out {
			out[i] = int32(binary.LittleEndian.Uint32(raw[i*4:]))
		}
		return out
	}
	// Codebooks [0] | [1 4] | [2 3 5 6], as tts-lane packs them.
	assert.Equal(t, []int32{10, 20}, ints(enc[0]))
	assert.Equal(t, []int32{11, 14, 21, 24}, ints(enc[1]))
	assert.Equal(t, []int32{12, 13, 15, 16, 22, 23, 25, 26}, ints(enc[2]))
}

func TestWAVPCM16(t *testing.T) {
	samples := []byte{1, 0, 2, 0, 3, 0}
	doc := wavStreamHeader()
	doc = append(doc, samples...)

	got, err := wavPCM16(doc)
	require.NoError(t, err, "a header of unknown length reads to the end")
	assert.Equal(t, samples, got)

	binary.LittleEndian.PutUint32(doc[40:], 4)
	got, err = wavPCM16(doc)
	require.NoError(t, err)
	assert.Equal(t, samples[:4], got, "a declared length is honored")

	_, err = wavPCM16([]byte("not audio"))
	assert.Error(t, err)

	stereo := wavStreamHeader()
	binary.LittleEndian.PutUint16(stereo[22:], 2)
	_, err = wavPCM16(stereo)
	assert.ErrorContains(t, err, "2 channel")
}

func TestSpeechSegments(t *testing.T) {
	assert.Equal(t, []string{"Hello there. How are you?"}, speechSegments("Hello there.  How are you?\n"),
		"short sentences share a segment")
	assert.Empty(t, speechSegments(" \n "))

	sentence := strings.Repeat("word ", 30) + "end."
	got := speechSegments(sentence + " " + sentence + " Version 3.5 is out.")
	require.Len(t, got, 2, "a segment is filled up to the target, not past it")
	assert.Equal(t, sentence, got[0])
	assert.Equal(t, sentence+" Version 3.5 is out.", got[1], "a period inside a number does not end a sentence")

	// A short opener is not left alone in front of a long sentence.
	opener := speechSegments("Well. " + sentence + " " + sentence)
	require.Len(t, opener, 2)
	assert.Equal(t, "Well. "+sentence, opener[0])
	tooLong := strings.Repeat("word ", 63) + "end."
	assert.Equal(t, []string{"Well.", tooLong}, speechSegments("Well. "+tooLong), "but never past the longest segment")

	long := strings.Repeat("clause one, ", 60)
	for _, seg := range speechSegments(long) {
		assert.LessOrEqual(t, len(seg), speechSegmentMax)
		assert.True(t, strings.HasSuffix(seg, ","), "a long sentence is cut at a clause: %q", seg)
	}
	assert.Equal(t, strings.Join(strings.Fields(long), " "), strings.Join(speechSegments(long), " "), "no text is lost")

	unbroken := strings.Repeat("é", speechSegmentMax)
	for _, seg := range speechSegments(unbroken) {
		assert.True(t, len(seg) <= speechSegmentMax && strings.Trim(seg, "é") == "", "cuts fall on rune boundaries")
	}
}

func TestOrpheusMaxTokensStaysInsideTheContext(t *testing.T) {
	assert.Equal(t, 660, orpheusMaxTokens("Hi"))
	assert.Equal(t, 3500, orpheusMaxTokens(strings.Repeat("a", speechSegmentMax)))
}
