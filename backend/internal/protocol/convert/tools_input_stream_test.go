package convert

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCustomInputStreamEverySplit checks every byte boundary of escaped Unicode.
// Reassembled output must match the terminal input, including surrogate pairs and UTF-8 text.
func TestCustomInputStreamEverySplit(t *testing.T) {
	encoded := ` { "input" : "hello\n\"\\\u4e2d\ud83d\ude03文" }`
	want := "hello\n\"\\中😃文"
	for split := 0; split <= len(encoded); split++ {
		var stream customInputStream
		a, err := stream.Write(encoded[:split])
		require.NoError(t, err, "split %d", split)
		b, err := stream.Write(encoded[split:])
		require.NoError(t, err, "split %d", split)
		require.Equal(t, want, a+b, "split %d", split)
		final, err := stream.Input()
		require.NoError(t, err)
		require.Equal(t, want, final)
	}
	var stream customInputStream
	var got strings.Builder
	for _, b := range []byte(encoded) {
		text, err := stream.Write(string([]byte{b}))
		require.NoError(t, err)
		_, _ = got.WriteString(text)
	}
	require.Equal(t, want, got.String())
}
