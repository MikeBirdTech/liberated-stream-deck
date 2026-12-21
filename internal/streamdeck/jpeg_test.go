package streamdeck

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"testing"
)

// jpegLossLimit is the largest per-channel difference (of 255) allowed
// between a source pixel and the same pixel after the encoder's output has
// been decoded. With every quantization divisor at 1 the only loss is
// rounding, measured at 2 to 4 levels across flat artwork, hard color edges,
// and noise, in three independent decoders.
const jpegLossLimit = 4

func TestEncodeJPEGStoresColorAtFullResolution(t *testing.T) {
	encoded := mustEncodeJPEG(t, colorStripes(KeyImageWidth, KeyImageHeight), ImageJPEGQuality)

	frame := jpegSegments(t, encoded, 0xc0)
	if len(frame) != 15 {
		t.Fatalf("SOF0 payload is %d bytes, want 15", len(frame))
	}
	if height, width := binary.BigEndian.Uint16(frame[1:3]), binary.BigEndian.Uint16(frame[3:5]); width != KeyImageWidth || height != KeyImageHeight {
		t.Fatalf("SOF0 size = %dx%d, want %dx%d", width, height, KeyImageWidth, KeyImageHeight)
	}
	for component := range 3 {
		if sampling := frame[6+3*component+1]; sampling != 0x11 {
			t.Fatalf("component %d sampling factors = %#02x, want 0x11 (no subsampling)", component+1, sampling)
		}
	}

	decoded, err := jpeg.Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	ycbcr, ok := decoded.(*image.YCbCr)
	if !ok {
		t.Fatalf("decoded image is %T, want *image.YCbCr", decoded)
	}
	if ycbcr.SubsampleRatio != image.YCbCrSubsampleRatio444 {
		t.Fatalf("decoded subsample ratio = %v, want 4:4:4", ycbcr.SubsampleRatio)
	}
}

func TestEncodeJPEGIsNearLossless(t *testing.T) {
	for name, img := range map[string]image.Image{
		"one-pixel color stripes":   colorStripes(KeyImageWidth, KeyImageHeight),
		"colored artwork on paper":  paperArtwork(KeyImageWidth, KeyImageHeight),
		"gradient":                  gradient(TouchStripWidth, TouchStripHeight),
		"noise":                     noise(KeyImageWidth, KeyImageHeight),
		"size not a block multiple": noise(37, 53),
		"single pixel":              noise(1, 1),
		"black":                     solid(16, 16, color.RGBA{A: 0xff}),
		"white":                     solid(16, 16, color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}),
	} {
		t.Run(name, func(t *testing.T) {
			encoded := mustEncodeJPEG(t, img, ImageJPEGQuality)
			decoded, err := jpeg.Decode(bytes.NewReader(encoded))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got, want := decoded.Bounds().Size(), img.Bounds().Size(); got != want {
				t.Fatalf("decoded size = %v, want %v", got, want)
			}
			if loss := maxChannelDifference(img, decoded); loss > jpegLossLimit {
				t.Fatalf("worst channel difference = %d, want at most %d", loss, jpegLossLimit)
			}
		})
	}
}

// The stream must ask a decoder for nothing new except unsubsampled color:
// its quantization and Huffman tables are the ones the standard library
// writes, which the device has always been sent.
func TestEncodeJPEGUsesTheStandardTables(t *testing.T) {
	img := noise(KeyImageWidth, KeyImageHeight)
	for _, quality := range []int{100, 95, 90, 50, 10} {
		encoded := mustEncodeJPEG(t, img, quality)
		var standard bytes.Buffer
		if err := jpeg.Encode(&standard, img, &jpeg.Options{Quality: quality}); err != nil {
			t.Fatalf("standard encode: %v", err)
		}
		for name, marker := range map[string]byte{"quantization": 0xdb, "Huffman": 0xc4} {
			if !bytes.Equal(jpegSegments(t, encoded, marker), jpegSegments(t, standard.Bytes(), marker)) {
				t.Fatalf("quality %d: %s tables differ from the standard library's", quality, name)
			}
		}
	}
}

func TestEncodeJPEGAtFullQualityDividesByOne(t *testing.T) {
	tables := jpegSegments(t, mustEncodeJPEG(t, noise(16, 16), ImageJPEGQuality), 0xdb)
	if len(tables) != 2*(1+jpegBlockSamples) {
		t.Fatalf("DQT payload is %d bytes, want %d", len(tables), 2*(1+jpegBlockSamples))
	}
	for table := range 2 {
		for index, divisor := range tables[table*65+1 : table*65+65] {
			if divisor != 1 {
				t.Fatalf("table %d divisor %d = %d, want 1", table, index, divisor)
			}
		}
	}
}

func TestEncodeJPEGLowerQualityIsSmaller(t *testing.T) {
	img := noise(KeyImageWidth, KeyImageHeight)
	previous := len(mustEncodeJPEG(t, img, 100))
	for _, quality := range []int{90, 70, 50} {
		encoded := mustEncodeJPEG(t, img, quality)
		if _, err := jpeg.Decode(bytes.NewReader(encoded)); err != nil {
			t.Fatalf("quality %d: decode: %v", quality, err)
		}
		if len(encoded) >= previous {
			t.Fatalf("quality %d is %d bytes, not smaller than %d", quality, len(encoded), previous)
		}
		previous = len(encoded)
	}
}

