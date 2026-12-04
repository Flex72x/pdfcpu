/*
Copyright 2018 The pdfcpu Authors.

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
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pdfcpu/pdfcpu/internal/contextutil"
	"github.com/pdfcpu/pdfcpu/internal/fileutil"
	"github.com/pdfcpu/pdfcpu/pkg/filter"
	"github.com/pdfcpu/pdfcpu/pkg/log"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func writeObjects(c context.Context, ctx *model.Context) error {
	// Every object that may live in an object stream is written into one: a
	// document with hundreds of thousands of small dictionaries (CAD layers,
	// structure elements) is several times smaller this way and far cheaper
	// for the next reader to parse.
	ctx.Write.WriteToObjectStream = true

	// Write root object(aka the document catalog) and page tree.
	if err := writeRootObject(c, ctx); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Printf("offset after writeRootObject: %d\n", ctx.Write.Offset)
	}

	// Write document information dictionary.
	if err := writeDocumentInfoDict(c, ctx); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Printf("offset after writeInfoObject: %d\n", ctx.Write.Offset)
	}

	// Write offspec additional streams as declared in pdf trailer.
	if err := writeAdditionalStreams(c, ctx); err != nil {
		return err
	}

	// The encryption dictionary shall not be part of an object stream.
	if err := stopObjectStream(ctx); err != nil {
		return err
	}

	return writeEncryptDict(c, ctx)
}

func validateWriteContext(ctx *model.Context) error {
	if ctx == nil {
		return ErrMissingPDFContext
	}
	if ctx.Write == nil {
		return ErrMissingWriteContext
	}
	if ctx.XRefTable == nil {
		return ErrMissingXRefTable
	}
	return nil
}

func createWriteFile(ctx *model.Context) (*os.File, string, error) {
	fileName := filepath.Join(ctx.Write.DirName, ctx.Write.FileName)
	if ctx.Write.FileName == "" {
		return nil, "", errors.New("can't create output: missing file name")
	}
	if log.CLIEnabled() {
		log.CLI.Printf("writing to %s\n", fileName)
	}
	file, err := createStagedFile(fileName)
	if err != nil {
		return nil, "", fmt.Errorf("can't create temporary output for %s: %w", fileName, err)
	}
	ctx.Write.Writer = bufio.NewWriter(file)
	return file, fileName, nil
}

func finishWriteFile(file *os.File, fileName string, writeErr error) error {
	return finishStagedFile(fileName, file, writeErr, nil, fileutil.ReplaceFile, os.Remove)
}

func runWritePhase(c context.Context, write func() error) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	return write()
}

// WriteContext generates a PDF file for the cross reference table contained in Context and supports cancellation.
func WriteContext(c context.Context, ctx *model.Context) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := validateWriteContext(ctx); err != nil {
		return err
	}
	return writeContext(c, ctx)
}

func writeContext(c context.Context, ctx *model.Context) (err error) {
	// Create a writer for dirname and filename if not already supplied.
	if ctx.Write.Writer == nil {
		file, fileName, createErr := createWriteFile(ctx)
		if createErr != nil {
			return createErr
		}
		defer func() {
			err = finishWriteFile(file, fileName, err)
		}()
	}

	if err = runWritePhase(c, func() error { return prepareContextForWriting(ctx) }); err != nil {
		return fmt.Errorf("write PDF: prepare context: %w", err)
	}

	// if exists metadata, update from info dict
	// else if v2 create from scratch
	// else nothing just write info dict

	// We support PDF Collections (since V1.7) for file attachments
	v := model.V17

	if ctx.XRefTable.PDF20() {
		v = model.V20
	}

	if err = runWritePhase(c, func() error { return writeHeader(ctx.Write, v) }); err != nil {
		return fmt.Errorf("write PDF: header: %w", err)
	}

	// Ensure there is no root version.
	if ctx.RootVersion != nil {
		ctx.RootDict.Delete("Version")
	}

	if log.WriteEnabled() {
		log.Write.Printf("offset after writeHeader: %d\n", ctx.Write.Offset)
	}

	ctx.Write.Full = &model.FullWriteContext{
		Context: c,
		Numbers: make(map[int]int),
		Entries: []model.WrittenXRefEntry{{Generation: types.FreeHeadGeneration}},
	}
	defer func() { ctx.Write.Full = nil }()

	if err := runWritePhase(c, func() error { return writeObjects(c, ctx) }); err != nil {
		return fmt.Errorf("write PDF: objects: %w", err)
	}

	if err = runWritePhase(c, func() error { return writeXRef(c, ctx) }); err != nil {
		return fmt.Errorf("write PDF: xref: %w", err)
	}

	// Write pdf trailer.
	if err = runWritePhase(c, func() error { return writeTrailer(ctx.Write) }); err != nil {
		return fmt.Errorf("write PDF: trailer: %w", err)
	}

	if err = runWritePhase(c, func() error { return setFileSizeOfWrittenFile(ctx.Write) }); err != nil {
		return fmt.Errorf("write PDF: file size: %w", err)
	}

	if err = contextutil.Check(c); err != nil {
		return err
	}
	if ctx.Read != nil {
		ctx.Write.BinaryImageSize = ctx.Read.BinaryImageSize
		ctx.Write.BinaryFontSize = ctx.Read.BinaryFontSize
		logWriteStats(ctx)
	}

	return nil
}

// WriteIncrement writes a PDF increment and supports cancellation.
func WriteIncrement(c context.Context, ctx *model.Context) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := validateWriteContext(ctx); err != nil {
		return err
	}

	// Write all modified objects that are part of this increment.
	for _, i := range ctx.Write.ObjNrs {
		if err := writeFlatObject(c, ctx, i); err != nil {
			return err
		}
	}

	if err := writeXRef(c, ctx); err != nil {
		return err
	}

	return runWritePhase(c, func() error { return writeTrailer(ctx.Write) })
}

func prepareContextForWriting(ctx *model.Context) error {
	if err := ensureInfoDictAndFileID(ctx); err != nil {
		return err
	}

	if len(ctx.Signatures) > 0 {
		if log.CLIEnabled() {
			log.CLI.Println("*** This operation invalidates all signatures ***")
		}
	}

	if err := handleEncryption(ctx); err != nil {
		return fmt.Errorf("encryption: %w", err)
	}
	return nil
}

func writeAdditionalStreams(c context.Context, ctx *model.Context) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if ctx.AdditionalStreams == nil {
		return nil
	}

	if _, _, err := writeDeepObject(c, ctx, ctx.AdditionalStreams); err != nil {
		return err
	}

	return nil
}

func ensureFileID(ctx *model.Context) error {
	fid, err := fileID(ctx)
	if err != nil {
		return err
	}

	if ctx.ID == nil {
		// Ensure ctx.ID
		ctx.ID = types.Array{fid, fid}
		return nil
	}

	// Update ctx.ID
	a := ctx.ID
	if len(a) != 2 {
		return errors.New("id must be an array with 2 elements")
	}

	a[1] = fid

	return nil
}

func ensureInfoDictAndFileID(ctx *model.Context) error {
	if ctx.XRefTable.Version() < model.V20 {
		if err := ensureInfoDict(ctx); err != nil {
			return err
		}
	}

	return ensureFileID(ctx)
}

// Write root entry to disk.
func writeRootEntry(c context.Context, ctx *model.Context, d types.Dict, dictName, entryName string, statsAttr int) error {
	o, err := writeEntry(c, ctx, d, dictName, entryName)
	if err != nil {
		return err
	}

	if o != nil {
		ctx.Stats.AddRootAttr(statsAttr)
	}

	return nil
}

// Write page tree.
func writePages(c context.Context, ctx *model.Context, rootDict types.Dict) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	// Page tree root (the top "Pages" dict) must be indirect reference.
	indRef := rootDict.IndirectRefEntry("Pages")
	if indRef == nil {
		return errors.New("missing indirect obj for pages dict")
	}

	// Write page tree.
	p := 0
	_, _, err := writePagesDict(c, ctx, indRef, &p)
	return err
}

func writeRootAttrsBatch1(c context.Context, ctx *model.Context, d types.Dict, dictName string) error {
	for _, e := range []struct {
		entryName string
		statsAttr int
	}{
		{"Extensions", model.RootExtensions},
		{"PageLabels", model.RootPageLabels},
		{"Names", model.RootNames},
		{"Dests", model.RootDests},
		{"ViewerPreferences", model.RootViewerPrefs},
		{"PageLayout", model.RootPageLayout},
		{"PageMode", model.RootPageMode},
		{"Outlines", model.RootOutlines},
		{"Threads", model.RootThreads},
		{"OpenAction", model.RootOpenAction},
		{"AA", model.RootAA},
		{"URI", model.RootURI},
		{"AcroForm", model.RootAcroForm},
		{"Metadata", model.RootMetadata},
	} {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if err := writeRootEntry(c, ctx, d, dictName, e.entryName, e.statsAttr); err != nil {
			return err
		}
	}

	return nil
}

func writeRootAttrsBatch2(c context.Context, ctx *model.Context, d types.Dict, dictName string) error {
	for _, e := range []struct {
		entryName string
		statsAttr int
	}{
		{"MarkInfo", model.RootMarkInfo},
		{"Lang", model.RootLang},
		{"SpiderInfo", model.RootSpiderInfo},
		{"OutputIntents", model.RootOutputIntents},
		{"PieceInfo", model.RootPieceInfo},
		{"OCProperties", model.RootOCProperties},
		{"Perms", model.RootPerms},
		{"Legal", model.RootLegal},
		{"Requirements", model.RootRequirements},
		{"Collection", model.RootCollection},
		{"NeedsRendering", model.RootNeedsRendering},
		{"DSS", model.RootDSS},
		{"AF", model.RootAF},
		{"DPartRoot", model.RootDPartRoot},
	} {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if err := writeRootEntry(c, ctx, d, dictName, e.entryName, e.statsAttr); err != nil {
			return err
		}
	}

	// Preserve remaining catalog references, including developer extensions.
	// Already written objects are skipped, preserving the specialized page-tree output.
	return writeDirectDict(c, ctx, d)
}

func writeRootObject(c context.Context, ctx *model.Context) error {
	// => 7.7.2 Document Catalog

	xRefTable := ctx.XRefTable
	catalog := *xRefTable.Root
	objNumber := int(catalog.ObjectNumber)
	genNumber := int(catalog.GenerationNumber)

	if log.WriteEnabled() {
		log.Write.Printf("*** writeRootObject: begin offset=%d *** %s\n", ctx.Write.Offset, catalog)
	}

	// Ensure corresponding and accurate name tree object graphs.
	if !ctx.ApplyReducedFeatureSet() {
		if err := ctx.BindNameTrees(); err != nil {
			return fmt.Errorf("write root: bind name trees: %w", err)
		}
	}

	d, err := xRefTable.DereferenceDict(catalog)
	if err != nil {
		return err
	}

	if d == nil {
		return fmt.Errorf("unable to dereference root dict")
	}

	dictName := "rootDict"

	if ctx.ApplyReducedFeatureSet() {
		log.Write.Println("writeRootObject - reducedFeatureSet:exclude complex entries.")
		d.Delete("Names")
		d.Delete("Dests")
		d.Delete("Outlines")
		d.Delete("OpenAction")
		d.Delete("StructTreeRoot")
		d.Delete("OCProperties")
	}

	if err = writeDictObject(c, ctx, objNumber, genNumber, d); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Printf("writeRootObject: %s\n", d)
		log.Write.Printf("writeRootObject: new offset after rootDict = %d\n", ctx.Write.Offset)
	}

	if err = writeRootEntry(c, ctx, d, dictName, "Version", model.RootVersion); err != nil {
		return err
	}

	if err = writePages(c, ctx, d); err != nil {
		return err
	}

	if err := writeRootAttrsBatch1(c, ctx, d, dictName); err != nil {
		return err
	}

	if err = writeRootEntry(c, ctx, d, dictName, "StructTreeRoot", model.RootStructTreeRoot); err != nil {
		return err
	}

	if err := writeRootAttrsBatch2(c, ctx, d, dictName); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Printf("*** writeRootObject: end offset=%d ***\n", ctx.Write.Offset)
	}

	return nil
}

func writeTrailerDict(ctx *model.Context) error {
	if log.WriteEnabled() {
		log.Write.Printf("writeTrailerDict begin\n")
	}

	w := ctx.Write

	if _, err := w.WriteString("trailer"); err != nil {
		return err
	}

	if err := w.WriteEol(); err != nil {
		return err
	}

	d := types.NewDict()
	d.Insert("Size", types.Integer(writtenSize(ctx)))
	setTrailerEntries(ctx, d)
	text, err := writePDFString(ctx, d)
	if err != nil {
		return err
	}
	if _, err := w.WriteString(text); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Printf("writeTrailerDict end\n")
	}

	return nil
}

func setTrailerEntries(ctx *model.Context, d types.Dict) {
	d.Insert("Root", *ctx.Root)
	if ctx.Info != nil {
		d.Insert("Info", *ctx.Info)
	}
	if ctx.Encrypt != nil && ctx.EncKey != nil {
		d.Insert("Encrypt", *ctx.Encrypt)
	}
	if ctx.ID != nil {
		d.Insert("ID", ctx.ID)
	}
	if ctx.Write.Increment {
		d.Insert("Prev", types.Integer(*ctx.Write.OffsetPrevXRef))
	}
}

func writeXRefSubsection(c context.Context, ctx *model.Context, start int, size int) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if log.WriteEnabled() {
		log.Write.Printf("writeXRefSubsection: start=%d size=%d\n", start, size)
	}

	w := ctx.Write

	if _, err := w.WriteString(fmt.Sprintf("%d %d%s", start, size, w.Eol)); err != nil {
		return err
	}

	var lines []string

	for i := start; i < start+size; i++ {
		if err := contextutil.Check(c); err != nil {
			return err
		}

		if w.Full != nil {
			entry := w.Full.Entries[i]
			status := 'n'
			if i == 0 {
				status = 'f'
			}
			if _, err := fmt.Fprintf(w, "%010d %05d %c%2s", entry.Offset, entry.Generation, status, w.Eol); err != nil {
				return err
			}
			continue
		}
		entry := ctx.XRefTable.Table[i]

		if entry.Compressed {
			return errors.New("compressed entries present")
		}

		var s string

		if entry.Free {
			s = fmt.Sprintf("%010d %05d f%2s", *entry.Offset, *entry.Generation, w.Eol)
		} else {
			var off int64
			writeOffset, found := ctx.Write.Table[i]
			if found {
				off = writeOffset
			}
			s = fmt.Sprintf("%010d %05d n%2s", off, *entry.Generation, w.Eol)
		}

		lines = append(lines, fmt.Sprintf("%d: %s", i, s))

		if _, err := w.WriteString(s); err != nil {
			return err
		}
	}

	if log.WriteEnabled() {
		log.Write.Printf("\n%s\n", strings.Join(lines, ""))
		log.Write.Printf("writeXRefSubsection: end\n")
	}

	return nil
}

func sortedWritableKeys(c context.Context, ctx *model.Context) ([]int, error) {
	if ctx.Write.Full != nil {
		keys := make([]int, writtenSize(ctx))
		for i := range keys {
			keys[i] = i
		}
		return keys, nil
	}
	var keys []int

	for i := range ctx.Table {
		if err := contextutil.Check(c); err != nil {
			return nil, err
		}
		if ctx.Write.HasWriteOffset(i) {
			keys = append(keys, i)
		}
	}

	sort.Ints(keys)

	return keys, nil
}

// After inserting the last object write the cross reference table to disk.
func writeXRefTable(c context.Context, ctx *model.Context) error {
	keys, err := sortedWritableKeys(c, ctx)
	if err != nil {
		return err
	}

	objCount := len(keys)
	if log.WriteEnabled() {
		log.Write.Printf("xref has %d entries\n", objCount)
	}

	if _, err := ctx.Write.WriteString("xref"); err != nil {
		return err
	}

	if err := ctx.Write.WriteEol(); err != nil {
		return err
	}

	start := keys[0]
	size := 1

	for i := 1; i < len(keys); i++ {
		if err := contextutil.Check(c); err != nil {
			return err
		}

		if keys[i]-keys[i-1] > 1 {

			if err := writeXRefSubsection(c, ctx, start, size); err != nil {
				return err
			}

			start = keys[i]
			size = 1
			continue
		}

		size++
	}

	if err := writeXRefSubsection(c, ctx, start, size); err != nil {
		return err
	}

	if err := writeTrailerDict(ctx); err != nil {
		return err
	}

	if err := ctx.Write.WriteEol(); err != nil {
		return err
	}

	if _, err := ctx.Write.WriteString("startxref"); err != nil {
		return err
	}

	if err := ctx.Write.WriteEol(); err != nil {
		return err
	}

	if _, err := ctx.Write.WriteString(fmt.Sprintf("%d", ctx.Write.Offset)); err != nil {
		return err
	}

	return ctx.Write.WriteEol()
}

// int64ToBuf returns a byte slice with length byteCount representing integer i.
func int64ToBuf(i int64, byteCount int) (buf []byte) {
	j := 0
	var b []byte

	for k := i; k > 0; {
		b = append(b, byte(k&0xff))
		k >>= 8
		j++
	}

	// Swap byte order
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}

	if j < byteCount {
		buf = append(bytes.Repeat([]byte{0}, byteCount-j), b...)
	} else {
		buf = b
	}

	return
}

func createXRefStream(c context.Context, ctx *model.Context, i1, i2, i3 int, objNrs []int) ([]byte, *types.Array, error) {
	if log.WriteEnabled() {
		log.Write.Println("createXRefStream begin")
	}

	xRefTable := ctx.XRefTable

	var (
		buf []byte
		a   types.Array
	)

	objCount := len(objNrs)
	if log.WriteEnabled() {
		log.Write.Printf("createXRefStream: xref has %d entries\n", objCount)
	}

	start := objNrs[0]
	size := 0

	for i := range objNrs {
		if err := contextutil.Check(c); err != nil {
			return nil, nil, err
		}

		j := objNrs[i]
		var s1, s2, s3 []byte
		if ctx.Write.Full != nil {
			entry := ctx.Write.Full.Entries[j]
			typ, offset, gen := int64(1), entry.Offset, int64(entry.Generation)
			if j == 0 {
				typ = 0
			} else if entry.ObjectStream != 0 {
				typ, offset, gen = 2, int64(entry.ObjectStream), int64(entry.ObjectStreamIndex)
			}
			s1, s2, s3 = int64ToBuf(typ, i1), int64ToBuf(offset, i2), int64ToBuf(gen, i3)
		} else {
			entry := xRefTable.Table[j]

			if entry.Free {

				// unused
				if log.WriteEnabled() {
					log.Write.Printf("createXRefStream: unused i=%d nextFreeAt:%d gen:%d\n", j, int(*entry.Offset), int(*entry.Generation))
				}

				s1 = int64ToBuf(0, i1)
				s2 = int64ToBuf(*entry.Offset, i2)
				s3 = int64ToBuf(int64(*entry.Generation), i3)

			} else if entry.Compressed {

				// in use, compressed into object stream
				if log.WriteEnabled() {
					log.Write.Printf("createXRefStream: compressed i=%d at objstr %d[%d]\n", j, int(*entry.ObjectStream), int(*entry.ObjectStreamInd))
				}

				s1 = int64ToBuf(2, i1)
				s2 = int64ToBuf(int64(*entry.ObjectStream), i2)
				s3 = int64ToBuf(int64(*entry.ObjectStreamInd), i3)

			} else {

				off, found := ctx.Write.Table[j]
				if !found {
					return nil, nil, fmt.Errorf("missing write offset for obj #%d", i)
				}

				// in use, uncompressed
				if log.WriteEnabled() {
					log.Write.Printf("createXRefStream: used i=%d offset:%d gen:%d\n", j, int(off), int(*entry.Generation))
				}

				s1 = int64ToBuf(1, i1)
				s2 = int64ToBuf(off, i2)
				s3 = int64ToBuf(int64(*entry.Generation), i3)

			}

		}

		if log.WriteEnabled() {
			log.Write.Printf("createXRefStream: written: %x %x %x \n", s1, s2, s3)
		}

		buf = append(buf, s1...)
		buf = append(buf, s2...)
		buf = append(buf, s3...)

		if i > 0 && (objNrs[i]-objNrs[i-1] > 1) {

			a = append(a, types.Integer(start))
			a = append(a, types.Integer(size))

			start = objNrs[i]
			size = 1
			continue
		}

		size++
	}

	a = append(a, types.Integer(start))
	a = append(a, types.Integer(size))

	if log.WriteEnabled() {
		log.Write.Println("createXRefStream end")
	}

	return buf, &a, nil
}

// NewXRefStreamDict creates a new PDFXRefStreamDict object.
func newXRefStreamDict(ctx *model.Context) *types.XRefStreamDict {
	sd := types.StreamDict{Dict: types.NewDict()}
	sd.Insert("Type", types.Name("XRef"))
	sd.Insert("Filter", types.Name(filter.Flate))
	sd.FilterPipeline = []types.PDFFilter{{Name: filter.Flate, DecodeParms: nil}}
	setTrailerEntries(ctx, sd.Dict)
	return &types.XRefStreamDict{StreamDict: sd}
}

func writeXRefStream(c context.Context, ctx *model.Context) error {
	if log.WriteEnabled() {
		log.Write.Println("writeXRefStream begin")
	}

	xRefStreamDict := newXRefStreamDict(ctx)
	var objNumber int
	if ctx.Write.Full != nil {
		objNumber = appendWrittenEntry(ctx.Write, 0)
	} else {
		entry := model.NewXRefTableEntryGen0(*xRefStreamDict)
		var err error
		objNumber, err = ctx.InsertAndUseRecycled(*entry)
		if err != nil {
			return err
		}
	}
	xRefStreamDict.Insert("Size", types.Integer(writtenSize(ctx)))

	// Include the xref stream itself in the cross-reference data.
	offset := ctx.Write.Offset
	recordWrittenOffset(ctx.Write, objNumber)
	objNrs, err := sortedWritableKeys(c, ctx)
	if err != nil {
		return err
	}

	i2Base := int64(writtenSize(ctx))
	if offset > i2Base {
		i2Base = offset
	}

	i1 := 1 // 0, 1 or 2 always fit into 1 byte.

	i2 := func(i int64) (byteCount int) {
		for i > 0 {
			i >>= 8
			byteCount++
		}
		return byteCount
	}(i2Base)

	i3 := 2 // scale for max objectstream index <= 0x ff ff

	wArr := types.Array{types.Integer(i1), types.Integer(i2), types.Integer(i3)}
	xRefStreamDict.Insert("W", wArr)

	// Generate xRefStreamDict data = xref entries -> xRefStreamDict.Content
	content, indArr, err := createXRefStream(c, ctx, i1, i2, i3, objNrs)
	if err != nil {
		return err
	}

	xRefStreamDict.Content = content
	xRefStreamDict.Insert("Index", *indArr)

	// Encode xRefStreamDict.Content -> xRefStreamDict.Raw
	if err = xRefStreamDict.StreamDict.Encode(); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Printf("writeXRefStream: xRefStreamDict: %s\n", xRefStreamDict)
	}

	if err = writeOutputStream(ctx, objNumber, 0, xRefStreamDict.StreamDict); err != nil {
		return err
	}

	w := ctx.Write

	if _, err = w.WriteString("startxref"); err != nil {
		return err
	}

	if err = w.WriteEol(); err != nil {
		return err
	}

	if _, err = w.WriteString(fmt.Sprintf("%d", offset)); err != nil {
		return err
	}

	if err = w.WriteEol(); err != nil {
		return err
	}

	if log.WriteEnabled() {
		log.Write.Println("writeXRefStream end")
	}

	return nil
}

func writeEncryptDict(c context.Context, ctx *model.Context) error {
	// Bail out unless we really have to write encrypted.
	if ctx.Encrypt == nil || ctx.EncKey == nil {
		return nil
	}

	indRef := *ctx.Encrypt
	objNumber := int(indRef.ObjectNumber)
	genNumber := int(indRef.GenerationNumber)

	d, err := ctx.EncryptDict()
	if err != nil {
		return fmt.Errorf(
			"encryption dictionary obj#%d: dereference: %w",
			objNumber,
			classifyEncryptionDictionaryError(err),
		)
	}
	if d == nil {
		return fmt.Errorf("encryption dictionary obj#%d: %w", objNumber, ErrMalformedEncryption)
	}

	text, err := writePDFString(ctx, d)
	if err != nil {
		return fmt.Errorf("encryption dictionary obj#%d: serialize: %w", objNumber, err)
	}
	if err := writeObject(ctx, objNumber, genNumber, text); err != nil {
		return fmt.Errorf("encryption dictionary obj#%d: write: %w", objNumber, err)
	}
	// Bootstrap integers can be indirect. Serialize their targets outside
	// object streams so readers can obtain the key before decrypting streams.
	if ctx.Write.Full != nil {
		if err := writeDirectDict(c, ctx, d); err != nil {
			return fmt.Errorf("encryption dictionary obj#%d: write references: %w", objNumber, err)
		}
	}
	return nil
}

func setupEncryption(ctx *model.Context) error {
	var err error

	if ok := validateAlgorithm(ctx); !ok {
		return fmt.Errorf("%w: algorithm configuration (PDF 2.0 requires AES-256)", ErrUnsupportedEncryptionFeature)
	}

	d := newEncryptDict(
		ctx.PDF20(),
		ctx.EncryptUsingAES,
		ctx.EncryptKeyLength,
		int16(ctx.Permissions),
	)

	if ctx.E, err = supportedEncryption(ctx, d); err != nil {
		return fmt.Errorf("build encryption dictionary: %w", err)
	}

	if len(ctx.ID) == 0 {
		return fmt.Errorf("encryption ID: %w", errMissingTrailerID)
	}

	if ctx.E.ID, err = ctx.IDFirstElement(); err != nil {
		return fmt.Errorf("encryption ID: %w", err)
	}

	if err = calcOAndU(ctx, d); err != nil {
		return fmt.Errorf("password entries: %w", err)
	}

	if err = writePermissions(ctx, d); err != nil {
		return fmt.Errorf("permissions entry: %w", err)
	}

	xRefTableEntry := model.NewXRefTableEntryGen0(d)

	// Reuse free objects (including recycled objects from this run).
	objNumber, err := ctx.InsertAndUseRecycled(*xRefTableEntry)
	if err != nil {
		return fmt.Errorf("insert encryption dictionary: %w", err)
	}

	ctx.Encrypt = types.NewIndirectRef(objNumber, 0)

	return nil
}

func updateEncryption(ctx *model.Context) error {
	if ctx.Encrypt == nil {
		return ErrNotEncrypted
	}

	d, err := ctx.EncryptDict()
	if err != nil {
		return fmt.Errorf(
			"encryption dictionary obj#%d: dereference: %w",
			ctx.Encrypt.ObjectNumber.Value(),
			classifyEncryptionDictionaryError(err),
		)
	}
	if d == nil {
		return fmt.Errorf("encryption dictionary obj#%d: %w", ctx.Encrypt.ObjectNumber.Value(), ErrMalformedEncryption)
	}

	if ctx.Cmd == model.SETPERMISSIONS {
		//fmt.Printf("updating permissions to: %v\n", ctx.UserAccessPermissions)
		ctx.E.P = int(ctx.Permissions)
		d.Update("P", types.Integer(ctx.E.P))
		// and moving on, U is dependent on P
	}

	// ctx.Cmd == CHANGEUPW or CHANGE OPW

	if ctx.UserPWNew != nil {
		//fmt.Printf("change upw from <%s> to <%s>\n", ctx.UserPW, *ctx.UserPWNew)
		ctx.UserPW = *ctx.UserPWNew
	}

	if ctx.OwnerPWNew != nil {
		//fmt.Printf("change opw from <%s> to <%s>\n", ctx.OwnerPW, *ctx.OwnerPWNew)
		ctx.OwnerPW = *ctx.OwnerPWNew
	}

	if ctx.E.R == 5 || ctx.E.R == 6 {

		if err = calcOAndU(ctx, d); err != nil {
			return fmt.Errorf("password entries: %w", err)
		}

		// Calc Perms for rev 5, 6.
		if err := writePermissions(ctx, d); err != nil {
			return fmt.Errorf("permissions entry: %w", err)
		}
		return nil
	}

	//fmt.Printf("opw before: length:%d <%s>\n", len(ctx.E.O), ctx.E.O)
	if ctx.E.O, err = o(ctx); err != nil {
		return fmt.Errorf("owner password entry: %w", err)
	}
	//fmt.Printf("opw after: length:%d <%s> %0X\n", len(ctx.E.O), ctx.E.O, ctx.E.O)
	d.Update("O", types.HexLiteral(hex.EncodeToString(ctx.E.O)))

	//fmt.Printf("upw before: length:%d <%s>\n", len(ctx.E.U), ctx.E.U)
	if ctx.E.U, ctx.EncKey, err = u(ctx); err != nil {
		return fmt.Errorf("user password entry: %w", err)
	}
	//fmt.Printf("upw after: length:%d <%s> %0X\n", len(ctx.E.U), ctx.E.U, ctx.E.U)
	//fmt.Printf("encKey = %0X\n", ctx.EncKey)
	d.Update("U", types.HexLiteral(hex.EncodeToString(ctx.E.U)))

	return nil
}

func encryptInfo(ctx *model.Context) {
	if log.CLIEnabled() {
		alg := "RC4"
		if ctx.EncryptUsingAES {
			alg = "AES"
		}
		log.CLI.Printf("using %s-%d\n", alg, ctx.EncryptKeyLength)
	}
}

func removeEncryptionWarning(ctx *model.Context) {
	if log.CLIEnabled() {
		s := "no encryption to remove..."
		if ctx.EncKey != nil {
			s = "removing encryption..."
		}
		log.CLI.Println(s)
	}
}
func handleEncryption(ctx *model.Context) error {
	switch ctx.Cmd {

	case model.ENCRYPT:
		if err := setupEncryption(ctx); err != nil {
			return fmt.Errorf("setup encryption: %w", err)
		}
		encryptInfo(ctx)

	case model.DECRYPT:
		ctx.EncKey = nil

	case model.SETPERMISSIONS:
		if err := updateEncryption(ctx); err != nil {
			return fmt.Errorf("update encryption: %w", err)
		}

	default:
		if ctx.RemoveEncryption && ctx.Cmd.AllowRemoveEncryption() {
			removeEncryptionWarning(ctx)
			ctx.EncKey = nil
		} else if ctx.UserPWNew != nil || ctx.OwnerPWNew != nil {
			if err := updateEncryption(ctx); err != nil {
				return fmt.Errorf("update encryption: %w", err)
			}
		}
	}

	// Write xref stream only if using xref streams.
	if ctx.Encrypt != nil && ctx.EncKey != nil && !ctx.Read.UsingXRefStreams {
		ctx.WriteObjectStream = false
		ctx.WriteXRefStream = false
	}

	return nil
}

func writeXRef(c context.Context, ctx *model.Context) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if ctx.Write.Full != nil {
		// Root and Encrypt are already written. Info may have been omitted
		// by the object writer, for example in a PDF 2.0 document.
		if ctx.Info != nil {
			writtenReference(ctx, *ctx.Info)
		}
		if err := writeUnresolvedReferences(c, ctx); err != nil {
			return err
		}
	}
	if ctx.WriteXRefStream {
		// Write cross reference stream and generate objectstreams.
		return writeXRefStream(c, ctx)
	}

	// Write cross reference table section.
	return writeXRefTable(c, ctx)
}

func setFileSizeOfWrittenFile(w *model.WriteContext) error {
	if err := w.Flush(); err != nil {
		return err
	}

	// If writing is Writer based then f is nil.
	if w.Fp == nil {
		return nil
	}

	fileInfo, err := w.Fp.Stat()
	if err != nil {
		return err
	}

	w.FileSize = fileInfo.Size()

	return nil
}
