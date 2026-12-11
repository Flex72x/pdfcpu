package filter

import (
	"bytes"
	"compress/zlib"
	"errors"
	"testing"
)

func TestCCITTRejectsHugeColumnsBeforeAlloc(t *testing.T) {
	f := ccittDecode{
		baseFilter: baseFilter{
			parms:          map[string]int{"Columns": 2147483647},
			maxDecodeBytes: 4096,
		},
	}
	_, err := f.DecodeLength(bytes.NewReader(nil), 4096)
	if !errors.Is(err, ErrDecodeLimitExceeded) {
		t.Fatalf("DecodeLength() error = %v, want ErrDecodeLimitExceeded", err)
	}
}

func TestFlateDecodeToUnlimitedWhenMaxDecodeBytesNonPositive(t *testing.T) {
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	payload := bytes.Repeat([]byte("hello pdf "), 50)
	if _, err := zw.Write(payload); err != nil {
		t.Fatalf("zlib write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zlib close: %v", err)
	}

	for _, maxBytes := range []int64{0, -1} {
		f := flate{baseFilter: baseFilter{maxDecodeBytes: maxBytes}}
		var out bytes.Buffer
		n, err := f.decodeTo(bytes.NewReader(compressed.Bytes()), &out, false)
		if err != nil {
			t.Fatalf("maxDecodeBytes=%d: decodeTo() error = %v", maxBytes, err)
		}
		if n != int64(len(payload)) || !bytes.Equal(out.Bytes(), payload) {
			t.Fatalf("maxDecodeBytes=%d: decoded %d bytes, want %d", maxBytes, n, len(payload))
		}
	}
}
