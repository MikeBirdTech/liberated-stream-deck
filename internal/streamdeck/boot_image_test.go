package streamdeck

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"runtime"
	"testing"
)

func TestSetStandbyImageWrites089ChunkedFrames(t *testing.T) {
	fake := &fakeHIDDevice{}
	deck := newPlus(fake)
	img := image.NewNRGBA(image.Rect(0, 0, StandbyImageWidth, StandbyImageHeight))
	if err := deck.SetStandbyImage(img); err != nil {
		t.Fatalf("SetStandbyImage: %v", err)
	}
	if len(fake.writes) == 0 {
		t.Fatal("no HID writes")
	}
	var payload []byte
	for index, report := range fake.writes {
		if len(report) != outputReportSize {
			t.Fatalf("write %d size = %d, want %d", index, len(report), outputReportSize)
		}
		if report[0] != 0x02 || report[1] != bootImageCommand || report[2] != bootImageTarget {
			t.Fatalf("write %d header = %02x %02x %02x, want 02 09 05", index, report[0], report[1], report[2])
		}
		done := report[3] == 0x01
		idx := binary.LittleEndian.Uint16(report[4:6])
		size := int(binary.LittleEndian.Uint16(report[6:8]))
		if idx != uint16(index) {
			t.Fatalf("write %d chunk index = %d", index, idx)
		}
		if size <= 0 || size > imageChunkSize {
			t.Fatalf("write %d chunk size = %d, want 1..%d", index, size, imageChunkSize)
		}
		if index < len(fake.writes)-1 && done {
			t.Fatalf("write %d marked done before final chunk", index)
		}
		if index == len(fake.writes)-1 && !done {
			t.Fatalf("final chunk missing done flag")
		}
		payload = append(payload, report[8:8+size]...)
	}
	if !bytes.HasPrefix(payload, []byte{0xff, 0xd8}) {
		t.Fatalf("payload does not start with JPEG magic: %02x %02x", payload[0], payload[1])
	}
	decoded, err := jpeg.Decode(bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("reassembled payload is not a valid JPEG: %v", err)
	}
	if b := decoded.Bounds(); b.Dx() != StandbyImageWidth || b.Dy() != StandbyImageHeight {
		t.Fatalf("decoded image = %v, want 800x480", b)
	}
}

func TestSetStandbyImageRejectsInvalidSizeWithoutWriting(t *testing.T) {
	for _, img := range []image.Image{
		nil,
		image.NewNRGBA(image.Rect(0, 0, StandbyImageWidth-1, StandbyImageHeight)),
		image.NewNRGBA(image.Rect(0, 0, StandbyImageWidth, StandbyImageHeight-1)),
	} {
		fake := &fakeHIDDevice{}
		deck := newPlus(fake)
		if err := deck.SetStandbyImage(img); err == nil {
			t.Fatal("SetStandbyImage returned nil error for invalid image")
		}
		if len(fake.writes) != 0 {
			t.Fatalf("invalid image produced %d HID writes", len(fake.writes))
		}
	}
}

func TestUploadBootImageScalesSmallSource(t *testing.T) {
	fake := &fakeHIDDevice{}
	deck := newPlus(fake)
	small := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	if err := deck.UploadBootImage(small); err != nil {
		t.Fatalf("UploadBootImage: %v", err)
	}
	var payload []byte
	for _, report := range fake.writes {
		size := int(binary.LittleEndian.Uint16(report[6:8]))
		payload = append(payload, report[8:8+size]...)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if b := decoded.Bounds(); b.Dx() != BootImageWidth || b.Dy() != BootImageHeight {
		t.Fatalf("scaled image = %v, want 800x480", b)
	}
	if c := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); c == (color.NRGBA{}) {
		t.Fatal("scaled image is not opaque-filled")
	}
}

func TestUploadBootImageRejectsNilWithoutWriting(t *testing.T) {
	fake := &fakeHIDDevice{}
	deck := newPlus(fake)
	if err := deck.UploadBootImage(nil); err == nil {
		t.Fatal("UploadBootImage(nil) returned nil error")
	}
	if len(fake.writes) != 0 {
		t.Fatalf("nil image produced %d HID writes", len(fake.writes))
	}
}

func TestScaleImagePassthroughOnExactSize(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, BootImageWidth, BootImageHeight))
	if got := ScaleImage(img, BootImageWidth, BootImageHeight); got != image.Image(img) {
		t.Fatal("exact-size source should be returned unchanged")
	}
}

