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
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/pdfcpu/pdfcpu/internal/contextutil"
	"github.com/pdfcpu/pdfcpu/pkg/log"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

const (

	// ObjectStreamMaxObjects limits the number of objects within an object stream written.
	ObjectStreamMaxObjects = 100
)

func writeCommentLine(w *model.WriteContext, comment string) (int, error) {
	return fmt.Fprintf(w, "%%%s%s", comment, w.Eol)
}

func writeHeader(w *model.WriteContext, v model.Version) error {
	i, err := writeCommentLine(w, "PDF-"+v.String())
	if err != nil {
		return err
	}

	j, err := writeCommentLine(w, "\xe2\xe3\xcf\xD3")
	if err != nil {
		return err
	}

	w.Offset += int64(i + j)

	return nil
}

func writeTrailer(w *model.WriteContext) error {
	_, err := w.WriteString("%%EOF" + w.Eol)
	return err
}

func objectHeader(objNr, genNr int, eol string) string {
	return fmt.Sprintf("%d %d obj%s", objNr, genNr, eol)
}

func writeObjectHeader(w *model.WriteContext, objNr, genNr int) (int, error) {
	return w.WriteString(objectHeader(objNr, genNr, w.Eol))
}

func writeObjectTrailer(w *model.WriteContext) (int, error) {
	return fmt.Fprintf(w, "%sendobj%s", w.Eol, w.Eol)
}

func stopObjectStream(ctx *model.Context) error {
	w := ctx.Write
	w.WriteToObjectStream = false
	if w.Full.ObjectStreamNumber == 0 {
		return nil
	}

	osd := w.Full.ObjectStream
	osd.Finalize()
	if err := osd.StreamDict.Encode(); err != nil {
		return err
	}
	osd.Content = nil
	osd.Insert("First", types.Integer(osd.FirstObjOffset))
	osd.Insert("N", types.Integer(osd.ObjCount))
	if err := writeOutputStream(ctx, w.Full.ObjectStreamNumber, 0, osd.StreamDict); err != nil {
		return err
	}
	w.Full.ObjectStreamNumber = 0
	w.Full.ObjectStream = types.ObjectStreamDict{}
	return nil
}

func addObjectStreamObject(ctx *model.Context, osd types.ObjectStreamDict, objNumber int, obj types.Object) (types.ObjectStreamDict, error) {
	offset := len(osd.Content)
	if osd.ObjCount > 0 {
		osd.Prolog = append(osd.Prolog, ' ')
	}
	osd.Prolog = strconv.AppendInt(osd.Prolog, int64(objNumber), 10)
	osd.Prolog = append(osd.Prolog, ' ')
	osd.Prolog = strconv.AppendInt(osd.Prolog, int64(offset), 10)

	var err error
	osd.Content, err = appendPDFObject(ctx, osd.Content, obj)
	if err != nil {
		return osd, err
	}
	osd.ObjCount++
	return osd, nil
}

func writeToObjectStream(ctx *model.Context, source, gen int, obj types.Object) (bool, error) {
	w := ctx.Write
	if w.Full == nil || !ctx.WriteXRefStream || !ctx.WriteObjectStream || !w.WriteToObjectStream || gen != 0 {
		return false, nil
	}
	if w.Full.ObjectStreamNumber == 0 {
		w.Full.ObjectStreamNumber = appendWrittenEntry(w, 0)
		w.Full.ObjectStream = *types.NewObjectStreamDict()
	}
	n := writtenNumber(ctx, source)
	i := w.Full.ObjectStream.ObjCount
	osd, err := addObjectStreamObject(ctx, w.Full.ObjectStream, n, obj)
	if err != nil {
		return false, err
	}
	w.Full.Entries[n].ObjectStream = w.Full.ObjectStreamNumber
	w.Full.Entries[n].ObjectStreamIndex = i
	w.SetWriteOffset(source)
	w.Full.ObjectStream = osd
	if osd.ObjCount == ObjectStreamMaxObjects {
		if err := stopObjectStream(ctx); err != nil {
			return false, err
		}
		w.WriteToObjectStream = true
	}
	return true, nil
}

