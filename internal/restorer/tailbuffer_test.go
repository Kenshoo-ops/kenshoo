package restorer

import "testing"

func TestTailBufferKeepsExactlyTheLastBytes(t *testing.T) {
	in := make([]byte, stderrTailBytes+1)
	for i := range in {
		in[i] = byte('a' + i%26)
	}
	var tb tailBuffer
	tb.Write(in[:stderrTailBytes])
	if len(tb.buf) != stderrTailBytes {
		t.Fatalf("after exactly the limit, buffer holds %d bytes, want %d", len(tb.buf), stderrTailBytes)
	}
	tb.Write(in[stderrTailBytes:])
	if len(tb.buf) != stderrTailBytes {
		t.Fatalf("one byte over the limit, buffer holds %d bytes, want %d", len(tb.buf), stderrTailBytes)
	}
	if string(tb.buf) != string(in[1:]) {
		t.Error("buffer does not hold the last bytes written")
	}
}

func TestTailBufferNeverExceedsLimitBetweenWrites(t *testing.T) {
	var tb tailBuffer
	for i := 0; i < 3*stderrTailBytes; i++ {
		tb.Write([]byte{byte('a' + i%26)})
		if len(tb.buf) > stderrTailBytes {
			t.Fatalf("after %d bytes the buffer holds %d, limit is %d", i+1, len(tb.buf), stderrTailBytes)
		}
	}
}
