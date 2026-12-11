package pdfcpu

import (
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func TestLazyObjectStreamObjectStringDoesNotPanic(t *testing.T) {
	obj := types.NewLazyObjectStreamObject(&types.ObjectStreamDict{}, 0, 10, nil).(types.LazyObjectStreamObject)
	// Zero-value ObjectStreamDict has nil Content and fails DecodeWithLimit; String() must not panic.
	_ = obj.String()
	_ = obj.PDFString()
}

func TestParseTrailerIDRelaxedEmptyAndExtra(t *testing.T) {
	xRefTable := &model.XRefTable{ValidationMode: model.ValidationRelaxed}
	if err := parseTrailerID(xRefTable, types.Dict{"ID": types.Array{}}); err != nil {
		t.Fatalf("empty ID in relaxed unencrypted PDF failed: %v", err)
	}
	arr := types.Array{types.StringLiteral("a"), types.StringLiteral("b"), types.StringLiteral("c")}
	if err := parseTrailerID(xRefTable, types.Dict{"ID": arr}); err != nil {
		t.Fatalf("3-element ID in relaxed unencrypted PDF failed: %v", err)
	}
	if len(xRefTable.ID) != 2 {
		t.Fatalf("len(ID) = %d, want 2", len(xRefTable.ID))
	}
}

func TestWrittenNumberHandlesMissingEntryOrNilGeneration(t *testing.T) {
	ctx := &model.Context{
		XRefTable: &model.XRefTable{
			Table: map[int]*model.XRefTableEntry{
				5: {Compressed: true},
			},
		},
		Write: &model.WriteContext{
			Full: &model.FullWriteContext{
				Numbers: map[int]int{},
			},
		},
	}
	if got := writtenNumber(ctx, 5); got != 0 {
		t.Fatalf("writtenNumber(compressed entry with nil Generation) = %d, want 0", got)
	}
	if got := writtenNumber(ctx, 999); got != 1 {
		t.Fatalf("writtenNumber(missing entry) = %d, want 1", got)
	}
}
