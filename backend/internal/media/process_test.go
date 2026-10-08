package media_test

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"unicloud/internal/media"
	"unicloud/internal/media/mediatest"
)

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDetectMIME(t *testing.T) {
	jpg := mediatest.JPEG(t, 8, 8, 0, time.Time{})
	ftyp := func(brand string) []byte {
		return append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p'}, []byte(brand+"\x00\x00\x00\x00mif1")...)
	}
	cases := []struct {
		head []byte
		name string
		want string
		ok   bool
	}{
		{jpg, "x.bin", "image/jpeg", true},
		{mediatest.PNG(t, 4, 4), "x", "image/png", true},
		{ftyp("heic"), "IMG_1.HEIC", "image/heic", true},
		{ftyp("qt  "), "clip.mov", "video/quicktime", true},
		{ftyp("isom"), "clip.mp4", "video/mp4", true},
		{[]byte("hello world"), "notes.txt", "text/plain", false},
		{[]byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"), "x.svg", "image/svg+xml", false},
		{[]byte{0x00, 0x01, 0x02, 0x03}, "unknown.bin", "application/octet-stream", false},
	}
	for _, c := range cases {
		got, ok := media.DetectMIME(c.head, c.name)
		if got != c.want || ok != c.ok {
			t.Errorf("DetectMIME(%s) = %q,%v want %q,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestSanitizeFilenameAndExtension(t *testing.T) {
	for in, want := range map[string]string{
		"../../etc/passwd":      "passwd",
		`C:\Users\me\IMG_1.JPG`: "IMG_1.JPG",
		"a\x00b\nc.jpg":         "abc.jpg",
		"   ":                   "untitled",
	} {
		if got := media.SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
	if got := media.Extension("IMG_1.JPG", "image/jpeg"); got != ".jpg" {
		t.Errorf("Extension = %q", got)
	}
	if got := media.Extension("weird.j$g", "image/png"); got != ".png" {
		t.Errorf("Extension fallback = %q", got)
	}
}

func TestExtractImageAppliesEXIFOrientation(t *testing.T) {
	taken := time.Date(2021, 6, 15, 10, 30, 0, 0, time.Local)
	path := writeTemp(t, "p.jpg", mediatest.JPEG(t, 200, 100, 6, taken))
	p := &media.Processor{FFmpeg: "ffmpeg", FFprobe: "ffprobe"}
	md, err := p.Extract(context.Background(), path, "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if md.Orientation != 6 || md.Width != 100 || md.Height != 200 {
		t.Fatalf("got orientation=%d %dx%d, want 6 100x200", md.Orientation, md.Width, md.Height)
	}
	if md.TakenAt == nil || !md.TakenAt.Equal(taken) {
		t.Fatalf("taken = %v, want %v", md.TakenAt, taken)
	}

	src, err := p.Source(context.Background(), path, "image/jpeg", md)
	if err != nil {
		t.Fatal(err)
	}
	b := src.Bounds()
	if b.Dx() != 100 || b.Dy() != 200 {
		t.Fatalf("source %v, want 100x200 (rotated)", b)
	}
	// Orientation 6 = rotate 90° clockwise: the red left half ends up on top.
	top, bottom := src.At(50, 20), src.At(50, 180)
	if r, _, bl, _ := top.RGBA(); r < bl {
		t.Errorf("top should be red, got %v", top)
	}
	if r, _, bl, _ := bottom.RGBA(); bl < r {
		t.Errorf("bottom should be blue, got %v", bottom)
	}
}

func TestExtractImageWithoutEXIF(t *testing.T) {
	path := writeTemp(t, "p.png", mediatest.PNG(t, 30, 20))
	p := &media.Processor{FFmpeg: "ffmpeg", FFprobe: "ffprobe"}
	md, err := p.Extract(context.Background(), path, "image/png")
	if err != nil {
		t.Fatal(err)
	}
	if md.Width != 30 || md.Height != 20 || md.TakenAt != nil || md.Orientation != 1 {
		t.Fatalf("unexpected metadata %+v", md)
	}
}

func TestRenderSizes(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4000, 3000))
	for kind, want := range map[string][2]int{
		media.Thumb400:    {533, 400},
		media.Preview1600: {1600, 1200},
	} {
		data, w, h, err := media.Render(src, kind)
		if err != nil {
			t.Fatal(err)
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || format != "jpeg" {
			t.Fatalf("%s: not a jpeg: %v", kind, err)
		}
		if w != want[0] || h != want[1] || cfg.Width != w || cfg.Height != h {
			t.Errorf("%s: got %dx%d (decoded %dx%d), want %v", kind, w, h, cfg.Width, cfg.Height, want)
		}
	}
	// Small images are never upscaled; panoramas are capped.
	if _, w, h, _ := media.Render(image.NewRGBA(image.Rect(0, 0, 120, 80)), media.Thumb400); w != 120 || h != 80 {
		t.Errorf("small image resized to %dx%d", w, h)
	}
	if _, w, h, _ := media.Render(image.NewRGBA(image.Rect(0, 0, 10000, 1000)), media.Thumb400); w != 1200 || h != 120 {
		t.Errorf("panorama thumb %dx%d, want 1200x120", w, h)
	}
	if _, _, _, err := media.Render(src, "bogus"); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestVideoMetadataAndPoster(t *testing.T) {
	path := writeTemp(t, "v.mp4", mediatest.Video(t, 320, 240, 2))
	p := &media.Processor{FFmpeg: "ffmpeg", FFprobe: "ffprobe"}
	md, err := p.Extract(context.Background(), path, "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	if md.Width != 320 || md.Height != 240 {
		t.Fatalf("dims %dx%d", md.Width, md.Height)
	}
	if md.DurationMs == nil || *md.DurationMs < 1900 || *md.DurationMs > 2100 {
		t.Fatalf("duration %v", md.DurationMs)
	}
	want := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	if md.TakenAt == nil || !md.TakenAt.Equal(want) {
		t.Fatalf("taken %v, want %v", md.TakenAt, want)
	}
	img, err := p.Source(context.Background(), path, "video/mp4", md)
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 320 || b.Dy() != 240 {
		t.Fatalf("poster %v", b)
	}
}

func TestVideoShorterThanOneSecondStillGetsPoster(t *testing.T) {
	path := writeTemp(t, "v.mp4", mediatest.Video(t, 64, 48, 0.4))
	p := &media.Processor{FFmpeg: "ffmpeg", FFprobe: "ffprobe"}
	md, err := p.Extract(context.Background(), path, "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Source(context.Background(), path, "video/mp4", md); err != nil {
		t.Fatal(err)
	}
}
