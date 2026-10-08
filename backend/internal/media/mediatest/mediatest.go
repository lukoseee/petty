// Package mediatest builds sample photos and videos for tests.
package mediatest

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// JPEG returns a w×h JPEG. The left half is red and the right half blue, so
// tests can check orientation handling. With orientation > 0 an EXIF block
// carrying that orientation (and DateTimeOriginal = taken, if non-zero) is
// embedded.
func JPEG(t testing.TB, w, h, orientation int, taken time.Time) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.RGBA{R: 220, A: 255}
			if x >= w/2 {
				c = color.RGBA{B: 220, A: 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if orientation == 0 {
		return data
	}
	app1 := exifSegment(orientation, taken)
	// Insert APP1 right after SOI (FFD8).
	out := append([]byte{}, data[:2]...)
	out = append(out, app1...)
	return append(out, data[2:]...)
}

// exifSegment builds a minimal little-endian EXIF APP1 segment.
func exifSegment(orientation int, taken time.Time) []byte {
	le := binary.LittleEndian
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, le, uint16(42))
	_ = binary.Write(&tiff, le, uint32(8)) // IFD0 offset

	entry := func(tag, typ uint16, count, value uint32) {
		_ = binary.Write(&tiff, le, tag)
		_ = binary.Write(&tiff, le, typ)
		_ = binary.Write(&tiff, le, count)
		_ = binary.Write(&tiff, le, value)
	}
	hasDate := !taken.IsZero()
	n := uint16(1)
	if hasDate {
		n = 2
	}
	// IFD0 at 8: count(2) + n*12 + next(4)
	ifd0End := uint32(8 + 2 + int(n)*12 + 4)
	_ = binary.Write(&tiff, le, n)
	entry(0x0112, 3, 1, uint32(orientation&0xffff)) //nolint:gosec // 1-8. Orientation, SHORT (value left-justified)
	if hasDate {
		entry(0x8769, 4, 1, ifd0End) // ExifIFD pointer
	}
	_ = binary.Write(&tiff, le, uint32(0))
	if hasDate {
		// Exif IFD: 1 entry, DateTimeOriginal ASCII[20] stored after the IFD.
		dateOff := ifd0End + 2 + 12 + 4
		_ = binary.Write(&tiff, le, uint16(1))
		entry(0x9003, 2, 20, dateOff)
		_ = binary.Write(&tiff, le, uint32(0))
		tiff.WriteString(taken.Format("2006:01:02 15:04:05"))
		tiff.WriteByte(0)
	}
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2)) //nolint:gosec // small
	return append(seg, payload...)
}

// PNG returns a small PNG with transparency.
func PNG(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.NRGBA{G: 200, A: uint8(x * 255 / max(w-1, 1))}) //nolint:gosec // bounded
		}
	}
	var buf bytes.Buffer
	if err := encodePNG(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Video renders a short H.264 MP4 test pattern with ffmpeg. The test is
// skipped if ffmpeg is not installed.
func Video(t testing.TB, w, h int, seconds float64) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	path := filepath.Join(t.TempDir(), "v.mp4")
	size := strconv.Itoa(w) + "x" + strconv.Itoa(h)
	cmd := exec.CommandContext(context.Background(), "ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi",
		"-i", "testsrc=size="+size+":rate=15:duration="+strconv.FormatFloat(seconds, 'f', 2, 64),
		"-pix_fmt", "yuv420p", "-c:v", "libx264", "-metadata", "creation_time=2020-02-03T04:05:06Z", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
