# Image fidelity: the best picture a controller can put on the deck

This is the reference for anyone rendering images for the deck, whether a
controller speaking the bridge protocol or code calling the library.
It says what the device can show, what to send to reach that, and exactly what
happens to an image between the controller and the screen.

## The short version

Send every image as a **PNG at the exact native size of its surface, opaque,
8-bit RGB**:

| Surface | Wire field | Native size |
| --- | --- | --- |
| Plus key | `image`, `visual.rest`, every `frames[]` entry | 120×120 |
| Mini key | the same fields | 80×80 |
| Plus touch strip, whole | `strip.image` | 800×100 |
| Plus touch strip, patch | `strip.regions[]` | its own size, placed at `x`,`y` inside 800×100 |
| Plus standby frame | `boot_image` | 800×480 |

An image sent that way reaches the device with its pixels untouched except for
one unavoidable JPEG encode on the Plus, which is tuned to change each color
channel by at most 4 levels out of 255. On the Mini nothing is lost at all.

The native sizes are the ceiling. They are the pixels the device has; there is
no higher-resolution mode to switch on, and a larger image does not show more
detail. It is shrunk to the native size.

## What happens to an image

1. **Decode.** The bridge decodes the base64 payload as PNG or JPEG. The
   format is detected from the data; `mime_type` is informational.
2. **Size.** An image that already has the native size is passed on
   unchanged: no resampling, no filtering. Any other size is resampled to the
   native size with a Catmull-Rom filter and **stretched to fit**, so a
   different aspect ratio is distorted, not cropped or letterboxed. A source
   so tall that the filter would need more than 128 MiB of working memory
   (about 5,000 rows for an 800-pixel-wide target) is resampled with a
   coarser bilinear approximation instead. Strip patches are never resized;
   their own dimensions are the patch size.
3. **Encode.**
   - Plus: one baseline JPEG at quality 100 with color stored at full
     resolution (4:4:4).
   - Mini: an uncompressed 24-bit BMP. Lossless.
4. **Upload** over USB HID in 1024-byte reports.

Decoded frames are cached by `revision`, so steps 1 and 2 run once per
distinct image.

## What to send

- **PNG, not JPEG.** PNG is lossless, so the single encode in step 3 is the
  only loss in the whole path. A JPEG payload is decoded and encoded again;
  the artifacts it already has are kept faithfully, they are not removed.
- **The exact native size.** This is the only way to decide every pixel
  yourself. Render text and line art directly at native size with your own
  anti-aliasing. Sending a larger image and letting the bridge shrink it
  works, but you give up control of the result and gain no detail.
- **Opaque.** The device has no transparency. A transparent pixel is drawn
  over black; a partly transparent one is darkened toward black.
- **8-bit sRGB.** There is no color management: embedded ICC profiles are
  ignored and 16-bit PNGs are reduced to 8 bits. The numbers in the file are
  the numbers sent.
- **Nothing else changes the pixels.** The bridge adds no border, label, or
  overlay to a controller-supplied image. The one exception is the generic
  press effect, which only applies to a key whose `visual` has no `press`
  frames of its own.

## How close the result is

The Plus accepts images only as JPEG, so one lossy step cannot be avoided. The
question is how much it costs. Measured on frames drawn by this repository's
own renderer (`internal/render`): three keys, two touch strips, and an 800×480
frame assembled from the demo's keys and strip. Each source pixel is compared
with the decoded JPEG:

| Frame | | Worst channel error (of 255) | Pixels off by more than 2 levels | JPEG size | HID reports |
| --- | --- | ---: | ---: | ---: | ---: |
| Key, dark label on light | before | 14 | 8.5% | 2.1 kB | 3 |
| | now | 2 | 0% | 3.8 kB | 4 |
| Key, light label on color | before | 61 | 16.6% | 2.0 kB | 2 |
| | now | 2 | 0% | 5.4 kB | 6 |
| Key, demo key with selection border | before | 113 | 45.0% | 4.0 kB | 4 |
| | now | 2 | 0% | 10.0 kB | 10 |
| Touch strip, demo overview | before | 20 | 18.4% | 12.3 kB | 13 |
| | now | 3 | 0.01% | 29.6 kB | 30 |
| Touch strip, light theme | before | 81 | 30.4% | 16.5 kB | 17 |
| | now | 4 | 0.01% | 50.6 kB | 50 |
| 800×480 frame, demo keys and strip | before | 122 | 11.8% | 40.7 kB | 41 |
| | now | 3 | 0.01% | 98.4 kB | 97 |

