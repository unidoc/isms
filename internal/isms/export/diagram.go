package export

// This file imports no vendor library: diagram hashing, matching and sizing
// are tested without a licence.

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"math"

	"golang.org/x/image/draw"
)

// DiagramPlaceholder is printed in place of a diagram that has no picture. The
// Mermaid source is never printed.
const DiagramPlaceholder = "Diagram not shown in this export. See the online version of this document."

// DiagramHash is the id of a diagram: the lowercase hex SHA-256 of "mermaid\n"
// and its source. The API and the export both use it to pair a picture with its
// diagram.
func DiagramHash(source string) string {
	sum := sha256.Sum256([]byte("mermaid\n" + source))
	return hex.EncodeToString(sum[:])
}

// DiagramRef names one diagram of a document.
type DiagramRef struct{ Hash, Source string }

// Diagrams lists the diagrams of the blocks in document order, at any depth,
// once per distinct hash.
func Diagrams(bs []Block) []DiagramRef {
	var out []DiagramRef
	seen := map[string]bool{}
	var walk func(bs []Block)
	walk = func(bs []Block) {
		for _, b := range bs {
			switch b := b.(type) {
			case Diagram:
				h := DiagramHash(b.Source)
				if !seen[h] {
					seen[h] = true
					out = append(out, DiagramRef{Hash: h, Source: b.Source})
				}
			case List:
				for _, it := range b.Items {
					walk(it.Blocks)
				}
			case Quote:
				walk(b.Blocks)
			case Table:
				for _, row := range append([][]Cell{b.Header}, b.Rows...) {
					for _, c := range row {
						walk(c.Blocks)
					}
				}
			}
		}
	}
	walk(bs)
	return out
}

// diagramUses counts the occurrences of each diagram that has a picture, by
// hash, at any depth.
func diagramUses(bs []Block) map[string]int {
	out := map[string]int{}
	var walk func(bs []Block)
	walk = func(bs []Block) {
		for _, b := range bs {
			switch b := b.(type) {
			case Diagram:
				if len(b.PNG) > 0 {
					out[DiagramHash(b.Source)]++
				}
			case List:
				for _, it := range b.Items {
					walk(it.Blocks)
				}
			case Quote:
				walk(b.Blocks)
			case Table:
				for _, row := range append([][]Cell{b.Header}, b.Rows...) {
					for _, c := range row {
						walk(c.Blocks)
					}
				}
			}
		}
	}
	walk(bs)
	return out
}

// AttachDiagrams sets PNG on every diagram whose hash is in pngs, in place, at
// any depth. A diagram with no entry is left as it is.
func AttachDiagrams(bs []Block, pngs map[string][]byte) {
	for i, b := range bs {
		switch b := b.(type) {
		case Diagram:
			if png, ok := pngs[DiagramHash(b.Source)]; ok {
				b.PNG = png
				bs[i] = b
			}
		case List:
			for _, it := range b.Items {
				AttachDiagrams(it.Blocks, pngs)
			}
		case Quote:
			AttachDiagrams(b.Blocks, pngs)
		case Table:
			for _, row := range append([][]Cell{b.Header}, b.Rows...) {
				for _, c := range row {
					AttachDiagrams(c.Blocks, pngs)
				}
			}
		}
	}
}

// pxToPt turns a pixel of a diagram picture into points. The browser draws the
// picture at twice the CSS pixel size, a CSS pixel is 1/96 inch and a point is
// 1/72 inch: 72/96/2.
const pxToPt = 0.375

// diagramSize is the size in points of a picture of pxW x pxH pixels: its
// natural size, scaled down (never up, aspect kept) to fit maxW, then maxH. A
// picture with no pixels gets (0, 0).
func diagramSize(pxW, pxH int, maxW, maxH float64) (w, h float64) {
	if pxW <= 0 || pxH <= 0 {
		return 0, 0
	}
	w, h = float64(pxW)*pxToPt, float64(pxH)*pxToPt
	if maxW > 0 && w > maxW {
		w, h = maxW, h*maxW/w
	}
	if maxH > 0 && h > maxH {
		w, h = w*maxH/h, maxH
	}
	return w, h
}

// mmToPt is a millimetre in points.
const mmToPt = 72 / 25.4

// The largest picture a diagram is printed at, in points: the page body of
// either format. The PDF keeps the margins of the picture's own paragraph
// (diagramMargin*), the DOCX a slack for its spacing (dxDiagramSlackMM).
var (
	diagramBoxWPt = math.Max((dxPageWidthMM-2*pageMarginMM)*mmToPt, dxTextWidthMM*mmToPt)
	diagramBoxHPt = math.Max(
		(dxPageHeightMM-2*pageMarginMM)*mmToPt-diagramMarginTop-diagramMarginBottom,
		(dxPageHeightMM-2*dxMarginMM-dxDiagramSlackMM)*mmToPt)
)

// DiagramBoxPx is the size in pixels of the largest picture a diagram prints
// at: a bigger one is scaled down to the page body by diagramSize anyway, so its
// extra pixels only cost time in the renderers.
func DiagramBoxPx() (w, h int) {
	return int(math.Ceil(diagramBoxWPt / pxToPt)), int(math.Ceil(diagramBoxHPt / pxToPt))
}

// FitDiagramPicture returns img unchanged when it fits DiagramBoxPx, else a copy
// scaled down, aspect kept, to fit inside it. It keeps transparency (the copy is
// an NRGBA image). The printed size is the same up to whole-pixel rounding (a
// fraction of a point, more for a very thin picture): it is clamped to the same
// box either way. Scaling is Catmull-Rom, the sharpest of the library's kernels,
// which keeps thin diagram lines and text crisp. A 4000 x 4000 picture takes
// about half a second; the library has no fast path for a paletted source, so
// the caller must not pass one.
func FitDiagramPicture(img image.Image) image.Image {
	b := img.Bounds()
	maxW, maxH := DiagramBoxPx()
	if b.Dx() <= maxW && b.Dy() <= maxH {
		return img
	}
	scale := math.Min(float64(maxW)/float64(b.Dx()), float64(maxH)/float64(b.Dy()))
	w := max(1, min(maxW, int(math.Ceil(float64(b.Dx())*scale))))
	h := max(1, min(maxH, int(math.Ceil(float64(b.Dy())*scale))))
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
	return dst
}