func writeObject(ctx *model.Context, objNumber, genNumber int, s string) error {
	if log.WriteEnabled() {
		log.Write.Printf("writeObject begin, obj#:%d gen#:%d <%s>\n", objNumber, genNumber, s)
	}

	w := ctx.Write
	if w.Full == nil {
		if entry, ok := ctx.FindTableEntry(objNumber, genNumber); ok {
			entry.Compressed = false
		}
	} else {
		w.SetWriteOffset(objNumber)
	}
	return writeNumberedObject(w, writtenNumber(ctx, objNumber), genNumber, s)
}

func writeNumberedObject(w *model.WriteContext, objNumber, genNumber int, s string) error {
	recordWrittenOffset(w, objNumber)

	written, err := writeObjectHeader(w, objNumber, genNumber)
	if err != nil {
		return err
	}

	// Note: Lines that are not part of stream object data are limited to no more than 255 characters.
	i, err := w.WriteString(s)
	if err != nil {
		return err
	}

	j, err := writeObjectTrailer(w)
	if err != nil {
		return err
	}

	// Write-offset for next object.
	w.Offset += int64(written + i + j)

	if log.WriteEnabled() {
		log.Write.Printf("writeObject end, %d bytes written\n", written+i+j)
	}

	return nil
}

func writePDFNullObject(ctx *model.Context, objNumber, genNumber int) error {
	return writeObject(ctx, objNumber, genNumber, "null")
}

func writeBooleanObject(ctx *model.Context, objNumber, genNumber int, boolean types.Boolean) error {
	ok, err := writeToObjectStream(ctx, objNumber, genNumber, boolean)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	return writeObject(ctx, objNumber, genNumber, boolean.PDFString())
}

func writeNameObject(ctx *model.Context, objNumber, genNumber int, name types.Name) error {
	ok, err := writeToObjectStream(ctx, objNumber, genNumber, name)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	return writeObject(ctx, objNumber, genNumber, name.PDFString())
}

func writeStringLiteralObject(ctx *model.Context, objNumber, genNumber int, sl types.StringLiteral) error {
	ok, err := writeToObjectStream(ctx, objNumber, genNumber, sl)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	encrypted, err := stringsEncrypted(ctx)
	if err != nil {
		return err
	}
	if encrypted {
		sl1, err := encryptStringLiteral(sl, writtenNumber(ctx, objNumber), genNumber, ctx.EncKey, ctx.AES4Strings, ctx.E.R)
		if err != nil {
			return err
		}

		sl = *sl1
	}

	return writeObject(ctx, objNumber, genNumber, sl.PDFString())
}

func writeHexLiteralObject(ctx *model.Context, objNumber, genNumber int, hl types.HexLiteral) error {
	ok, err := writeToObjectStream(ctx, objNumber, genNumber, hl)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	encrypted, err := stringsEncrypted(ctx)
	if err != nil {
		return err
	}
	if encrypted {
		hl1, err := encryptHexLiteral(hl, writtenNumber(ctx, objNumber), genNumber, ctx.EncKey, ctx.AES4Strings, ctx.E.R)
		if err != nil {
			return err
		}

		hl = *hl1
	}

	return writeObject(ctx, objNumber, genNumber, hl.PDFString())
}

func writeIntegerObject(ctx *model.Context, objNumber, genNumber int, integer types.Integer) error {
	return writeObject(ctx, objNumber, genNumber, integer.PDFString())
}

func writeFloatObject(ctx *model.Context, objNumber, genNumber int, float types.Float) error {
	ok, err := writeToObjectStream(ctx, objNumber, genNumber, float)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	return writeObject(ctx, objNumber, genNumber, float.PDFString())
}

func sigDict(d types.Dict) bool {
	if v, ok := d["Type"]; ok {
		if name, ok := v.(types.Name); ok && name.String() == "Sig" {
			return true
		}
	}

	_, hasContents := d["Contents"]
	_, hasByteRange := d["ByteRange"]

	if hasContents && hasByteRange {
		return true
	}

	return false
}

