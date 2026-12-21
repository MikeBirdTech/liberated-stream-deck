package streamdeck

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"math"
)

// The Plus only accepts JPEG, so one lossy encode is unavoidable. This
// encoder exists to make that one step as close to lossless as the format
// allows. The standard library encoder cannot: it always stores color at half
// resolution in both directions (4:2:0 chroma subsampling), which smears the
// edge of anything colored on a 120x120 key however high its quality is set.
//
// encodeJPEG differs from the standard library encoder in three ways, and
// only these three:
//
//   - every component is stored at full resolution (4:4:4);
//   - the color conversion and the DCT run in floating point, so a sample is
//     rounded once, at quantization, instead of at every stage;
//   - nothing else. The stream is still baseline sequential JPEG with the
//     same segment order (SOI, DQT, SOF0, DHT, SOS, EOI), the same Annex K
//     Huffman tables, and the same quality-to-quantization mapping, so a
//     decoder that accepts the standard library's output is asked for
//     nothing it does not already do except unsubsampled chroma.

const (
	// ImageJPEGQuality is the JPEG quality of every image this package
	// uploads. At 100 every quantization divisor is 1, so the only loss left
	// is rounding: a decoded pixel is within a few levels (of 255) of its
	// source in each channel.
	ImageJPEGQuality = 100

	jpegBlockSamples = 64
)