// Shrinking must average the source pixels behind each output pixel. A
// scaler that samples only a couple of them drops thin lines entirely: here
// every third column is white, so the true result is a uniform third-gray,
// while skipping the white columns would give black.
func TestScaleImageAveragesWhenShrinking(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3*KeyImageWidth, 3*KeyImageHeight))
	for y := range src.Bounds().Dy() {
		for x := range src.Bounds().Dx() {
			shade := uint8(0)
			if x%3 == 0 {
				shade = 0xff
			}
			src.SetRGBA(x, y, color.RGBA{R: shade, G: shade, B: shade, A: 0xff})
		}
	}
	scaled := ScaleImage(src, KeyImageWidth, KeyImageHeight)
	if got := scaled.Bounds().Size(); got != (image.Point{X: KeyImageWidth, Y: KeyImageHeight}) {
		t.Fatalf("scaled size = %v", got)
	}
	const want, tolerance = 0xff / 3, 25
	for y := range KeyImageHeight {
		for x := range KeyImageWidth {
			r, _, _, _ := scaled.At(x, y).RGBA()
			if got := int(r >> 8); got < want-tolerance || got > want+tolerance {
				t.Fatalf("pixel (%d,%d) = %d, want %d within %d", x, y, got, want, tolerance)
			}
		}
	}
}

// The Catmull-Rom filter would need a 488 MiB buffer for 800 output columns
// of 20000 source rows.
func TestScaleImageBoundsItsMemoryForATallSource(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 8, 20000))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	ScaleImage(src, StandbyImageWidth, StandbyImageHeight)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16<<20 {
		t.Fatalf("scaling a tall source allocated %d MiB, want under 16", allocated>>20)
	}
}

func TestStandbyJPEGUsesFullQualityWhenItFits(t *testing.T) {
	encoded, err := encodeStandbyJPEG(paperArtwork(StandbyImageWidth, StandbyImageHeight))
	if err != nil {
		t.Fatalf("encodeStandbyJPEG: %v", err)
	}
	if len(encoded) > standbyJPEGLimit {
		t.Fatalf("flat artwork is %d bytes, over the %d limit", len(encoded), standbyJPEGLimit)
	}
	if divisor := largestJPEGDivisor(t, encoded); divisor != 1 {
		t.Fatalf("largest quantization divisor = %d, want 1 (full quality)", divisor)
	}
}

func TestStandbyJPEGLowersQualityOnlyToFitTheLimit(t *testing.T) {
	// Fine grain over a smooth image: too large at full quality, like a
	// detailed photograph, but well inside the limit at a lower one.
	img := gradient(StandbyImageWidth, StandbyImageHeight)
	grain := noise(StandbyImageWidth, StandbyImageHeight)
	for offset := range img.Pix {
		if offset%4 != 3 {
			img.Pix[offset] = byte(min(max(int(img.Pix[offset])+int(grain.Pix[offset]%25)-12, 0), 255))
		}
	}
	full, err := encodeJPEG(img, ImageJPEGQuality)
	if err != nil {
		t.Fatalf("encodeJPEG: %v", err)
	}
	if len(full) <= standbyJPEGLimit {
		t.Fatalf("test image is only %d bytes at full quality; it must exceed %d", len(full), standbyJPEGLimit)
	}

	encoded, err := encodeStandbyJPEG(img)
	if err != nil {
		t.Fatalf("encodeStandbyJPEG: %v", err)
	}
	if len(encoded) > standbyJPEGLimit {
		t.Fatalf("standby JPEG is %d bytes, over the %d limit", len(encoded), standbyJPEGLimit)
	}
	// The next quality up must not have fit, or quality was given away.
	divisor := largestJPEGDivisor(t, encoded)
	for quality := ImageJPEGQuality; quality >= standbyJPEGQualityFloor; quality -= standbyJPEGQualityStep {
		candidate, err := encodeJPEG(img, quality)
		if err != nil {
			t.Fatalf("encodeJPEG: %v", err)
		}
		if largestJPEGDivisor(t, candidate) == divisor {
			break
		}
		if len(candidate) <= standbyJPEGLimit {
			t.Fatalf("quality %d fits in %d bytes but a lower quality was used", quality, len(candidate))
		}
	}
}

// Pure noise is still over the limit at quality 50.
func TestStandbyJPEGNeverExceedsTheLimit(t *testing.T) {
	encoded, err := encodeStandbyJPEG(noise(StandbyImageWidth, StandbyImageHeight))
	if err != nil {
		t.Fatalf("encodeStandbyJPEG: %v", err)
	}
	if len(encoded) > standbyJPEGLimit {
		t.Fatalf("standby JPEG is %d bytes, over the %d limit", len(encoded), standbyJPEGLimit)
	}
}

func largestJPEGDivisor(t *testing.T, encoded []byte) byte {
	t.Helper()
	tables := jpegSegments(t, encoded, 0xdb)
	if len(tables) != 2*(1+jpegBlockSamples) {
		t.Fatalf("DQT payload is %d bytes, want %d", len(tables), 2*(1+jpegBlockSamples))
	}
	largest := byte(0)
	for table := range 2 {
		for _, divisor := range tables[table*65+1 : table*65+65] {
			largest = max(largest, divisor)
		}
	}
	return largest
}