func sigDictPDFString(ctx *model.Context, d types.Dict, objNr, genNr int) (string, error) {
	for key, o := range d {
		if _, ok := o.(types.IndirectRef); ok {
			return "", fmt.Errorf("signature dict entry %s: value must be direct", key)
		}
	}

	// worst case [0 0000000000 0000000000 0000000000]
	byteRangePDFString := fmt.Sprintf("/ByteRange%-36v", d["ByteRange"].PDFString())
	contentsPDFString := fmt.Sprintf("/Contents%s", d["Contents"].PDFString())

	header := objectHeader(objNr, genNr, ctx.Write.Eol)
	i := ctx.Write.Offset + int64(len(header)+2)
	ctx.Write.OffsetSigByteRange = i + int64(len("/ByteRange"))
	ctx.Write.OffsetSigContents = i + int64(len(byteRangePDFString)+len("/Contents"))

	s := []string{}
	s = append(s, "<<")
	s = append(s, byteRangePDFString)
	s = append(s, contentsPDFString)
	s = append(s, fmt.Sprintf("/Type%s", d["Type"].PDFString()))
	s = append(s, fmt.Sprintf("/Filter%s", d["Filter"].PDFString()))
	s = append(s, fmt.Sprintf("/SubFilter%s", d["SubFilter"].PDFString()))

	subFilter := d.NameEntry("SubFilter")
	if subFilter == nil {
		return "", fmt.Errorf("signature dict: missing or invalid direct SubFilter")
	}
	if *subFilter != "ETSI.RFC3161" {
		if d["M"] != nil {
			s = append(s, fmt.Sprintf("/M%s", d["M"].PDFString()))
		}
		if d["Name"] != nil {
			s = append(s, fmt.Sprintf("/Name%s", d["Name"].PDFString()))
		}
		if d["ContactInfo"] != nil {
			s = append(s, fmt.Sprintf("/ContactInfo%s", d["ContactInfo"].PDFString()))
		}
		if d["Location"] != nil {
			s = append(s, fmt.Sprintf("/Location%s", d["Location"].PDFString()))
		}
		if d["Reason"] != nil {
			s = append(s, fmt.Sprintf("/Reason%s", d["Reason"].PDFString()))
		}
		// TODO Reference
		// TODO Changes
		// TODO Prop_Build
		// TODO Prop_AuthTime
		// TODO Prop_AuthType
	}

	s = append(s, ">>")
	return strings.Join(s, ""), nil
}

func writeDictObject(c context.Context, ctx *model.Context, objNr, genNr int, d types.Dict) error {
	ok, err := writeToObjectStream(ctx, objNr, genNr, d)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	encrypted, err := stringsEncrypted(ctx)
	if err != nil {
		return err
	}
	if encrypted {
		if ctx.Write.Full != nil {
			d = d.Clone().(types.Dict)
		}
		_, err := encryptDeepObject(c, d, writtenNumber(ctx, objNr), genNr, ctx.EncKey, ctx.AES4Strings, ctx.E.R)
		if err != nil {
			return err
		}
	}

	var s string
	if sigDict(d) {
		s, err = sigDictPDFString(ctx, d, writtenNumber(ctx, objNr), genNr)
		if err != nil {
			return err
		}
	} else if s, err = writePDFString(ctx, d); err != nil {
		return err
	}

	return writeObject(ctx, objNr, genNr, s)
}

func writeArrayObject(c context.Context, ctx *model.Context, objNumber, genNumber int, a types.Array) error {
	ok, err := writeToObjectStream(ctx, objNumber, genNumber, a)
	if err != nil {
		return err
	}

	if ok {
		return nil
	}

	encrypted, err := stringsEncrypted(ctx)
	if err != nil {
		return err
	}
	if encrypted {
		if ctx.Write.Full != nil {
			a = a.Clone().(types.Array)
		}
		if _, err := encryptDeepObject(c, a, writtenNumber(ctx, objNumber), genNumber, ctx.EncKey, ctx.AES4Strings, ctx.E.R); err != nil {
			return err
		}
	}

	s, err := writePDFString(ctx, a)
	if err != nil {
		return err
	}
	return writeObject(ctx, objNumber, genNumber, s)
}

