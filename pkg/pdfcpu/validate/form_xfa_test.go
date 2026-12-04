package validate_test

import (
	"bytes"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func TestRelaxedValidationPreservesXFAOnlyFormWhenWriting(t *testing.T) {
	conf := model.NewStatelessConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	doc, err := pdfcpu.CreateContextWithXRefTable(conf, types.PaperSize["A4"])
	if err != nil {
		t.Fatal(err)
	}
	pagesRef, err := doc.Pages()
	if err != nil {
		t.Fatal(err)
	}
	pages, err := doc.DereferenceDict(*pagesRef)
	if err != nil {
		t.Fatal(err)
	}
	page, err := doc.EmptyPage(pagesRef, types.NewRectangle(0, 0, 595, 842), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := model.AppendPageTree(page, 1, pages); err != nil {
		t.Fatal(err)
	}
	doc.PageCount = 1
	root, err := doc.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	xfa := []byte(`<xdp:xdp xmlns:xdp="http://ns.adobe.com/xdp/"><template xmlns="http://www.xfa.org/schema/xfa-template/3.3/"><subform name="Form"/></template></xdp:xdp>`)
	xfaRef, err := doc.StreamDictIndRef(xfa)
	if err != nil {
		t.Fatal(err)
	}
	root["AcroForm"] = types.Dict{
		"Fields": types.Array{},
		"XFA":    *xfaRef,
	}

	var source, result bytes.Buffer
	if err := api.WriteContext(t.Context(), doc, &source); err != nil {
		t.Fatal(err)
	}
	read, err := api.ReadValidateAndOptimize(t.Context(), bytes.NewReader(source.Bytes()), conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.WriteContext(t.Context(), read, &result); err != nil {
		t.Fatal(err)
	}
	output, err := api.ReadContext(t.Context(), bytes.NewReader(result.Bytes()), conf)
	if err != nil {
		t.Fatal(err)
	}
	root, err = output.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	form, err := output.DereferenceDict(root["AcroForm"])
	if err != nil || form == nil {
		t.Fatalf("the XFA-only AcroForm is absent from the result: %v", err)
	}
	stream, _, err := output.DereferenceStreamDict(form["XFA"])
	if err != nil || stream == nil {
		t.Fatalf("the XFA stream is absent from the result: %v", err)
	}
	if err := stream.Decode(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stream.Content, xfa) {
		t.Fatal("the XFA packet changed")
	}
}
