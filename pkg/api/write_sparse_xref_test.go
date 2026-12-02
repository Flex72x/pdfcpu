package api_test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func sparsePDFChecker(t *testing.T) func(string, []byte, ...string) {
	t.Helper()
	qpdf, err := exec.LookPath("qpdf")
	if err != nil {
		t.Skip("qpdf is not installed")
	}
	dir := t.TempDir()
	return func(name string, pdf []byte, flags ...string) {
		t.Helper()
		path := filepath.Join(dir, name+".pdf")
		if err := os.WriteFile(path, pdf, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), qpdf, append(flags, "--suppress-recovery", "--check", path)...).CombinedOutput(); err != nil {
			t.Fatalf("qpdf rejected %s (%d bytes): %v\n%s", name, len(pdf), err, out)
		}
	}

}

func sparsePDF() []byte {
	var src bytes.Buffer
	src.WriteString("%PDF-1.7\n")
	for range 50 {
		src.WriteString("%" + strings.Repeat(" ", 80) + "\n")
	}
	ids := []int{1, 2, 3, 4, 1000}
	generations := []int{0, 0, 0, 0, 7}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /Custom [<< /Target 1000 7 R /Undefined 1001 0 R /WrongGeneration 1000 0 R >>] >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources <<>> /Contents 4 0 R >>",
		"<< /Length 4 >>\nstream\nq\nQ\nendstream",
		"<< /Title (Sparse document) >>",
	}
	offsets := make([]int, len(ids))
	for i, n := range ids {
		offsets[i] = src.Len()
		fmt.Fprintf(&src, "%d %d obj\n%s\nendobj\n", n, generations[i], objs[i])
	}
	xref := src.Len()
	src.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for i := range 4 {
		fmt.Fprintf(&src, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&src, "1000 1\n%010d 00007 n \ntrailer\n<< /Size 1001 /Root 1 0 R /Info 1000 7 R >>\nstartxref\n%d\n%%%%EOF\n", offsets[4], xref)
	return src.Bytes()
}

func TestWriteSparseXRef(t *testing.T) {
	check := sparsePDFChecker(t)
	src := sparsePDF()
	check("source", src)

	conf := model.NewDefaultConfiguration()
	conf.Eol = "\n"
	conf.ValidationMode = model.ValidationRelaxed
	conf.WriteObjectStream = true
	conf.WriteXRefStream = true
	doc, err := api.ReadValidateAndOptimize(t.Context(), bytes.NewReader(src), conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	var dst bytes.Buffer
	if err := api.Write(t.Context(), doc, &dst, conf); err != nil {
		t.Fatal(err)
	}
	pdf := dst.Bytes()
	i := bytes.LastIndex(pdf, []byte("startxref\n"))
	if i < 0 {
		t.Fatal("missing startxref")
	}
	line, _, _ := bytes.Cut(pdf[i+len("startxref\n"):], []byte("\n"))
	offset, err := strconv.Atoi(string(line))
	if err != nil || offset < 0 || offset >= i {
		t.Fatalf("invalid startxref %q", line)
	}
	_, dict, _ := bytes.Cut(pdf[offset:], []byte(" 0 obj\n"))
	dict, _, _ = bytes.Cut(dict, []byte("\nstream\n"))
	if !bytes.Contains(dict, []byte("/Type/XRef")) {
		t.Fatalf("startxref %d does not point to an xref stream", offset)
	}
	if !bytes.Contains(pdf, []byte("/Type/ObjStm")) {
		t.Fatal("writer did not pack objects")
	}
	t.Logf("startxref %d points to %q", offset, bytes.SplitN(pdf[offset:], []byte("\n"), 2)[0])
	check("staging", pdf)
	readSparseOutput(t, pdf, conf)
	root, err := doc.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	custom := root.ArrayEntry("Custom")[0].(types.Dict)
	if target := custom.IndirectRefEntry("Target"); target == nil || target.ObjectNumber != 1000 || target.GenerationNumber != 7 {
		t.Fatalf("source reference changed: %v", target)
	}
}

func readSparseOutput(t *testing.T, data []byte, conf *model.Configuration) {
	t.Helper()
	doc, err := api.ReadAndValidate(t.Context(), bytes.NewReader(data), conf)
	if err != nil {
		t.Fatal(err)
	}
	if *doc.Size >= 20 {
		t.Fatalf("output xref is not compact: Size %d", *doc.Size)
	}
	root, err := doc.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	custom := root.ArrayEntry("Custom")[0].(types.Dict)
	target := custom.IndirectRefEntry("Target")
	if target == nil || target.GenerationNumber != 7 || *target != *doc.Info {
		t.Fatalf("/Target = %v, /Info = %v", target, doc.Info)
	}
	info, err := doc.DereferenceDict(*target)
	if err != nil || info.StringEntry("Title") == nil || *info.StringEntry("Title") != "Sparse document" {
		t.Fatalf("output /Info = %v, %v", info, err)
	}
	for _, key := range []string{"Undefined", "WrongGeneration"} {
		if value := custom[key]; value != nil {
			t.Fatalf("/%s = %v, want null", key, value)
		}
	}
}

func TestWriteSparseXRefEncrypted(t *testing.T) {
	check := sparsePDFChecker(t)
	for _, tt := range []struct {
		name  string
		conf  *model.Configuration
		flags []string
	}{
		{name: "AES128", conf: model.NewAESConfiguration("user", "owner", 128)},
		{name: "RC4", conf: model.NewRC4Configuration("user", "owner", 128), flags: []string{"--allow-weak-crypto"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := api.Encrypt(t.Context(), bytes.NewReader(sparsePDF()), &out, tt.conf); err != nil {
				t.Fatal(err)
			}
			check(tt.name, out.Bytes(), append(tt.flags, "--password=user")...)
			conf := model.NewDefaultConfiguration()
			conf.UserPW = "user"
			readSparseOutput(t, out.Bytes(), conf)
		})
	}
}

func TestWriteSparseXRefIncremental(t *testing.T) {
	check := sparsePDFChecker(t)
	src := sparsePDF()
	f, err := os.CreateTemp(t.TempDir(), "*.pdf")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(src); err != nil {
		t.Fatal(err)
	}
	conf := model.NewDefaultConfiguration()
	conf.WriteXRefStream = false
	ctx, err := api.ReadAndValidate(t.Context(), bytes.NewReader(src), conf)
	if err != nil {
		t.Fatal(err)
	}
	info, err := ctx.DereferenceDict(*ctx.Info)
	if err != nil {
		t.Fatal(err)
	}
	info["Title"] = types.StringLiteral("Incremental title")
	ctx.Write.Increment = true
	ctx.Write.Offset = ctx.Read.FileSize
	ctx.Write.ObjNrs = []int{ctx.Info.ObjectNumber.Value()}
	if err := api.WriteIncr(t.Context(), ctx, f, conf); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out, src) || !bytes.Contains(out[len(src):], []byte("1000 7 obj")) {
		t.Fatal("increment did not preserve the source bytes and original object identifier")
	}
	check("incremental", out)
}
