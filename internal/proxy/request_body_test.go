package proxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// undeclared hides a reader's type, so httptest.NewRequest cannot tell its
// length (a chunked upload).
type undeclared struct{ io.Reader }

func TestBufferRequestBodyReadsOnceAndShares(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", strings.NewReader("RIFF-audio"))
	first, err := bufferRequestBody(r)
	require.NoError(t, err)
	assert.Equal(t, "RIFF-audio", string(first))
	assert.EqualValues(t, len(first), r.ContentLength)

	second, err := bufferRequestBody(r)
	require.NoError(t, err)
	assert.Same(t, &first[0], &second[0], "a later stage takes the same bytes, not a copy")

	forwarded, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, "RIFF-audio", string(forwarded), "the body is still readable from its start")

	// A body something has started reading is read on from where it stands.
	r.Body = newBufferedBody([]byte("0123456789"))
	_, _ = io.CopyN(io.Discard, r.Body, 4)
	rest, err := bufferRequestBody(r)
	require.NoError(t, err)
	assert.Equal(t, "456789", string(rest))
}

func TestReadBodyMatchesReadAll(t *testing.T) {
	const body = "0123456789"
	for name, declared := range map[string]int64{"exact": 10, "undeclared": -1, "zero": 0, "short": 4, "long": 64, "huge": maxPresizedBodyBytes + 1} {
		t.Run(name, func(t *testing.T) {
			got, err := readBody(iotest.OneByteReader(strings.NewReader(body)), declared)
			require.NoError(t, err)
			assert.Equal(t, body, string(got))
		})
	}
	t.Run("a read error is returned with what arrived", func(t *testing.T) {
		broken := io.MultiReader(strings.NewReader("0123"), iotest.ErrReader(io.ErrUnexpectedEOF))
		got, err := readBody(broken, 10)
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, "0123", string(got))
	})
}

func TestBufferRequestBodyUpTo(t *testing.T) {
	t.Run("a body within the limit is buffered", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/", undeclared{strings.NewReader("0123456789")})
		data, over, err := bufferRequestBodyUpTo(r, 10)
		require.NoError(t, err)
		assert.False(t, over)
		assert.Equal(t, "0123456789", string(data))
		_, ok := buffered(r)
		assert.True(t, ok)
	})
	t.Run("a declared length over the limit is not read", func(t *testing.T) {
		src := strings.NewReader("0123456789")
		r := httptest.NewRequest(http.MethodPost, "/", src)
		data, over, err := bufferRequestBodyUpTo(r, 9)
		require.NoError(t, err)
		assert.True(t, over)
		assert.Nil(t, data)
		assert.Equal(t, 10, src.Len(), "nothing was read")
	})
	t.Run("an undeclared body over the limit stays readable in full", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/", undeclared{strings.NewReader("0123456789")})
		_, over, err := bufferRequestBodyUpTo(r, 4)
		require.NoError(t, err)
		assert.True(t, over)
		all, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.Equal(t, "0123456789", string(all))
	})
	t.Run("an already buffered body is measured, not read again", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		held := []byte("0123456789")
		r.Body = newBufferedBody(held)
		data, over, err := bufferRequestBodyUpTo(r, 4)
		require.NoError(t, err)
		assert.True(t, over)
		assert.Same(t, &held[0], &data[0])
	})
	t.Run("a read error reaches the next reader too", func(t *testing.T) {
		boom := errors.New("connection reset")
		r := httptest.NewRequest(http.MethodPost, "/", undeclared{io.MultiReader(strings.NewReader("0123"), iotest.ErrReader(boom))})
		_, over, err := bufferRequestBodyUpTo(r, 10)
		assert.ErrorIs(t, err, boom)
		assert.False(t, over)
		var again bytes.Buffer
		_, err = again.ReadFrom(r.Body)
		assert.ErrorIs(t, err, boom)
		assert.Equal(t, "0123", again.String())
	})
}