func writeStream(w *model.WriteContext, sd types.StreamDict) (int64, error) {
	b, err := fmt.Fprintf(w, "%sstream%s", w.Eol, w.Eol)
	if err != nil {
		return 0, fmt.Errorf("failed to write raw content: %w", err)
	}

	c, err := sd.WriteRawTo(w)
	if err != nil {
		return 0, fmt.Errorf("failed to write raw content: %w", err)
	}
	if c != *sd.StreamLength {
		return 0, fmt.Errorf("failed to write raw content: %d bytes written - streamlength:%d", c, *sd.StreamLength)
	}

	e, err := fmt.Fprintf(w, "%sendstream", w.Eol)
	if err != nil {
		return 0, fmt.Errorf("failed to write raw content: %w", err)
	}

	written := int64(b+e) + *sd.StreamLength

	return written, nil
}

func handleIndirectLength(ctx *model.Context, ir *types.IndirectRef) error {
	objNr := int(ir.ObjectNumber)
	genNr := int(ir.GenerationNumber)

	if ctx.Write.HasWriteOffset(objNr) {
		if log.WriteEnabled() {
			log.Write.Printf("*** handleIndirectLength: object #%d already written offset=%d ***\n", objNr, ctx.Write.Offset)
		}
	} else {
		length, err := ctx.DereferenceInteger(*ir)
		if err != nil || length == nil {
			return err
		}
		if err = writeIntegerObject(ctx, objNr, genNr, *length); err != nil {
			return err
		}
	}

	return nil
}

func writeStreamObject(ctx *model.Context, objNr, genNr int, sd types.StreamDict, pdfString string) (int, int64, int, error) {
	h, err := writeObjectHeader(ctx.Write, objNr, genNr)
	if err != nil {
		return 0, 0, 0, err
	}

	// Note: Lines that are not part of stream object data are limited to no more than 255 characters.
	if _, err = ctx.Write.WriteString(pdfString); err != nil {
		return 0, 0, 0, err
	}

	b, err := writeStream(ctx.Write, sd)
	if err != nil {
		return 0, 0, 0, err
	}

	t, err := writeObjectTrailer(ctx.Write)
	if err != nil {
		return 0, 0, 0, err
	}

	return h, b, t, nil
}

func writeStreamDictObject(ctx *model.Context, objNr, genNr int, sd types.StreamDict) error {
	if log.WriteEnabled() {
		log.Write.Printf("writeStreamDictObject begin: object #%d\n%v", objNr, sd)
	}

	var inObjStream bool

	if ctx.Write.WriteToObjectStream {
		inObjStream = true
		ctx.Write.WriteToObjectStream = false
	}

	// Sometimes a streamDicts length is a reference.
	if ir := sd.IndirectRefEntry("Length"); ir != nil && (ctx.Write.Full == nil || sourceReferenceExists(ctx, *ir)) {
		if err := handleIndirectLength(ctx, ir); err != nil {
			return err
		}
	}

	if ctx.Write.Full != nil {
		ctx.Write.SetWriteOffset(objNr)
	}
	if err := writeOutputStream(ctx, writtenNumber(ctx, objNr), genNr, sd); err != nil {
		return err
	}
	if inObjStream {
		ctx.Write.WriteToObjectStream = true
	}
	return nil
}