func TestEncodeJPEGAcceptsAnyImageType(t *testing.T) {
	source := paperArtwork(64, 48)

	nrgba := image.NewNRGBA(source.Bounds())
	gray := image.NewGray(source.Bounds())
	for y := range 48 {
		for x := range 64 {
			nrgba.Set(x, y, source.At(x, y))
			gray.Set(x, y, source.At(x, y))
		}
	}
	// A view into a larger image, whose pixels do not start at the origin.
	larger := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := range 48 {
		for x := range 64 {
			larger.Set(x+21, y+13, source.At(x, y))
		}
	}
	view := larger.SubImage(image.Rect(21, 13, 21+64, 13+48))

	for name, img := range map[string]image.Image{"NRGBA": nrgba, "Gray": gray, "offset RGBA view": view} {
		t.Run(name, func(t *testing.T) {
			decoded, err := jpeg.Decode(bytes.NewReader(mustEncodeJPEG(t, img, ImageJPEGQuality)))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if loss := maxChannelDifference(img, decoded); loss > jpegLossLimit {
				t.Fatalf("worst channel difference = %d, want at most %d", loss, jpegLossLimit)
			}
		})
	}
}

func TestEncodeJPEGPutsTransparentPixelsOverBlack(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.SetNRGBA(x, y, color.NRGBA{R: 0xff, G: 0x80, B: 0x40, A: 0})
		}
	}
	decoded, err := jpeg.Decode(bytes.NewReader(mustEncodeJPEG(t, img, ImageJPEGQuality)))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if loss := maxChannelDifference(solid(16, 16, color.RGBA{A: 0xff}), decoded); loss > jpegLossLimit {
		t.Fatalf("transparent pixels are %d levels from black", loss)
	}
}

func TestEncodeJPEGRejectsUnusableImages(t *testing.T) {
	if _, err := encodeJPEG(nil, ImageJPEGQuality); err == nil {
		t.Fatal("nil image returned nil error")
	}
	if _, err := encodeJPEG(image.NewRGBA(image.Rect(0, 0, 0, 8)), ImageJPEGQuality); err == nil {
		t.Fatal("empty image returned nil error")
	}
}

func mustEncodeJPEG(t *testing.T, img image.Image, quality int) []byte {
	t.Helper()
	encoded, err := encodeJPEG(img, quality)
	if err != nil {
		t.Fatalf("encodeJPEG: %v", err)
	}
	return encoded
}

// jpegSegments returns the concatenated payloads of every segment with the
// given marker that precedes the entropy-coded data.
func jpegSegments(t *testing.T, data []byte, marker byte) []byte {
	t.Helper()
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		t.Fatal("JPEG does not start with SOI")
	}
	var payload []byte
	for offset := 2; offset+4 <= len(data); {
		if data[offset] != 0xff {
			t.Fatalf("expected a marker at offset %d, found %#02x", offset, data[offset])
		}
		length := int(binary.BigEndian.Uint16(data[offset+2 : offset+4]))
		if offset+2+length > len(data) {
			t.Fatalf("segment %#02x at offset %d overruns the data", data[offset+1], offset)
		}
		if data[offset+1] == marker {
			payload = append(payload, data[offset+4:offset+2+length]...)
		}
		if data[offset+1] == 0xda {
			break
		}
		offset += 2 + length
	}
	return payload
}

func maxChannelDifference(want, got image.Image) int {
	bounds, gotBounds := want.Bounds(), got.Bounds()
	worst := 0
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			wr, wg, wb, _ := want.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			gr, gg, gb, _ := got.At(gotBounds.Min.X+x, gotBounds.Min.Y+y).RGBA()
			for _, difference := range [3]int{
				int(wr>>8) - int(gr>>8),
				int(wg>>8) - int(gg>>8),
				int(wb>>8) - int(gb>>8),
			} {
				worst = max(worst, max(difference, -difference))
			}
		}
	}
	return worst
}

func solid(width, height int, fill color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, fill)
		}
	}
	return img
}

// colorStripes alternates saturated colors of similar brightness one pixel
// apart: detail that exists only in color, which half-resolution chroma
// cannot hold.
func colorStripes(width, height int) *image.RGBA {
	colors := [2]color.RGBA{{R: 0xd0, G: 0x20, B: 0x20, A: 0xff}, {R: 0x20, G: 0x50, B: 0xe0, A: 0xff}}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, colors[(x+y/8)%2])
		}
	}
	return img
}

// paperArtwork is the kind of frame a controller sends: a flat light
// background, dark and colored shapes with hard edges, and thin lines.
func paperArtwork(width, height int) *image.RGBA {
	paper := color.RGBA{R: 0xf6, G: 0xf5, B: 0xee, A: 0xff}
	ink := color.RGBA{R: 0x27, G: 0x2c, B: 0x24, A: 0xff}
	rust := color.RGBA{R: 0xac, G: 0x4c, B: 0x37, A: 0xff}
	img := solid(width, height, paper)
	for y := range height {
		for x := range width {
			switch {
			case x > width/8 && x < width/2 && y > height/6 && y < height/3:
				img.SetRGBA(x, y, rust)
			case y == height/2 || x == 2*width/3:
				img.SetRGBA(x, y, ink)
			case y > 2*height/3 && (x/3)%2 == 0:
				img.SetRGBA(x, y, rust)
			}
		}
	}
	return img
}

func gradient(width, height int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{
				R: byte(255 * x / max(width-1, 1)),
				G: byte(255 * y / max(height-1, 1)),
				B: byte(255 * (width - 1 - x) / max(width-1, 1)),
				A: 0xff,
			})
		}
	}
	return img
}

// noise is the hardest input for the entropy coder: every coefficient is
// large, so it exercises long codes, runs, and marker stuffing.
func noise(width, height int) *image.RGBA {
	random := rand.New(rand.NewSource(int64(width)<<16 | int64(height)))
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{
				R: byte(random.Intn(256)), G: byte(random.Intn(256)), B: byte(random.Intn(256)), A: 0xff,
			})
		}
	}
	return img
}
