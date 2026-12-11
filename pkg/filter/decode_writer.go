package filter

import (
	"errors"
	"fmt"
	"io"
	"slices"
)

type DecodeOption uint8

// RejectTruncatedFlate reports premature EOF in a Flate stream. Image
// consumers otherwise keep the legacy compatibility with partial flushes.
const RejectTruncatedFlate DecodeOption = 1

// ErrTruncatedFlate identifies the premature end tolerated in compatibility mode.
var ErrTruncatedFlate = errors.New("truncated Flate stream")

// DecodeTo writes full decoded samples with the same limits and predictor
// algorithms as Decode. Flate retains only zlib state and two rows; filters
// needing whole-stream codecs retain their existing bounded decoder.
func DecodeTo(name string, parms map[string]int, maxDecodeBytes int64, source io.Reader, destination io.Writer, options ...DecodeOption) (int64, error) {
	decoder, err := NewFilter(name, parms, maxDecodeBytes)
	if err != nil {
		return 0, err
	}
	if f, ok := decoder.(flate); ok {
		return f.decodeTo(source, destination, slices.Contains(options, RejectTruncatedFlate))
	}
	decoded, err := decoder.Decode(source)
	if err != nil {
		return 0, err
	}
	return io.CopyBuffer(destination, decoded, make([]byte, 32<<10))
}

func (f flate) decodeTo(source io.Reader, destination io.Writer, rejectTruncated bool) (total int64, err error) {
	rc, err := AcquireZlibReader(source)
	if err != nil {
		return 0, err
	}
	tracking := zlibErrorTrackingReader{r: rc}
	// The reader pool is reused only after successful decoding.
	defer func() { _ = ReleaseZlibReader(rc, err == nil && tracking.err == nil) }()
	limit := f.decodeLimit(-1)
	predictor, found := f.parms["Predictor"]
	if !found || predictor == PredictorNo {
		var decoded io.Reader = &tracking
		if limit >= 0 && limit < maxInt64 {
			decoded = io.LimitReader(decoded, limit+1)
		}
		total, err = io.CopyBuffer(destination, decoded, make([]byte, 32<<10))
		if limit >= 0 && total > limit {
			err = ErrDecodeLimitExceeded
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			if !rejectTruncated {
				logUnexpectedEOFFlateDecode()
				err = nil
			} else if errors.Is(tracking.err, io.ErrUnexpectedEOF) {
				err = fmt.Errorf("%w: %w", ErrTruncatedFlate, err)
			}
		}
		return total, err
	}
	if err = validatePredictor(predictor); err != nil {
		return 0, err
	}
	colors, bpc, columns, err := f.parameters()
	if err != nil {
		return 0, err
	}
	_, rowLen, stride, err := predictorRowParams(predictor, colors, bpc, columns)
	if err != nil {
		return 0, err
	}
	if limit >= 0 && int64(rowLen) > limit {
		return 0, ErrDecodeLimitExceeded
	}
	current, previous := make([]byte, rowLen), make([]byte, rowLen)
	for {
		n, e := io.ReadFull(&tracking, current)
		if e != nil {
			if n == 0 {
				if errors.Is(e, io.EOF) {
					return total, nil
				}
				if errors.Is(e, io.ErrUnexpectedEOF) {
					if rejectTruncated {
						return total, fmt.Errorf("%w: %w", ErrTruncatedFlate, e)
					}
					return total, nil
				}
			}
			return total, e
		}
		if n != rowLen {
			return total, fmt.Errorf("flate decode: read error, expected %d bytes, got: %d", rowLen, n)
		}
		decoded, e := processRow(previous, current, predictor, colors, bpc, columns, stride)
		if e != nil {
			return total, e
		}
		if limit >= 0 && int64(len(decoded)) > limit-total {
			return total, ErrDecodeLimitExceeded
		}
		written, e := destination.Write(decoded)
		total += int64(written)
		if e != nil {
			return total, e
		}
		if written != len(decoded) {
			return total, io.ErrShortWrite
		}
		previous, current = current, previous
	}
}
