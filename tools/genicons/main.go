// Command genicons builds the Pack Share icon files in internal/icon from a logo PNG.
//
//	go run ./tools/genicons "path/to/logo.png"
//
// It trims the transparent margin, centres the logo on a square canvas, and writes
// logo-<size>.png (tray and window icons), icon.ico (Windows) and icon.icns (macOS,
// which needs iconutil, so run it on a Mac). The outputs are committed.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
)

var traySizes = []int{16, 20, 24, 28, 32, 40, 48, 64, 128, 256}
var icoSizes = []int{16, 24, 32, 48, 64, 128, 256}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: genicons logo.png")
	}
	src := load(os.Args[1])
	logo := square(trim(src), 0.06)

	out := filepath.Join("internal", "icon")
	for _, s := range traySizes {
		write(filepath.Join(out, fmt.Sprintf("logo-%d.png", s)), encode(resize(logo, s)))
	}
	writeICO(filepath.Join(out, "icon.ico"), logo)
	writeICNS(filepath.Join(out, "icon.icns"), logo)
}

func load(path string) *image.NRGBA {
	f, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		log.Fatal(err)
	}
	n := image.NewNRGBA(img.Bounds())
	draw.Draw(n, n.Bounds(), img, img.Bounds().Min, draw.Src)
	return n
}

// trim crops to the pixels that are not (nearly) transparent.
func trim(img *image.NRGBA) *image.NRGBA {
	b := img.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, b.Min.X, b.Min.Y
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if img.NRGBAAt(x, y).A > 8 {
				minX, minY = min(minX, x), min(minY, y)
				maxX, maxY = max(maxX, x+1), max(maxY, y+1)
			}
		}
	}
	r := image.Rect(minX, minY, maxX, maxY)
	out := image.NewNRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(out, out.Bounds(), img, r.Min, draw.Src)
	return out
}

// square centres img on a transparent square with margin (a fraction of the side).
func square(img *image.NRGBA, margin float64) *image.NRGBA {
	side := max(img.Bounds().Dx(), img.Bounds().Dy())
	side = int(math.Round(float64(side) * (1 + 2*margin)))
	out := image.NewNRGBA(image.Rect(0, 0, side, side))
	off := image.Pt((side-img.Bounds().Dx())/2, (side-img.Bounds().Dy())/2)
	draw.Draw(out, img.Bounds().Add(off), img, image.Point{}, draw.Src)
	return out
}

// resize scales img to size x size by averaging source pixels (premultiplied), which
// is plenty for shrinking a flat logo.
func resize(img *image.NRGBA, size int) *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	sw, sh := float64(img.Bounds().Dx()), float64(img.Bounds().Dy())
	for y := 0; y < size; y++ {
		y0, y1 := float64(y)*sh/float64(size), float64(y+1)*sh/float64(size)
		for x := 0; x < size; x++ {
			x0, x1 := float64(x)*sw/float64(size), float64(x+1)*sw/float64(size)
			var r, g, b, a, wsum float64
			for sy := int(y0); sy < int(math.Ceil(y1)); sy++ {
				wy := math.Min(y1, float64(sy+1)) - math.Max(y0, float64(sy))
				for sx := int(x0); sx < int(math.Ceil(x1)); sx++ {
					w := wy * (math.Min(x1, float64(sx+1)) - math.Max(x0, float64(sx)))
					c := img.NRGBAAt(sx, sy)
					al := float64(c.A) / 255
					r += float64(c.R) * al * w
					g += float64(c.G) * al * w
					b += float64(c.B) * al * w
					a += al * w
					wsum += w
				}
			}
			if a == 0 {
				continue
			}
			out.SetNRGBA(x, y, color.NRGBA{uint8(math.Round(r / a)), uint8(math.Round(g / a)), uint8(math.Round(b / a)), uint8(math.Round(a / wsum * 255))})
		}
	}
	return out
}

func encode(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

func write(path string, data []byte) {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
}

// writeICO writes a Windows icon whose entries are PNG images (Vista and later).
func writeICO(path string, logo *image.NRGBA) {
	var images [][]byte
	for _, s := range icoSizes {
		images = append(images, encode(resize(logo, s)))
	}
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, [3]uint16{0, 1, uint16(len(icoSizes))})
	offset := 6 + 16*len(icoSizes)
	for i, s := range icoSizes {
		dim := uint8(s)
		if s >= 256 {
			dim = 0 // 0 means 256
		}
		b.Write([]byte{dim, dim, 0, 0})
		binary.Write(&b, binary.LittleEndian, [2]uint16{1, 32})
		binary.Write(&b, binary.LittleEndian, [2]uint32{uint32(len(images[i])), uint32(offset)})
		offset += len(images[i])
	}
	for _, im := range images {
		b.Write(im)
	}
	write(path, b.Bytes())
}

// writeICNS builds an iconset on a white rounded-square plate (the macOS look) and
// converts it with iconutil.
func writeICNS(path string, logo *image.NRGBA) {
	dir, err := os.MkdirTemp("", "packshare-iconset")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	set := filepath.Join(dir, "AppIcon.iconset")
	if err := os.Mkdir(set, 0o755); err != nil {
		log.Fatal(err)
	}
	plated := plate(logo, 1024)
	for _, s := range []int{16, 32, 64, 128, 256, 512, 1024} {
		data := encode(resize(plated, s))
		if s <= 512 {
			write(filepath.Join(set, fmt.Sprintf("icon_%dx%d.png", s, s)), data)
		}
		if s >= 32 {
			write(filepath.Join(set, fmt.Sprintf("icon_%dx%d@2x.png", s/2, s/2)), data)
		}
	}
	if output, err := exec.Command("iconutil", "-c", "icns", set, "-o", path).CombinedOutput(); err != nil {
		log.Fatalf("iconutil: %v: %s", err, output)
	}
}

// plate draws logo on a white rounded square that fills 80% of a size x size canvas.
func plate(logo *image.NRGBA, size int) *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	inset := float64(size) * 0.1
	side := float64(size) - 2*inset
	radius := side * 0.225
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			// Signed distance to a rounded rectangle, with a 1px soft edge.
			dx := math.Abs(float64(x)+0.5-float64(size)/2) - (side/2 - radius)
			dy := math.Abs(float64(y)+0.5-float64(size)/2) - (side/2 - radius)
			d := math.Hypot(math.Max(dx, 0), math.Max(dy, 0)) + math.Min(math.Max(dx, dy), 0) - radius
			if a := math.Max(0, math.Min(1, 0.5-d)); a > 0 {
				out.SetNRGBA(x, y, color.NRGBA{255, 255, 255, uint8(a * 255)})
			}
		}
	}
	inner := resize(logo, int(side*0.72))
	off := image.Pt((size-inner.Bounds().Dx())/2, (size-inner.Bounds().Dy())/2)
	draw.Draw(out, inner.Bounds().Add(off), inner, image.Point{}, draw.Over)
	return out
}