// jpegZigZag maps a zig-zag position to its natural (row-major) position.
var jpegZigZag = [jpegBlockSamples]int{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

// jpegBaseQuant holds the luminance and chrominance quantization tables of
// ITU-T T.81 Annex K.1, in zig-zag order. They are scaled by quality.
var jpegBaseQuant = [2][jpegBlockSamples]byte{
	{
		16, 11, 12, 14, 12, 10, 16, 14,
		13, 14, 18, 17, 16, 19, 24, 40,
		26, 24, 22, 22, 24, 49, 35, 37,
		29, 40, 58, 51, 61, 60, 57, 51,
		56, 55, 64, 72, 92, 78, 64, 68,
		87, 69, 55, 56, 80, 109, 81, 87,
		95, 98, 103, 104, 103, 62, 77, 113,
		121, 112, 100, 120, 92, 101, 103, 99,
	},
	{
		17, 18, 18, 24, 21, 24, 47, 26,
		26, 47, 99, 66, 56, 66, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
		99, 99, 99, 99, 99, 99, 99, 99,
	},
}

// jpegHuffmanSpec is one Huffman table: count[i] codes of length i+1 bits,
// assigned to value in order.
type jpegHuffmanSpec struct {
	// class is the DHT table class and destination byte: 0x00/0x01 for the
	// luminance/chrominance DC tables, 0x10/0x11 for the AC tables.
	class byte
	count [16]byte
	value []byte
}

// jpegHuffmanSpecs are the typical tables of ITU-T T.81 Annex K.3, in the
// order they are written: luminance DC and AC, chrominance DC and AC.
var jpegHuffmanSpecs = [4]jpegHuffmanSpec{
	{
		class: 0x00,
		count: [16]byte{0, 1, 5, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0},
		value: []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
	},
	{
		class: 0x10,
		count: [16]byte{0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 125},
		value: []byte{
			0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12,
			0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07,
			0x22, 0x71, 0x14, 0x32, 0x81, 0x91, 0xa1, 0x08,
			0x23, 0x42, 0xb1, 0xc1, 0x15, 0x52, 0xd1, 0xf0,
			0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0a, 0x16,
			0x17, 0x18, 0x19, 0x1a, 0x25, 0x26, 0x27, 0x28,
			0x29, 0x2a, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39,
			0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49,
			0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59,
			0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
			0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79,
			0x7a, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
			0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98,
			0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
			0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6,
			0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3, 0xc4, 0xc5,
			0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4,
			0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda, 0xe1, 0xe2,
			0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea,
			0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
			0xf9, 0xfa,
		},
	},
	{
		class: 0x01,
		count: [16]byte{0, 3, 1, 1, 1, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0},
		value: []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
	},
	{
		class: 0x11,
		count: [16]byte{0, 2, 1, 2, 4, 4, 3, 4, 7, 5, 4, 4, 0, 1, 2, 119},
		value: []byte{
			0x00, 0x01, 0x02, 0x03, 0x11, 0x04, 0x05, 0x21,
			0x31, 0x06, 0x12, 0x41, 0x51, 0x07, 0x61, 0x71,
			0x13, 0x22, 0x32, 0x81, 0x08, 0x14, 0x42, 0x91,
			0xa1, 0xb1, 0xc1, 0x09, 0x23, 0x33, 0x52, 0xf0,
			0x15, 0x62, 0x72, 0xd1, 0x0a, 0x16, 0x24, 0x34,
			0xe1, 0x25, 0xf1, 0x17, 0x18, 0x19, 0x1a, 0x26,
			0x27, 0x28, 0x29, 0x2a, 0x35, 0x36, 0x37, 0x38,
			0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48,
			0x49, 0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58,
			0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68,
			0x69, 0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78,
			0x79, 0x7a, 0x82, 0x83, 0x84, 0x85, 0x86, 0x87,
			0x88, 0x89, 0x8a, 0x92, 0x93, 0x94, 0x95, 0x96,
			0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5,
			0xa6, 0xa7, 0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4,
			0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3,
			0xc4, 0xc5, 0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2,
			0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda,
			0xe2, 0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9,
			0xea, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
			0xf9, 0xfa,
		},
	},
}

// jpegHuffmanCode is the code and bit length assigned to one symbol.
type jpegHuffmanCode struct {
	code uint32
	size uint
}

// jpegHuffmanCodes holds the canonical codes of jpegHuffmanSpecs by symbol.
var jpegHuffmanCodes [4][256]jpegHuffmanCode

// jpegCosine[u][x] is the one-dimensional DCT-II basis, scaled so that
// applying it along both axes yields the JPEG forward transform.
var jpegCosine [8][8]float64

func init() {
	for table, spec := range jpegHuffmanSpecs {
		code, symbol := uint32(0), 0
		for length := 1; length <= 16; length++ {
			for range int(spec.count[length-1]) {
				jpegHuffmanCodes[table][spec.value[symbol]] = jpegHuffmanCode{code: code, size: uint(length)}
				code++
				symbol++
			}
			code <<= 1
		}
	}
	for u := range 8 {
		scale := 0.5
		if u == 0 {
			scale = 0.5 / math.Sqrt2
		}
		for x := range 8 {
			jpegCosine[u][x] = scale * math.Cos(float64(2*x+1)*float64(u)*math.Pi/16)
		}
	}
}

// jpegQuantTables scales the Annex K.1 tables by quality the way libjpeg and
// the standard library do. The result is in zig-zag order.
func jpegQuantTables(quality int) [2][jpegBlockSamples]byte {
	quality = min(max(quality, 1), 100)
	scale := 200 - 2*quality
	if quality < 50 {
		scale = 5000 / quality
	}
	var tables [2][jpegBlockSamples]byte
	for table := range jpegBaseQuant {
		for index, base := range jpegBaseQuant[table] {
			tables[table][index] = byte(min(max((int(base)*scale+50)/100, 1), 255))
		}
	}
	return tables
}

// encodeJPEG encodes img as a baseline JPEG with full-resolution color at the
// given quality (1 through 100). Transparent pixels are encoded over black.
func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("image is nil")
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("image has empty bounds %v", bounds)
	}
	if width > math.MaxUint16 || height > math.MaxUint16 {
		return nil, fmt.Errorf("image is %dx%d, JPEG allows at most %dx%d", width, height, math.MaxUint16, math.MaxUint16)
	}

	quant := jpegQuantTables(quality)
	e := jpegEncoder{}
	e.out.Grow(width*height/2 + 1024)

	e.out.Write([]byte{0xff, 0xd8})

	e.segment(0xdb, 2*(1+jpegBlockSamples))
	for table := range quant {
		e.out.WriteByte(byte(table))
		e.out.Write(quant[table][:])
	}

	e.segment(0xc0, 6+3*3)
	e.out.Write([]byte{
		8, // bits per sample
		byte(height >> 8), byte(height),
		byte(width >> 8), byte(width),
		3,          // components
		1, 0x11, 0, // Y: no subsampling, luminance quantization
		2, 0x11, 1, // Cb: no subsampling, chrominance quantization
		3, 0x11, 1, // Cr
	})

	huffmanLength := 0
	for _, spec := range jpegHuffmanSpecs {
		huffmanLength += 1 + len(spec.count) + len(spec.value)
	}
	e.segment(0xc4, huffmanLength)
	for _, spec := range jpegHuffmanSpecs {
		e.out.WriteByte(spec.class)
		e.out.Write(spec.count[:])
		e.out.Write(spec.value)
	}

	e.segment(0xda, 1+3*2+3)
	e.out.Write([]byte{
		3,       // components in this scan
		1, 0x00, // Y: luminance DC and AC tables
		2, 0x11, // Cb: chrominance DC and AC tables
		3, 0x11, // Cr
		0, 63, 0, // the whole spectrum, no successive approximation
	})
	e.scan(opaqueRGBA(img), &quant)

	e.out.Write([]byte{0xff, 0xd9})
	return e.out.Bytes(), nil
}

// opaqueRGBA returns img as RGBA pixels. Go stores RGBA premultiplied by
// alpha, which is the same as compositing the image over black.
func opaqueRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba
	}
	bounds := img.Bounds()
	rgba := image.NewRGBA(bounds)
	draw.Draw(rgba, bounds, img, bounds.Min, draw.Src)
	return rgba
}

type jpegEncoder struct {
	out bytes.Buffer
	// accumulator holds pending bits that do not yet fill a byte.
	accumulator uint32
	pending     uint
}

// segment writes a marker and the length of the payload that follows it.
func (e *jpegEncoder) segment(marker byte, payload int) {
	length := payload + 2
	e.out.Write([]byte{0xff, marker, byte(length >> 8), byte(length)})
}

