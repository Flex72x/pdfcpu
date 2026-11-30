/*
Copyright 2022 The pdfcpu Authors.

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
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pdfcpu/pdfcpu/internal/contextutil"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

var pParamMap = parameterMap[PageConfiguration]{
	"dimensions": parseDimensions,
	"formsize":   parsePageFormat,
	"papersize":  parsePageFormat,
}

// PageConfiguration represents the page config for the "pages insert" command.
type PageConfiguration struct {
	PageDim  *types.Dim        // page dimensions in display unit; nil inherits each selected page's effective MediaBox.
	PageSize string            // one of A0,A1,A2,A3,A4(=default),A5,A6,A7,A8,Letter,Legal,Ledger,Tabloid,Executive,ANSIC,ANSID,ANSIE.
	UserDim  bool              // true if one of dimensions or paperSize provided overriding the default.
	InpUnit  types.DisplayUnit // input display unit.
}

// DefaultPageConfiguration returns the default configuration.
func DefaultPageConfiguration() *PageConfiguration {
	return &PageConfiguration{
		PageDim:  types.PaperSize["A4"],
		PageSize: "A4",
		InpUnit:  types.POINTS,
	}
}

// String returns the string value of p.
func (p PageConfiguration) String() string {
	return fmt.Sprintf("Page config: %s %s\n", p.PageSize, p.PageDim)
}

func parsePageFormat(s string, p *PageConfiguration) (err error) {
	if p.UserDim {
		return errAmbiguousPageDim
	}
	p.PageDim, p.PageSize, err = types.ParsePageFormat(s)
	p.UserDim = true
	return err
}

func parseDimensions(s string, p *PageConfiguration) (err error) {
	if p.UserDim {
		return errAmbiguousPageDim
	}
	p.PageDim, p.PageSize, err = ParsePageDim(s, p.InpUnit)
	p.UserDim = true
	return err
}

// ParsePageConfiguration parses a page configuration string into an internal structure.
func ParsePageConfiguration(s string, u types.DisplayUnit) (*PageConfiguration, error) {

	if s == "" {
		return nil, nil
	}

	pageConf := DefaultPageConfiguration()
	pageConf.InpUnit = u

	for s := range strings.SplitSeq(s, ",") {

		ss1 := strings.Split(s, ":")
		if len(ss1) != 2 {
			return nil, errors.New("invalid page configuration string")
		}

		paramPrefix := strings.TrimSpace(ss1[0])
		paramValueStr := strings.TrimSpace(ss1[1])

		if err := handleParameter(pParamMap, paramPrefix, paramValueStr, pageConf); err != nil {
			return nil, err
		}
	}

	return pageConf, nil
}

func validateAddPagesInputs(ctxSrc, ctxDest *model.Context, pagesDict types.Dict, fieldsSrc, fieldsDest *types.Array, migrated map[int]int) error {
	if err := requireContextWithXRefTable(ctxSrc); err != nil {
		return fmt.Errorf("add pages: source context: %w", err)
	}
	if err := requireContextWithXRefTable(ctxDest); err != nil {
		return fmt.Errorf("add pages: destination context: %w", err)
	}
	if pagesDict == nil {
		return errors.New("add pages: missing destination page tree dict")
	}
	if fieldsSrc == nil {
		return errors.New("add pages: missing source form fields")
	}
	if fieldsDest == nil {
		return errors.New("add pages: missing destination form fields")
	}
	if migrated == nil {
		return errors.New("add pages: missing migration map")
	}
	return nil
}

func migratedPageDict(c context.Context, ctxSrc, ctxDest *model.Context, lookup *model.PageLookup, pageNr int, migrated map[int]int) (types.Dict, *types.IndirectRef, *model.InheritedPageAttrs, error) {
	if err := contextutil.Check(c); err != nil {
		return nil, nil, nil, err
	}
	d, pageIndRef, inhPAttrs, err := lookup.PageDict(c, pageNr, true)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read page dict: %w", err)
	}
	if d == nil {
		return nil, nil, nil, fmt.Errorf("unknown page number: %d", pageNr)
	}

	obj, err := migrateIndRef(c, pageIndRef, ctxSrc, ctxDest, migrated)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("migrate page object: %w", err)
	}

	pageDict, ok := obj.(types.Dict)
	if !ok {
		return nil, nil, nil, fmt.Errorf("migrated page object is %T, want types.Dict", obj)
	}
	return pageDict, pageIndRef, inhPAttrs, nil
}

func addPage(c context.Context, ctxSrc, ctxDest *model.Context, lookup *model.PageLookup, pageNr int, pagesIndRef types.IndirectRef, pagesDict types.Dict, migrated map[int]int, selection *formFieldSelection) (*types.IndirectRef, error) {
	d, pageIndRef, inhPAttrs, err := migratedPageDict(c, ctxSrc, ctxDest, lookup, pageNr, migrated)
	if err != nil {
		return nil, fmt.Errorf("page %d: %w", pageNr, err)
	}

	d["Resources"] = inhPAttrs.Resources.Clone()
	d["Parent"] = pagesIndRef
	d["MediaBox"] = inhPAttrs.MediaBox.Array()
	if _, found := d.Find("CropBox"); !found && inhPAttrs.CropBox != nil {
		d["CropBox"] = inhPAttrs.CropBox.Array()
	}
	if inhPAttrs.Rotate%360 > 0 {
		d["Rotate"] = types.Integer(inhPAttrs.Rotate)
	}

	if err := migratePageDict(c, d, *pageIndRef, ctxSrc, ctxDest, migrated, selection); err != nil {
		return nil, fmt.Errorf("page %d: migrate page dict: %w", pageNr, err)
	}

	if err := model.AppendPageTree(pageIndRef, 1, pagesDict); err != nil {
		return nil, fmt.Errorf("page %d: append page tree: %w", pageNr, err)
	}
	return pageIndRef, nil
}

func addPages(c context.Context, ctxSrc, ctxDest *model.Context, pageNrs []int, usePgCache bool, pagesIndRef types.IndirectRef, pagesDict types.Dict, fieldsSrc, fieldsDest *types.Array, migrated map[int]int, lookup *model.PageLookup) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := validateAddPagesInputs(ctxSrc, ctxDest, pagesDict, fieldsSrc, fieldsDest, migrated); err != nil {
		return err
	}
	if lookup == nil && len(pageNrs) > 0 {
		var err error
		lookup, err = ctxSrc.NewPageLookup(c, pageNrs)
		if err != nil {
			return err
		}
	}
	// Used by collect, extractPages, split
	pageCache := map[int]*types.IndirectRef{}
	selection := newFormFieldSelection()

	for _, i := range pageNrs {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if usePgCache {
			if indRef, ok := pageCache[i]; ok {
				if err := model.AppendPageTree(indRef, 1, pagesDict); err != nil {
					return fmt.Errorf("page %d: append cached page tree: %w", i, err)
				}
				continue
			}
		}

		pageIndRef, err := addPage(c, ctxSrc, ctxDest, lookup, i, pagesIndRef, pagesDict, migrated, selection)
		if err != nil {
			return err
		}

		if usePgCache {
			pageCache[i] = pageIndRef
		}
	}

	if len(selection.widgets) == 0 || len(*fieldsSrc) == 0 {
		return nil
	}
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := migrateFields(c, fieldsSrc, fieldsDest, ctxSrc, ctxDest, migrated, selection); err != nil {
		return fmt.Errorf("migrate fields: %w", err)
	}
	return nil
}

type namedPageDestination struct {
	key        string
	target     types.Array
	dictionary bool
}

type namedPageDestinations map[int][]namedPageDestination

func indexNamedPageDestinations(c context.Context, source *model.Context) (namedPageDestinations, error) {
	tree := source.Names["Dests"]
	if tree == nil {
		return nil, nil
	}
	destinations := namedPageDestinations{}
	err := tree.Process(c, source.XRefTable, func(xref *model.XRefTable, key string, value *types.Object) error {
		destination, err := readNamedPageDestination(xref, key, *value)
		if err != nil {
			return fmt.Errorf("named destination %q: %w", key, err)
		}
		if len(destination.target) == 0 {
			return nil
		}
		pageObject := 0
		if ref, ok := destination.target[0].(types.IndirectRef); ok {
			pageObject = ref.ObjectNumber.Value()
		}
		destinations[pageObject] = append(destinations[pageObject], destination)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("process named destinations: %w", err)
	}
	return destinations, nil
}

func readNamedPageDestination(xref *model.XRefTable, key string, value types.Object) (namedPageDestination, error) {
	entry := namedPageDestination{key: key}
	value, err := xref.Dereference(value)
	if err != nil {
		return entry, err
	}
	if dict, ok := value.(types.Dict); ok {
		entry.dictionary = true
		value, err = xref.Dereference(dict["D"])
		if err != nil {
			return entry, err
		}
	}
	if value == nil {
		return entry, nil
	}
	array, ok := value.(types.Array)
	if !ok {
		return entry, ErrInvalidNamedPageDestination
	}
	if len(array) == 0 {
		return entry, nil
	}
	entry.target = make(types.Array, len(array))
	entry.target[0] = array[0]
	for i := 1; i < len(array); i++ {
		operand, err := xref.Dereference(array[i])
		if err != nil {
			return entry, err
		}
		switch operand.(type) {
		case types.Name, types.Integer, types.Float, nil:
			entry.target[i] = operand
		default:
			return entry, fmt.Errorf("%w: invalid operand %d", ErrInvalidNamedPageDestination, i)
		}
	}
	return entry, nil
}

// Install a fresh tree containing only the destinations that survived migration.
// Destination operands have already been resolved against the source xref.
func (destinations namedPageDestinations) install(c context.Context, output *model.Context, migrated map[int]int) error {
	if len(destinations) == 0 {
		return nil
	}

	selected := append([]namedPageDestination(nil), destinations[0]...)
	for source := range migrated {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if source != 0 {
			selected = append(selected, destinations[source]...)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	slices.SortFunc(selected, func(a, b namedPageDestination) int { return strings.Compare(a.key, b.key) })
	tree := &model.Node{D: types.NewDict()}
	for _, entry := range selected {
		target := append(types.Array(nil), entry.target...)
		if ref, ok := target[0].(types.IndirectRef); ok {
			target[0] = *types.NewIndirectRef(migrated[ref.ObjectNumber.Value()], 0)
		}
		var value types.Object = target
		if entry.dictionary {
			value = types.Dict{"D": target}
		}
		if err := tree.Add(c, output.XRefTable, entry.key, value, nil, nil); err != nil {
			return fmt.Errorf("named destination %q: %w", entry.key, err)
		}
	}
	if output.Names == nil {
		output.Names = map[string]*model.Node{}
	}
	output.Names["Dests"] = tree
	return nil
}

func finishAddedPages(c context.Context, ctxSrc, ctxDest *model.Context, fieldsDest types.Array, migrated map[int]int, destinations namedPageDestinations) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if ctxSrc.Form != nil && len(fieldsDest) > 0 {
		d := ctxSrc.Form.Clone().(types.Dict)
		if err := migrateFormDict(c, d, fieldsDest, ctxSrc, ctxDest, migrated); err != nil {
			return fmt.Errorf("add pages: migrate form: %w", err)
		}
		ctxDest.RootDict["AcroForm"] = d
	}

	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := destinations.install(c, ctxDest, migrated); err != nil {
		return fmt.Errorf("add pages: migrate named destinations: %w", err)
	}

	return nil
}

// AddPages adds pages and corresponding resources from ctxSrc to ctxDest and supports cancellation.
func AddPages(c context.Context, ctxSrc, ctxDest *model.Context, pageNrs []int, usePgCache bool) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := requireContextWithXRefTable(ctxSrc); err != nil {
		return fmt.Errorf("add pages: source context: %w", err)
	}
	destinations, err := indexNamedPageDestinations(c, ctxSrc)
	if err != nil {
		return err
	}
	return addPagesWithLookup(c, ctxSrc, ctxDest, pageNrs, usePgCache, nil, destinations)
}

func addPagesWithLookup(c context.Context, ctxSrc, ctxDest *model.Context, pageNrs []int, usePgCache bool, lookup *model.PageLookup, destinations namedPageDestinations) error {
	if err := contextutil.Check(c); err != nil {
		return err
	}
	if err := requireContextWithXRefTable(ctxSrc); err != nil {
		return fmt.Errorf("add pages: source context: %w", err)
	}
	if err := requireContextWithXRefTable(ctxDest); err != nil {
		return fmt.Errorf("add pages: destination context: %w", err)
	}

	pagesIndRef, err := ctxDest.Pages()
	if err != nil {
		return fmt.Errorf("add pages: read destination page tree: %w", err)
	}
	if pagesIndRef == nil {
		return errors.New("add pages: missing destination page tree")
	}

	pagesDict, err := ctxDest.DereferenceDict(*pagesIndRef)
	if err != nil {
		return fmt.Errorf("add pages: dereference destination page tree: %w", err)
	}

	fieldsSrc, fieldsDest := types.Array{}, types.Array{}

	if ctxSrc.Form != nil {
		o, _ := ctxSrc.Form.Find("Fields")
		fieldsSrc, err = ctxSrc.DereferenceArray(o)
		if err != nil {
			return fmt.Errorf("add pages: read source form fields: %w", err)
		}
	}

	migrated := map[int]int{}

	if err := addPages(
		c, ctxSrc, ctxDest, pageNrs, usePgCache, *pagesIndRef, pagesDict, &fieldsSrc, &fieldsDest, migrated, lookup,
	); err != nil {
		return fmt.Errorf("add pages: %w", err)
	}

	return finishAddedPages(c, ctxSrc, ctxDest, fieldsDest, migrated, destinations)
}