func writeOutputStream(ctx *model.Context, objNr, genNr int, sd types.StreamDict) error {
	var err error

	// Unless the "Identity" crypt filter is used we have to encrypt.
	isXRefStreamDict := sd.Type() != nil && *sd.Type() == "XRef"
	if ctx.EncKey != nil && !isXRefStreamDict {
		encrypted, aes, err := streamCryptMethod(ctx, &sd)
		if err != nil {
			return err
		}
		if encrypted {
			if sd.RawSource != nil {
				sd.Raw, err = sd.RawBytes(ctx.Limits.MaxStreamBytes)
				if err != nil {
					return err
				}
				sd.RawSource = nil
			} else if ctx.Write.Full != nil && !aes {
				// RC4 encrypts in place; the decoded source owns these bytes.
				sd.Raw = append([]byte(nil), sd.Raw...)
			}
			if ctx.Write.Full != nil {
				sd.Dict = maps.Clone(sd.Dict)
			}
			if sd.Raw, err = encryptStream(sd.Raw, objNr, genNr, ctx.EncKey, aes, ctx.E.R); err != nil {
				return err
			}
			length := int64(len(sd.Raw))
			sd.StreamLength = &length
			sd.Update("Length", types.Integer(length))
		}
	}

	recordWrittenOffset(ctx.Write, objNr)

	pdfString, err := writePDFString(ctx, sd.Dict)
	if err != nil {
		return err
	}

	h, b, t, err := writeStreamObject(ctx, objNr, genNr, sd, pdfString)
	if err != nil {
		return err
	}

	written := b + int64(h+len(pdfString)+t)

	ctx.Write.Offset += written
	ctx.Write.BinaryTotalSize += *sd.StreamLength

	if log.WriteEnabled() {
		log.Write.Printf("writeStreamDictObject end: object #%d written=%d\n", objNr, written)
	}

	return nil
}

// isPageDestinationEntry distinguishes GoTo action destinations from other D
// entries, including the distance number-format array in a Measure dictionary.
// S may itself be an indirect name object.
func isPageDestinationEntry(ctx *model.Context, d types.Dict, key string) (bool, error) {
	if !ctx.WritingPages {
		return false, nil
	}
	if key == "Dest" {
		return true, nil
	}
	if key != "D" {
		return false, nil
	}
	s, err := ctx.Dereference(d["S"])
	if err != nil {
		return false, err
	}
	action, ok := s.(types.Name)
	return ok && types.MemberOf(action.Value(), []string{"GoTo", "GoToR", "GoToE"}), nil
}

func writeDirectDict(c context.Context, ctx *model.Context, d types.Dict) error {
	for k, v := range d {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		destination, err := isPageDestinationEntry(ctx, d, k)
		if err != nil {
			return err
		}
		if destination {
			ctx.Dest = true
		}
		if _, _, err := writeDeepObject(c, ctx, v); err != nil {
			return err
		}
		ctx.Dest = false
	}
	return nil
}

func writeDirectArray(c context.Context, ctx *model.Context, a types.Array) error {
	for i, v := range a {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if ctx.Dest && i == 0 {
			continue
		}
		if _, _, err := writeDeepObject(c, ctx, v); err != nil {
			return err
		}
	}
	return nil
}

func writeDirectObject(c context.Context, ctx *model.Context, o types.Object) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	switch o := o.(type) {

	case types.Dict:
		if err := writeDirectDict(c, ctx, o); err != nil {
			return err
		}
		if log.WriteEnabled() {
			log.Write.Printf("writeDirectObject: end offset=%d\n", ctx.Write.Offset)
		}

	case types.Array:
		if err := writeDirectArray(c, ctx, o); err != nil {
			return err
		}
		if log.WriteEnabled() {
			log.Write.Printf("writeDirectObject: end offset=%d\n", ctx.Write.Offset)
		}

	default:
		if log.WriteEnabled() {
			log.Write.Printf("writeDirectObject: end, direct obj - nothing written: offset=%d\n%v\n", ctx.Write.Offset, o)
		}
	}

	return nil
}

func writeDeepDict(c context.Context, ctx *model.Context, d types.Dict, objNr, genNr int) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	dictType, _, err := ctx.DereferenceNameEntry(d, "Type")
	if err != nil {
		if ctx.XRefTable.ValidationMode == model.ValidationStrict {
			return fmt.Errorf("write dict obj#%d gen#%d Type: %w", objNr, genNr, err)
		}
		// Relaxed validation already accepted this dictionary; /Type only
		// selects the page validity check, which a non-name type never needs.
		dictType = nil
	}
	if dictType != nil && dictType.Value() == "Page" {
		valid, err := ctx.IsObjValid(objNr, genNr)
		if err != nil {
			return fmt.Errorf("write page dict obj#%d gen#%d: check valid: %w", objNr, genNr, err)
		}
		if !valid {
			return nil
		}
	}

	if err := writeDictObject(c, ctx, objNr, genNr, d); err != nil {
		return err
	}

	for k, v := range d {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		destination, err := isPageDestinationEntry(ctx, d, k)
		if err != nil {
			return err
		}
		if destination {
			ctx.Dest = true
		}
		if _, _, err := writeDeepObject(c, ctx, v); err != nil {
			return err
		}
		ctx.Dest = false
	}

	return nil
}