// emit appends the low size bits of bits to the entropy-coded data. A 0xff
// data byte is followed by a zero so it cannot be read as a marker.
func (e *jpegEncoder) emit(bits uint32, size uint) {
	e.accumulator = e.accumulator<<size | bits&(1<<size-1)
	e.pending += size
	for e.pending >= 8 {
		e.pending -= 8
		b := byte(e.accumulator >> e.pending)
		e.out.WriteByte(b)
		if b == 0xff {
			e.out.WriteByte(0x00)
		}
	}
	e.accumulator &= 1<<e.pending - 1
}

func (e *jpegEncoder) emitSymbol(table int, symbol byte) {
	code := jpegHuffmanCodes[table][symbol]
	e.emit(code.code, code.size)
}

// emitValue writes a run/size symbol followed by the magnitude bits of value
// (ITU-T T.81 F.1.2): a negative value is stored as value-1 in its low bits.
func (e *jpegEncoder) emitValue(table int, run int, value int32) {
	magnitude, bits := value, value
	if value < 0 {
		magnitude, bits = -value, value-1
	}
	size := uint(0)
	for ; magnitude > 0; magnitude >>= 1 {
		size++
	}
	e.emitSymbol(table, byte(run<<4)|byte(size))
	if size > 0 {
		e.emit(uint32(bits), size)
	}
}

// scan writes the interleaved entropy-coded data: for each 8x8 block, in
// raster order, its Y, Cb, and Cr coefficients. Blocks that overhang the
// right or bottom edge repeat the last column or row.
func (e *jpegEncoder) scan(img *image.RGBA, quant *[2][jpegBlockSamples]byte) {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	var components [3][jpegBlockSamples]float64
	var previousDC [3]int32

	for blockY := 0; blockY < height; blockY += 8 {
		for blockX := 0; blockX < width; blockX += 8 {
			for row := range 8 {
				y := min(blockY+row, height-1)
				for column := range 8 {
					x := min(blockX+column, width-1)
					offset := y*img.Stride + x*4
					r := float64(img.Pix[offset])
					g := float64(img.Pix[offset+1])
					b := float64(img.Pix[offset+2])
					sample := row*8 + column
					// JFIF full-range BT.601, with the luminance already
					// shifted to be centered on zero like the chrominance.
					components[0][sample] = 0.299*r + 0.587*g + 0.114*b - 128
					components[1][sample] = -0.168735892*r - 0.331264108*g + 0.5*b
					components[2][sample] = 0.5*r - 0.418687589*g - 0.081312411*b
				}
			}
			for component := range components {
				table := min(component, 1)
				previousDC[component] = e.block(&components[component], &quant[table], table, previousDC[component])
			}
		}
	}

	// Fill the last byte with one bits, as the format requires.
	if e.pending > 0 {
		e.emit(0x7f, 8-e.pending)
	}
}

// block transforms, quantizes, and entropy-codes one 8x8 block, returning its
// quantized DC coefficient. table selects luminance (0) or chrominance (1).
func (e *jpegEncoder) block(samples *[jpegBlockSamples]float64, quant *[jpegBlockSamples]byte, table int, previousDC int32) int32 {
	forwardDCT(samples)
	dcTable, acTable := 2*table, 2*table+1

	// Baseline JPEG limits a DC difference to 11 magnitude bits and an AC
	// coefficient to 10. 8-bit input stays inside both (a DC coefficient
	// spans -1024..1016); the clamps only guard the bitstream against a
	// rounding surprise.
	dc := jpegQuantize(samples[0], quant[0], 1024)
	e.emitValue(dcTable, 0, min(max(dc-previousDC, -2047), 2047))

	run := 0
	for zigzag := 1; zigzag < jpegBlockSamples; zigzag++ {
		ac := jpegQuantize(samples[jpegZigZag[zigzag]], quant[zigzag], 1023)
		if ac == 0 {
			run++
			continue
		}
		for ; run > 15; run -= 16 {
			e.emitSymbol(acTable, 0xf0)
		}
		e.emitValue(acTable, run, ac)
		run = 0
	}
	if run > 0 {
		e.emitSymbol(acTable, 0x00)
	}
	return dc
}

func jpegQuantize(coefficient float64, divisor byte, limit int32) int32 {
	return min(max(int32(math.Round(coefficient/float64(divisor))), -limit), limit)
}

// forwardDCT replaces an 8x8 block of samples with its DCT coefficients, both
// in natural order.
func forwardDCT(block *[jpegBlockSamples]float64) {
	var rows [jpegBlockSamples]float64
	for y := range 8 {
		for u := range 8 {
			sum := 0.0
			for x := range 8 {
				sum += block[8*y+x] * jpegCosine[u][x]
			}
			rows[8*y+u] = sum
		}
	}
	for u := range 8 {
		for v := range 8 {
			sum := 0.0
			for y := range 8 {
				sum += rows[8*y+u] * jpegCosine[v][y]
			}
			block[8*v+u] = sum
		}
	}
}