"Before" is the encoder this project used until this change: the Go standard
library at quality 90 (92 for the standby frame). "Now" is the encoder in
`internal/streamdeck/jpeg.go` at quality 100.

Two things were being lost, and quality alone only fixes one of them:

- **Quantization.** Quality 90 rounds away fine detail. Quality 100 divides
  by 1, which leaves only rounding error.
- **Color resolution.** The standard library encoder always stores color at
  half resolution in both directions (4:2:0), whatever quality it is given.
  On a 120×120 key that leaves 60×60 color samples, which blurs the edge of
  anything colored. This is why the frames with the most color above were
  the worst, and why the standard encoder at quality 100 still left the demo
  key 104 levels off, with 10% of its pixels off by more than 2 levels. The
  new encoder stores color for every pixel.

The remaining error of 2 to 4 levels is the floor of the JPEG format: values
are rounded once on the way in and once in the decoder. The output was checked
in three independent decoders (Go, libjpeg-turbo, Apple ImageIO), on the
frames above, on noise, and on sizes that are not a multiple of 8. All three
decode it without warnings and agree to within 4 levels of the source.

### Verified on a physical deck?

**Not yet.** The stream is ordinary baseline JPEG and differs from what the
device has always been sent in exactly one structural way (unsubsampled
color, the simplest layout the format has), but the Plus firmware has not
been shown a 4:4:4 image by this project until now. Row `PLUS-FIDELITY` in
[the physical-testing runbook](manual-test-plan.md) is the check. Until it
passes, treat on-device rendering as unconfirmed.

## What it costs

Better pictures are bigger files, and every 1016 bytes is one more HID report
to write:

| Content | Key (120×120) | Strip (800×100) | Standby (800×480) |
| --- | ---: | ---: | ---: |
| Flat artwork, as measured above | 4 to 10 reports | 30 to 50 | 97 |
| Worst case (pure noise) | 59 reports | 336 | capped, see below |

A photograph sits between the two rows. Flat artwork with text, the usual
content, costs two to three times what it did. Write pacing is unchanged: the
minimum gap between key writes and between strip operations is the same, so
the extra bytes lengthen each write and do not add writes. The time one write
takes at these sizes has not been measured on hardware.

If a controller animates several keys at once with photographic frames, the
larger writes are where it would first show, as frames coalescing sooner (see
[the visual protocol](bridge-visual-protocol.md), section 4).

### The standby frame is capped

The standby frame is the one image the device stores in flash. It is encoded
at quality 100 like everything else, unless that JPEG would be larger than
256 KiB; then the quality is lowered in steps of 5 until it fits. Flat
artwork is well below the cap (98 kB above) and is not affected; a detailed
photograph is stored at a lower quality. A frame that fits at no quality is
refused, so nothing larger than the cap is written.

The cap is a precaution, not a measured firmware limit. This project has not
tested a larger frame on that store, and it is the one place a mistake would
outlast a
replug.

## Limits this does not change

- **The panel.** 120×120 pixels per key on the Plus, 80×80 on the Mini,
  800×100 for the strip. Its color depth, sharpness, and viewing angle are
  hardware. Software cannot add pixels.
- **JPEG on the Plus.** The Plus image commands take JPEG and nothing else,
  so the 2 to 4 level rounding above is as close as this path gets.
- **One second per response.** The bridge gives each controller response one
  second to arrive in full, images included. Send a frame's pixels
  once and refer to it by `revision` afterwards (an animation or press frame
  may carry `revision` alone) to keep responses small.
- **The fallback renderer.** A key with no decodable image is drawn by the
  bridge from its `label`, `bg`, and `fg` in a fixed bitmap font. That exists
  so nothing is ever blank; it is not meant to look good. Supply an image.

## For library callers

`SetKeyImage`, `SetTouchStripImage`, `SetLCDImage`, and `SetStandbyImage`
require the exact native size and never resample. `SetPartialWindowImage`
uses the image's own bounds. All of them encode with
`streamdeck.ImageJPEGQuality` (100) on the Plus.

`streamdeck.ScaleImage(src, width, height)` is the resampler from step 2: it
returns `src` itself when the size already matches and a resampled,
stretched copy otherwise, with the filter step 2 describes. `UploadBootImage`
(deprecated) and the
`deckboot` image flags call it for you.
