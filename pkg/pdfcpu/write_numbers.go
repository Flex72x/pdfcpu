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
	"context"

	"github.com/pdfcpu/pdfcpu/internal/contextutil"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// writtenNumber keeps output numbering independent of the source table. Output
// numbers are assigned on first use, including forward references, so even a
// rewrite of a small subset of a document has a compact cross-reference table.
func writtenNumber(ctx *model.Context, source int) int {
	w := ctx.Write
	if w.Full == nil {
		return source
	}
	if n, ok := w.Full.Numbers[source]; ok {
		return n
	}
	entry, _ := ctx.FindTableEntryLight(source)
	gen := 0
	if entry != nil && entry.Generation != nil {
		gen = *entry.Generation
	}
	n := appendWrittenEntry(w, gen)
	w.Full.Numbers[source] = n
	return n
}

func appendWrittenEntry(w *model.WriteContext, gen int) int {
	n := len(w.Full.Entries)
	w.Full.Entries = append(w.Full.Entries, model.WrittenXRefEntry{Generation: gen})
	return n
}

func sourceReferenceExists(ctx *model.Context, ref types.IndirectRef) bool {
	entry, ok := ctx.FindTableEntryLight(ref.ObjectNumber.Value())
	return ref.ObjectNumber > 0 && ok && entry != nil && !entry.Free && entry.Generation != nil && *entry.Generation == ref.GenerationNumber.Value()
}

func writtenReference(ctx *model.Context, ref types.IndirectRef) (types.IndirectRef, bool) {
	if ctx.Write.Full == nil {
		return ref, true
	}
	if !sourceReferenceExists(ctx, ref) {
		// Undefined references resolve to null, not to a reused object number.
		return ref, false
	}
	ref.ObjectNumber = types.Integer(writtenNumber(ctx, ref.ObjectNumber.Value()))
	return ref, true
}

func writeUnresolvedReferences(c context.Context, ctx *model.Context) error {
	// A valid source reference can point outside the selected page tree.
	// Preserve its null resolution without retaining the excluded object.
	for n := 1; n < len(ctx.Write.Full.Entries); n++ {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		e := &ctx.Write.Full.Entries[n]
		if e.Offset == 0 && e.ObjectStream == 0 {
			if err := writeNumberedObject(ctx.Write, n, e.Generation, "null"); err != nil {
				return err
			}
		}
	}
	return nil
}

func writtenSize(ctx *model.Context) int {
	if ctx.Write.Full != nil {
		return len(ctx.Write.Full.Entries)
	}
	return *ctx.Size
}

func recordWrittenOffset(w *model.WriteContext, number int) {
	if w.Full != nil {
		e := &w.Full.Entries[number]
		e.Offset = w.Offset
		e.ObjectStream = 0
		e.ObjectStreamIndex = 0
		return
	}
	w.SetWriteOffset(number)
}
