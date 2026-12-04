/*
Copyright 2026 The pdfcpu Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package pdfcpu

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func TestWriteContextRejectsNilContext(t *testing.T) {
	if err := WriteContext(nil, nil); !errors.Is(err, ErrMissingContext) {
		t.Fatalf("got %v, want ErrMissingContext", err)
	}
}

func TestWriteContextReturnsCancellation(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	if err := WriteContext(c, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestWriteIncrementRejectsNilContext(t *testing.T) {
	if err := WriteIncrement(nil, nil); !errors.Is(err, ErrMissingContext) {
		t.Fatalf("got %v, want ErrMissingContext", err)
	}
}

func TestWriteIncrementReturnsCancellation(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	if err := WriteIncrement(c, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestWriteFlatObjectReturnsCancellationBeforeObjectProcessing(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	if err := writeFlatObject(c, nil, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestWriteKidsReturnsCancellationBeforeKidProcessing(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, err := writeKids(
		c,
		&model.Context{},
		types.Array{types.Integer(1)},
		new(int),
		0,
		model.NewPageTreeVisit(),
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestWriteXRefSubsectionReturnsCancellationBeforeEntryProcessing(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	if err := writeXRefSubsection(c, nil, 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestCreateXRefStreamReturnsCancellationBeforeEntryProcessing(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, err := createXRefStream(c, &model.Context{}, 1, 1, 1, []int{0})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func writeMinimalPDFWithXRef(t *testing.T, xrefStream bool) ([]byte, int64, *model.Configuration) {
	t.Helper()
	conf := model.NewDefaultConfiguration()
	conf.WriteObjectStream = xrefStream
	conf.WriteXRefStream = xrefStream
	ctx, err := CreateContextWithXRefTable(conf, types.PaperSize["A4"])
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	ctx.Write.Writer = bufio.NewWriter(&buf)
	if err := WriteContext(t.Context(), ctx); err != nil {
		t.Fatal(err)
	}

	pdf := buf.Bytes()
	marker := []byte("startxref\n")
	i := bytes.LastIndex(pdf, marker)
	if i < 0 {
		t.Fatal("missing startxref")
	}
	line := pdf[i+len(marker):]
	j := bytes.IndexByte(line, '\n')
	if j < 0 {
		t.Fatal("unterminated startxref offset")
	}
	offset, err := strconv.ParseInt(string(line[:j]), 10, 64)
	if err != nil {
		t.Fatalf("parse startxref offset: %v", err)
	}
	if offset < 0 || offset >= int64(len(pdf)) {
		t.Fatalf("startxref offset %d outside PDF length %d", offset, len(pdf))
	}
	return pdf, offset, conf
}

func TestWriteXRefSection(t *testing.T) {
	pdf, offset, conf := writeMinimalPDFWithXRef(t, false)
	if !bytes.HasPrefix(pdf[offset:], []byte("xref\n")) {
		t.Fatalf("startxref offset %d does not point to an xref section", offset)
	}
	readCtx, err := Read(t.Context(), bytes.NewReader(pdf), conf)
	if err != nil {
		t.Fatal(err)
	}
	if readCtx.Read.UsingXRefStreams {
		t.Fatal("xref section output was read as an xref stream")
	}
}

func TestWriteXRefStreamIncludesSelfEntry(t *testing.T) {
	pdf, offset, conf := writeMinimalPDFWithXRef(t, true)

	s := string(pdf[offset:])
	objNr, _, err := model.ParseObjectAttributes(&s)
	if err != nil {
		t.Fatalf("parse xref stream object header: %v", err)
	}

	readCtx, err := Read(t.Context(), bytes.NewReader(pdf), conf)
	if err != nil {
		t.Fatal(err)
	}
	if !readCtx.Read.UsingXRefStreams {
		t.Fatal("xref stream output was read as an xref section")
	}
	entry, found := readCtx.Table[*objNr]
	if !found {
		t.Fatalf("xref stream object %d missing its own xref entry", *objNr)
	}
	if entry.Offset == nil || *entry.Offset != offset {
		t.Fatalf("xref stream object %d offset = %v, want %d", *objNr, entry.Offset, offset)
	}
}

func TestWriteDeepObjectReturnsCancellationBeforeObjectProcessing(t *testing.T) {
	c, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, err := writeDeepObject(c, &model.Context{}, types.IndirectRef{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

// TestWriteContextReplacesExistingDestination verifies direct filename publication.
func TestWriteContextReplacesExistingDestination(t *testing.T) {
	ctx, err := CreateContextWithXRefTable(nil, types.PaperSize["A4"])
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	outFile := filepath.Join(dir, "out.pdf")
	original := []byte("existing output")
	if err := os.WriteFile(outFile, original, 0640); err != nil {
		t.Fatal(err)
	}
	ctx.Write.DirName = dir
	ctx.Write.FileName = filepath.Base(outFile)

	if err := WriteContext(t.Context(), ctx); err != nil {
		t.Fatal(err)
	}
	got, readErr := os.ReadFile(outFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Equal(got, original) || !bytes.HasPrefix(got, []byte("%PDF-")) {
		t.Fatalf("unexpected PDF output prefix: %q", got[:min(len(got), 16)])
	}
	info, statErr := os.Stat(outFile)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if runtime.GOOS != "windows" {
		if got, want := info.Mode().Perm(), os.FileMode(0640); got != want {
			t.Fatalf("output permissions: got %o, want %o", got, want)
		}
	}
}

func TestWriteContextKeepsDestinationOnStreamReadFailure(t *testing.T) {
	ctx, page := inlineTestDocument(t, "q Q")
	dir := t.TempDir()
	ctx.Write.DirName, ctx.Write.FileName = dir, "out.pdf"
	destination := filepath.Join(dir, ctx.Write.FileName)
	original, _, _ := writeMinimalPDFWithXRef(t, false)
	if err := os.WriteFile(destination, original, 0600); err != nil {
		t.Fatal(err)
	}

	backing := filepath.Join(dir, "encoded")
	contents := page.ArrayEntry("Contents")
	reference := contents[0].(types.IndirectRef)
	stream, _, err := ctx.DereferenceStreamDict(reference)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backing, stream.Raw, 0600); err != nil {
		t.Fatal(err)
	}
	source, err := types.NewFileStreamSource(backing)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetRawSource(source); err != nil {
		t.Fatal(err)
	}
	ctx.Table[reference.ObjectNumber.Value()].Object = *stream
	if err := os.Remove(backing); err != nil {
		t.Fatal(err)
	}

	err = WriteContext(t.Context(), ctx)
	if !errors.Is(err, os.ErrNotExist) || !errors.Is(err, types.ErrEncodedStreamSource) {
		t.Fatalf("write failed without preserving the source error: %v", err)
	}
	got, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("original destination was lost: read %d bytes, err %v", len(got), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("staging files left behind: %v, err %v", entries, err)
	}
}

func TestWriteContextReturnsDestinationReplaceFailure(t *testing.T) {
	ctx, err := CreateContextWithXRefTable(nil, types.PaperSize["A4"])
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx.Write.DirName, ctx.Write.FileName = dir, "out.pdf"
	destination := filepath.Join(dir, ctx.Write.FileName)
	if err := os.Mkdir(destination, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "sentinel"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}

	err = WriteContext(t.Context(), ctx)
	var renameErr *os.LinkError
	if !errors.As(err, &renameErr) || renameErr.New != destination {
		t.Fatalf("expected a replacement failure for %s, got %v", destination, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("unexpected staging directory contents: %v, err %v", entries, err)
	}
}

// TestWriteContextRejectsInvalidInput verifies stable write precondition errors.
func TestWriteContextRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name    string
		ctx     *model.Context
		wantErr error
	}{
		{
			name:    "missing context",
			wantErr: ErrMissingPDFContext,
		},
		{
			name:    "missing write context",
			ctx:     &model.Context{},
			wantErr: ErrMissingWriteContext,
		},
		{
			name:    "missing xref table",
			ctx:     &model.Context{Write: model.NewWriteContext("")},
			wantErr: ErrMissingXRefTable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := WriteContext(t.Context(), tt.ctx)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("expected %v, got %v", tt.wantErr, err)
			}
		})
	}
}

// TestWriteIncrementRejectsInvalidInput verifies stable increment precondition errors.
func TestWriteIncrementRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name    string
		ctx     *model.Context
		wantErr error
	}{
		{
			name:    "missing context",
			wantErr: ErrMissingPDFContext,
		},
		{
			name:    "missing write context",
			ctx:     &model.Context{},
			wantErr: ErrMissingWriteContext,
		},
		{
			name:    "missing xref table",
			ctx:     &model.Context{Write: model.NewWriteContext("")},
			wantErr: ErrMissingXRefTable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := WriteIncrement(t.Context(), tt.ctx)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("expected %v, got %v", tt.wantErr, err)
			}
		})
	}
}
