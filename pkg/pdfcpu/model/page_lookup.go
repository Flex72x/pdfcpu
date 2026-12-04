package model

import (
	"context"
	"fmt"
	"slices"

	"github.com/pdfcpu/pdfcpu/internal/contextutil"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

type pageLookupAncestor struct {
	dict   types.Dict
	parent *pageLookupAncestor
}

type pageLookupEntry struct {
	ref    types.IndirectRef
	dict   types.Dict
	parent *pageLookupAncestor
}

// PageLookup identifies the requested pages in one traversal. It remains
// valid while the structure of the source page tree stays unchanged.
type PageLookup struct {
	table *XRefTable
	pages map[int]pageLookupEntry
}

type pageLookupScan struct {
	lookup    *PageLookup
	remaining []int
	page      int
	visit     *PageTreeVisit
}

// NewPageLookup locates one or more logical page numbers. Repeated numbers
// share an entry, even when callers subsequently extract them in a new order.
func (xRefTable *XRefTable) NewPageLookup(c context.Context, pageNrs []int) (*PageLookup, error) {
	if err := contextutil.Check(c); err != nil {
		return nil, err
	}
	pages := slices.Clone(pageNrs)
	slices.Sort(pages)
	pages = slices.Compact(pages)
	if len(pages) == 0 {
		return nil, ErrPageNotFound
	}
	if pages[0] <= 0 {
		return nil, fmt.Errorf("page %d: page dictionary: %w", pages[0], ErrPageNotFound)
	}
	if pages[len(pages)-1] > xRefTable.PageCount {
		page, _ := slices.BinarySearch(pages, xRefTable.PageCount+1)
		return nil, fmt.Errorf("page %d: page dictionary: %w", pages[page], ErrPageNotFound)
	}
	root, err := xRefTable.Pages()
	if err != nil {
		return nil, fmt.Errorf("page %d: page dictionary: %w", pages[0], err)
	}
	if root == nil {
		return nil, fmt.Errorf("page %d: page dictionary: %w", pages[0], ErrPageNotFound)
	}
	lookup := &PageLookup{table: xRefTable, pages: make(map[int]pageLookupEntry, len(pages))}
	scan := pageLookupScan{lookup: lookup, remaining: pages, visit: NewPageTreeVisit()}
	if err := scan.walk(c, *root, nil, 0); err != nil {
		return nil, fmt.Errorf("page %d: page dictionary: %w", scan.remaining[0], err)
	}
	if len(scan.remaining) > 0 {
		return nil, fmt.Errorf("page %d: page dictionary: %w", scan.remaining[0], ErrPageNotFound)
	}
	return lookup, nil
}

func (scan *pageLookupScan) walk(c context.Context, ref types.IndirectRef, parent *pageLookupAncestor, depth int) error {
	xRefTable := scan.lookup.table
	if err := xRefTable.checkPageTreeTraversal(c, depth); err != nil {
		return err
	}
	dict, err := xRefTable.DereferenceDict(ref)
	if err != nil {
		return err
	}
	if dict == nil {
		return ErrPageNotFound
	}
	objectNumber := ref.ObjectNumber.Value()
	count, err := xRefTable.dereferencePageCount(dict, objectNumber)
	if err != nil {
		return fmt.Errorf("page tree obj#%d Count: %w", objectNumber, err)
	}
	if count != nil && *count >= 0 && *count < scan.remaining[0]-scan.page {
		scan.page += *count
		return nil
	}
	if err := scan.visit.Enter(objectNumber); err != nil {
		return err
	}
	defer scan.visit.Leave(objectNumber)

	ancestor := &pageLookupAncestor{dict: dict, parent: parent}
	for _, object := range dict.ArrayEntry("Kids") {
		if err := contextutil.Check(c); err != nil {
			return err
		}
		if object == nil {
			continue
		}
		kid, ok := object.(types.IndirectRef)
		if !ok {
			return fmt.Errorf("page tree obj#%d: corrupt page node dict", objectNumber)
		}
		if err := scan.visitKid(c, kid, ancestor, depth+1); err != nil {
			return err
		}
		if len(scan.remaining) == 0 {
			return nil
		}
	}
	return nil
}

func (scan *pageLookupScan) visitKid(c context.Context, ref types.IndirectRef, parent *pageLookupAncestor, depth int) error {
	xRefTable := scan.lookup.table
	kind, err := xRefTable.pageObjType(ref)
	if err != nil {
		return err
	}
	switch kind {
	case "Pages":
		return scan.walk(c, ref, parent, depth)
	case "Page":
		scan.page++
		if scan.page != scan.remaining[0] {
			return nil
		}
	default:
		return errForUnexpectedPageObjectType(xRefTable.ValidationMode, kind, ref)
	}
	if err := xRefTable.checkPageTreeTraversal(c, depth); err != nil {
		return err
	}
	dict, err := xRefTable.DereferenceDict(ref)
	if err != nil {
		return err
	}
	scan.lookup.pages[scan.page] = pageLookupEntry{ref: ref, dict: dict, parent: parent}
	scan.remaining = scan.remaining[1:]
	return nil
}

func (xRefTable *XRefTable) resolvePageAncestor(ancestor *pageLookupAncestor, attrs *InheritedPageAttrs, consolidate bool) error {
	if ancestor == nil {
		return nil
	}
	if err := xRefTable.resolvePageAncestor(ancestor.parent, attrs, consolidate); err != nil {
		return err
	}
	return xRefTable.checkInheritedPageAttrs(ancestor.dict, attrs, consolidate)
}

// PageDict returns a located page and its effective inherited attributes.
// Resource consolidation uses a fresh dictionary for each call.
func (lookup *PageLookup) PageDict(c context.Context, page int, consolidate bool) (types.Dict, *types.IndirectRef, *InheritedPageAttrs, error) {
	if err := contextutil.Check(c); err != nil {
		return nil, nil, nil, err
	}
	entry, ok := lookup.pages[page]
	if !ok {
		return nil, nil, nil, ErrPageNotFound
	}
	xRefTable := lookup.table
	consolidate = consolidate && xRefTable.Conf.OptimizeResourceDicts
	var attrs InheritedPageAttrs
	if err := xRefTable.resolvePageAncestor(entry.parent, &attrs, consolidate); err != nil {
		return nil, nil, nil, err
	}
	if err := xRefTable.checkInheritedPageAttrs(entry.dict, &attrs, consolidate); err != nil {
		return nil, nil, nil, err
	}
	if err := xRefTable.consolidateResourcesWithContent(c, entry.dict, attrs.Resources, page, consolidate); err != nil {
		return nil, nil, nil, err
	}
	return entry.dict, &entry.ref, &attrs, nil
}