func writeDeepStreamDict(c context.Context, ctx *model.Context, sd *types.StreamDict, objNr, genNr int) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	encrypted, err := stringsEncrypted(ctx)
	if err != nil {
		return err
	}
	copySD := *sd
	if encrypted {
		if ctx.Write.Full != nil {
			copySD.Dict = sd.Dict.Clone().(types.Dict)
		}
		if _, err := encryptDeepObject(c, copySD, writtenNumber(ctx, objNr), genNr, ctx.EncKey, ctx.AES4Strings, ctx.E.R); err != nil {
			return err
		}
	}

	if err := writeStreamDictObject(ctx, objNr, genNr, copySD); err != nil {
		return err
	}

	for _, v := range sd.Dict {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if _, _, err := writeDeepObject(c, ctx, v); err != nil {
			return err
		}
	}

	return nil
}

func writeDeepArray(c context.Context, ctx *model.Context, a types.Array, objNr, genNr int) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := writeArrayObject(c, ctx, objNr, genNr, a); err != nil {
		return err
	}

	for i, v := range a {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if ctx.Dest && i == 0 {
			continue
		}
		if _, _, err := writeDeepObject(c, ctx, v); err != nil {
			return err
		}
	}

	return nil
}

func writeLazyObjectStreamObject(ctx *model.Context, objNr, genNr int, o types.LazyObjectStreamObject) error {
	ok, err := writeToObjectStream(ctx, objNr, genNr, o)
	if err != nil || ok {
		return err
	}

	if ctx.Write.Full != nil {
		d, err := o.DecodedObject(ctx.Write.Full.Context)
		if err != nil {
			return err
		}
		s, err := writePDFString(ctx, d)
		if err != nil {
			return err
		}
		return writeObject(ctx, objNr, genNr, s)
	}
	data, err := o.GetData()
	if err != nil {
		return err
	}

	return writeObject(ctx, objNr, genNr, string(data))
}

func writeObjectGeneric(c context.Context, ctx *model.Context, o types.Object, objNr, genNr int) (err error) {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	switch o := o.(type) {

	case types.Dict:
		err = writeDeepDict(c, ctx, o, objNr, genNr)

	case types.StreamDict:
		err = writeDeepStreamDict(c, ctx, &o, objNr, genNr)

	case types.Array:
		err = writeDeepArray(c, ctx, o, objNr, genNr)

	case types.Integer:
		err = writeIntegerObject(ctx, objNr, genNr, o)

	case types.Float:
		err = writeFloatObject(ctx, objNr, genNr, o)

	case types.StringLiteral:
		err = writeStringLiteralObject(ctx, objNr, genNr, o)

	case types.HexLiteral:
		err = writeHexLiteralObject(ctx, objNr, genNr, o)

	case types.Boolean:
		err = writeBooleanObject(ctx, objNr, genNr, o)

	case types.Name:
		err = writeNameObject(ctx, objNr, genNr, o)

	case types.LazyObjectStreamObject:
		err = writeLazyObjectStreamObject(ctx, objNr, genNr, o)

	default:
		err = fmt.Errorf("writeIndirectObject: undefined PDF object #%d %T", objNr, o)
	}

	return err
}

