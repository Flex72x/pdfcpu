package model

import (
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/filter"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

type pageContentCloseFailure struct {
	data  []byte
	cause error
}

func (source pageContentCloseFailure) Size() int64 { return int64(len(source.data)) }

func (source pageContentCloseFailure) Open() (io.ReadCloser, error) {
	return pageContentFaultReader{Reader: bytes.NewReader(source.data), cause: source.cause}, nil
}

type pageContentFaultReader struct {
	*bytes.Reader
	cause error
}

func (reader pageContentFaultReader) Close() error { return reader.cause }

func TestPageContentStatePreservesFailedStreams(t *testing.T) {
	stream := types.StreamDict{Raw: corruptZlibContent(t, []byte("/F1 10 Tf")), FilterPipeline: []types.PDFFilter{{Name: filter.Flate}}}
	table, page := pageContentLimitFixture(stream, "array")
	table.ValidationMode = ValidationRelaxed
	resources := types.Dict{"Font": types.Dict{"F1": types.Name("preserved")}}
	called := false
	err := table.processPageContent(t.Context(), page, resources, 1, func(data *PageContentData) error {
		called = true
		if !errors.Is(data.DecodeError, zlib.ErrChecksum) || len(data.EmptyStreams) != 0 {
			t.Fatalf("failed stream classified empty: %+v", data)
		}
		return nil
	}, true)
	if err != nil || !called {
		t.Fatalf("called=%t, err=%v", called, err)
	}
	if resources.DictEntry("Font")["F1"] == nil {
		t.Fatal("failed stream resources pruned")
	}
}

func TestPageResourcePruningWithMalformedContent(t *testing.T) {
	testCases := []struct {
		name    string
		mode    int
		content string
		wantErr error
		wantAll bool
	}{
		{"relaxed", ValidationRelaxed, "BT /F1 10 Tf (unfinished", nil, true},
		{"strict", ValidationStrict, "BT /F1 10 Tf (unfinished", errStringLiteralCorrupt, true},
		{"readable", ValidationRelaxed, "BT /F1 10 Tf (readable) Tj ET", nil, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			stream := types.StreamDict{Content: []byte(tc.content)}
			table, page := pageContentLimitFixture(stream, "array")
			table.ValidationMode = tc.mode
			fonts := types.Dict{"F1": types.Dict{}, "F2": types.Dict{}}
			resources := types.Dict{"Font": fonts}
			err := table.processPageContent(t.Context(), page, resources, 1, nil, true)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got %v, want %v", err, tc.wantErr)
			}
			_, secondFontPresent := fonts["F2"]
			if fonts["F1"] == nil || secondFontPresent != tc.wantAll {
				t.Fatalf("unexpected resource pruning: %v", fonts)
			}
		})
	}
}

func TestPageResourceLookupPreservesResourcesAfterPartialDecode(t *testing.T) {
	second := []byte("BT /F2 10 Tf (second) Tj ET")
	var buffer bytes.Buffer
	writer := zlib.NewWriter(&buffer)
	if _, err := writer.Write(second); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	truncated := bytes.Clone(buffer.Bytes())
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		raw  []byte
		err  error
	}{
		{"checksum", corruptZlibContent(t, second), zlib.ErrChecksum},
		{"truncated", truncated, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := types.StreamDict{Raw: tc.raw, FilterPipeline: []types.PDFFilter{{Name: filter.Flate}}}
			table, page := pageContentLimitFixture(stream, "array")
			table.ValidationMode = ValidationRelaxed
			table.Table[8] = NewXRefTableEntryGen0(types.StreamDict{Raw: []byte("BT /F1 10 Tf (first) Tj ET")})
			page["Contents"] = types.Array{*types.NewIndirectRef(7, 0), *types.NewIndirectRef(8, 0)}
			fonts := types.Dict{"F1": types.Dict{}, "F2": types.Dict{}}
			resources := types.Dict{"Font": fonts}
			if err := table.consolidateResourcesWithContent(t.Context(), page, resources, 1, true); err != nil {
				t.Fatal(err)
			}
			if len(fonts) != 2 {
				t.Fatalf("incomplete content pruned resources: %v", fonts)
			}
			if content, err := table.ReadPageContent(t.Context(), page, 1); content != nil || !errors.Is(err, tc.err) {
				t.Fatalf("expected %v instead of partial content: %q, %v", tc.err, content, err)
			}
		})
	}
}

func TestPageContentStateDoesNotSuppressSourceFailure(t *testing.T) {
	cause := errors.New("backing close failed")
	source := pageContentCloseFailure{data: corruptZlibContent(t, []byte("q Q")), cause: cause}
	stream := types.StreamDict{Dict: types.NewDict(), FilterPipeline: []types.PDFFilter{{Name: filter.Flate}}}
	if err := stream.SetRawSource(source); err != nil {
		t.Fatal(err)
	}
	table, page := pageContentLimitFixture(stream, "array")
	table.ValidationMode = ValidationRelaxed
	data := PageContentData{EmptyStreams: types.IntSet{}}
	_, err := table.pageContent(t.Context(), page, 1, &data)
	if !errors.Is(err, cause) || !errors.Is(err, types.ErrEncodedStreamSource) {
		t.Fatalf("source failure suppressed: %v", err)
	}
}
