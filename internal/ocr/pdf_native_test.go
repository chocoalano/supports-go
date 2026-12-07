// The real worker against the real PDFium, on a page written here. Skipped, and says so, when
// the worker has not been built (scripts/build_native_helpers.sh pdfium).
package ocr

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// writePDF makes a one-page document of 200x100 points saying "Hello PDF" near the top left.
func writePDF(t *testing.T, rotate int) string {
	t.Helper()
	content := "BT /F1 20 Tf 20 60 Td (Hello PDF) Tj ET"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Rotate %d /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>", rotate),
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var out bytes.Buffer
	out.WriteString("%PDF-1.7\n")
	offsets := make([]int, len(objects))
	for i, o := range objects {
		offsets[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	start := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, o := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, start)
	path := filepath.Join(t.TempDir(), "document.pdf")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func openNative(t *testing.T, path string) *pdfDocument {
	t.Helper()
	worker, err := filepath.Abs(filepath.Join("..", "..", "bin", "native", pdfWorkerName))
	if err != nil {
		t.Fatal(err)
	}
	if !executable(worker) {
		t.Skip("bin/native/" + pdfWorkerName + " is not built")
	}
	cfg := settings(t)
	cfg.PDFWorkerCommand = []string{worker}
	d, err := openPDF(context.Background(), cfg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func dark(g *grayImage) (n int) {
	for _, p := range g.Pix {
		if p < 128 {
			n++
		}
	}
	return n
}

func TestPDFWorkerNative(t *testing.T) {
	d := openNative(t, writePDF(t, 0))
	if d.pages != 1 {
		t.Fatalf("pages = %d", d.pages)
	}
	info, err := d.info(0)
	if err != nil || info.WidthPt != 200 || info.HeightPt != 100 || info.ImageCoverage != 0 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	text, err := d.native(0)
	if err != nil || !text.boxed || text.visible != 8 || len(text.lines) != 1 || text.lines[0].Text != "Hello PDF" {
		t.Fatalf("native = %+v, %v", text, err)
	}
	box := text.lines[0].BoundingBox
	if box == nil || box.X < 0.05 || box.X > 0.15 || box.Y < 0.2 || box.Y > 0.35 {
		t.Fatalf("box = %+v", box)
	}
	page, err := d.render(0, 144, nil, 1_000_000)
	if err != nil || page.W != 400 || page.H != 200 || dark(page) == 0 {
		t.Fatalf("render = %v, %v", page, err)
	}
	var words []*BoxOut
	for _, w := range text.lines[0].Words {
		words = append(words, w.BoundingBox)
	}
	painted, err := d.render(0, 144, words, 1_000_000)
	if err != nil || dark(painted) != 0 {
		t.Fatalf("white-out left %d dark pixels, %v", dark(painted), err)
	}
}

func TestPDFWorkerNativeRotatedAndOverLimit(t *testing.T) {
	d := openNative(t, writePDF(t, 90))
	info, err := d.info(0)
	if err != nil || info.WidthPt != 100 || info.HeightPt != 200 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	text, err := d.native(0)
	if err != nil || len(text.lines) != 1 {
		t.Fatalf("native = %+v, %v", text, err)
	}
	if box := text.lines[0].BoundingBox; box == nil || box.Height <= box.Width {
		t.Fatalf("on a page turned a quarter the line stands upright: %+v", box)
	}
	// The worker enforces the pixel limit itself; it does not allocate what it is told to refuse.
	if _, err := d.render(0, 7200, nil, 1000); err == nil {
		t.Fatal("rendered past the limit")
	}
}