func writeIndirectObject(c context.Context, ctx *model.Context, ir types.IndirectRef) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	objNr := int(ir.ObjectNumber)
	genNr := int(ir.GenerationNumber)
	if ctx.Write.Full != nil && !sourceReferenceExists(ctx, ir) {
		return nil
	}

	if ctx.Write.HasWriteOffset(objNr) {
		if log.WriteEnabled() {
			log.Write.Printf("writeIndirectObject end: object #%d already written.\n", objNr)
		}
		return nil
	}

	// Decode compressed objects so their references are traversed and their strings can be encrypted.
	o, err := ctx.Dereference(ir)
	if err != nil {
		return fmt.Errorf("unable to dereference indirect object #%d: %w", objNr, err)
	}

	if log.WriteEnabled() {
		log.Write.Printf("writeIndirectObject: object #%d gets writeoffset: %d\n", objNr, ctx.Write.Offset)
	}

	if o == nil {

		if err = writePDFNullObject(ctx, objNr, genNr); err != nil {
			return err
		}

		if log.WriteEnabled() {
			log.Write.Printf("writeIndirectObject: end, obj#%d resolved to nil, offset=%d\n", objNr, ctx.Write.Offset)
		}

		return nil
	}

	if err := writeObjectGeneric(c, ctx, o, objNr, genNr); err != nil {
		return err
	}

	return err
}

func writeDeepObject(c context.Context, ctx *model.Context, objIn types.Object) (objOut types.Object, written bool, err error) {
	if err := contextutil.Check(c); err != nil {
		return nil, false, err
	}
	if log.WriteEnabled() {
		log.Write.Printf("writeDeepObject: begin offset=%d\n%s\n", ctx.Write.Offset, objIn)
	}

	ir, ok := objIn.(types.IndirectRef)
	if !ok {
		return objIn, written, writeDirectObject(c, ctx, objIn)
	}

	if err = writeIndirectObject(c, ctx, ir); err == nil {
		written = true
		if log.WriteEnabled() {
			log.Write.Printf("writeDeepObject: end offset=%d\n", ctx.Write.Offset)
		}
	}

	return objOut, written, err
}

func writeEntry(c context.Context, ctx *model.Context, d types.Dict, dictName, entryName string) (types.Object, error) {
	if err := contextutil.Check(c); err != nil {
		return nil, err
	}
	o, found := d.Find(entryName)
	if !found || o == nil {
		if log.WriteEnabled() {
			log.Write.Printf("writeEntry end: entry %s is nil\n", entryName)
		}
		return nil, nil
	}

	if log.WriteEnabled() {
		log.Write.Printf("writeEntry begin: dict=%s entry=%s offset=%d\n", dictName, entryName, ctx.Write.Offset)
	}

	o, _, err := writeDeepObject(c, ctx, o)
	if err != nil {
		return nil, err
	}

	if o == nil {
		if log.WriteEnabled() {
			log.Write.Printf("writeEntry end: dict=%s entry=%s resolved to nil, offset=%d\n", dictName, entryName, ctx.Write.Offset)
		}
		return nil, nil
	}

	if log.WriteEnabled() {
		log.Write.Printf("writeEntry end: dict=%s entry=%s offset=%d\n", dictName, entryName, ctx.Write.Offset)
	}

	return o, nil
}

func writeFlatObject(c context.Context, ctx *model.Context, objNr int) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	e, ok := ctx.FindTableEntryLight(objNr)
	if !ok {
		return fmt.Errorf("undefined PDF object #%d ", objNr)
	}

	if e.Free {
		ctx.Write.Table[objNr] = 0
		return nil
	}

	o := e.Object
	genNr := *e.Generation
	var err error

	switch o := o.(type) {

	case types.Dict:
		err = writeDictObject(c, ctx, objNr, genNr, o)

	case types.StreamDict:
		err = writeDeepStreamDict(c, ctx, &o, objNr, genNr)

	case types.Array:
		err = writeArrayObject(c, ctx, objNr, genNr, o)

	case types.Integer:
		err = writeIntegerObject(ctx, objNr, genNr, o)

	case types.Float:
		err = writeFloatObject(ctx, objNr, genNr, o)

	case types.StringLiteral:
		err = writeStringLiteralObject(ctx, objNr, genNr, o)

	case types.HexLiteral:
		err = writeHexLiteralObject(ctx, objNr, genNr, o)

	case types.Boolean:
		err = writeBooleanObject(ctx, objNr, genNr, o)

	case types.Name:
		err = writeNameObject(ctx, objNr, genNr, o)

	default:
		err = fmt.Errorf("unexpected PDF object #%d %T", objNr, o)

	}

	return err
}
