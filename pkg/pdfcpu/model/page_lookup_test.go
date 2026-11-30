package model

import (
	"context"
	"errors"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func TestPageLookupUsesOnlyAncestorsOfTheSelectedPage(t *testing.T) {
	table := newXRefTable(NewDefaultConfiguration())
	ref := func(number int) types.IndirectRef { return *types.NewIndirectRef(number, 0) }
	box := func(width int) types.Array {
		return types.Array{types.Integer(0), types.Integer(0), types.Integer(width), types.Integer(300)}
	}
	nodes := map[int]types.Dict{
		1: {"Type": types.Name("Pages"), "Count": types.Integer(3), "Kids": types.Array{ref(2), ref(5)}, "MediaBox": box(100), "Rotate": types.Integer(90)},
		2: {"Type": types.Name("Pages"), "Count": types.Integer(2), "Kids": types.Array{ref(3), ref(4)}, "MediaBox": box(200), "Rotate": types.Integer(180)},
		3: {"Type": types.Name("Page"), "Parent": ref(2)},
		4: {"Type": types.Name("Page"), "Parent": ref(2), "MediaBox": box(250)},
		5: {"Type": types.Name("Page"), "Parent": ref(1)},
	}
	for number, node := range nodes {
		if _, err := table.IndRefForObject(number, node); err != nil {
			t.Fatal(err)
		}
	}
	table.RootDict = types.Dict{"Pages": ref(1)}
	table.PageCount = 3

	lookup, err := table.NewPageLookup(t.Context(), []int{3, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		page, object, width, rotation int
	}{{3, 5, 100, 90}, {2, 4, 250, 180}} {
		_, ref, attrs, err := lookup.PageDict(t.Context(), test.page, false)
		if err != nil {
			t.Fatal(err)
		}
		if ref.ObjectNumber.Value() != test.object || attrs.MediaBox.Width() != float64(test.width) || attrs.Rotate != test.rotation {
			t.Fatalf("page %d: ref %v, attrs %+v", test.page, ref, attrs)
		}
	}
	if _, _, _, err := lookup.PageDict(t.Context(), 1, false); !errors.Is(err, ErrPageNotFound) {
		t.Fatalf("unselected page: %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := table.NewPageLookup(cancelled, []int{1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled lookup: %v", err)
	}
}
