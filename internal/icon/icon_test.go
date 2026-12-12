package icon

import (
	"bytes"
	"image/png"
	"testing"
)

func TestPNGPicksNextSizeUp(t *testing.T) {
	for want, ask := range map[int]int{16: 16, 20: 17, 32: 32, 48: 41, 256: 9999} {
		img, err := png.Decode(bytes.NewReader(PNG(ask)))
		if err != nil {
			t.Fatal(err)
		}
		if got := img.Bounds().Dx(); got != want {
			t.Errorf("PNG(%d) is %d px, want %d", ask, got, want)
		}
	}
}

func TestBGRAHasLogoPixels(t *testing.T) {
	px, size := BGRA(32)
	if size != 32 || len(px) != 32*32*4 {
		t.Fatalf("size %d, %d bytes", size, len(px))
	}
	if px[3] != 0 {
		t.Errorf("corner alpha = %d, want transparent", px[3])
	}
	opaque := 0
	for i := 3; i < len(px); i += 4 {
		if px[i] == 255 {
			opaque++
		}
	}
	if opaque < 100 {
		t.Errorf("only %d opaque pixels", opaque)
	}
}

func TestContainerFormats(t *testing.T) {
	if len(ICO) < 6 || ICO[2] != 1 || ICO[3] != 0 {
		t.Error("icon.ico is not an ICO file")
	}
	if !bytes.HasPrefix(ICNS, []byte("icns")) {
		t.Error("icon.icns is not an ICNS file")
	}
}
