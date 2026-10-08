package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // register decoders
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/disintegration/imaging"
	"github.com/rwcarlsen/goexif/exif"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// Derivative kinds (media_derivatives.kind).
const (
	Thumb400    = "thumb_400"
	Preview1600 = "preview_1600"
)

// DerivativeKinds lists every derivative generated for each item.
var DerivativeKinds = []string{Thumb400, Preview1600}

// Metadata is what we extract from an original.
type Metadata struct {
	Width, Height int
	DurationMs    *int64
	TakenAt       *time.Time // nil when the file carries no capture date
	// Orientation is the EXIF orientation (1-8); 1 for videos and unknown.
	Orientation int
}

// Processor extracts metadata and renders derivatives. Videos (and image
// formats Go cannot decode, like HEIC) go through ffmpeg/ffprobe.
type Processor struct {
	FFmpeg  string
	FFprobe string
}

// Extract reads metadata from the file at path.
func (p *Processor) Extract(ctx context.Context, path, mimeType string) (Metadata, error) {
	if KindOf(mimeType) == KindVideo {
		return p.probeVideo(ctx, path)
	}
	return p.imageMetadata(ctx, path)
}

func (p *Processor) imageMetadata(ctx context.Context, path string) (Metadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return Metadata{}, err
	}
	defer func() { _ = f.Close() }()

	md := Metadata{Orientation: 1}
	if x, err := exif.Decode(f); err == nil {
		if tag, err := x.Get(exif.Orientation); err == nil {
			if o, err := tag.Int(0); err == nil && o >= 1 && o <= 8 {
				md.Orientation = o
			}
		}
		if t, err := x.DateTime(); err == nil && plausibleDate(t) {
			md.TakenAt = &t
		}
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Metadata{}, err
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		// Not decodable in Go (e.g. HEIC/AVIF): let ffmpeg decode a frame.
		img, ferr := p.ffmpegFrame(ctx, path, 0)
		if ferr != nil {
			return Metadata{}, fmt.Errorf("decode image: %w (ffmpeg: %w)", err, ferr)
		}
		b := img.Bounds()
		md.Width, md.Height, md.Orientation = b.Dx(), b.Dy(), 1
		return md, nil
	}
	md.Width, md.Height = cfg.Width, cfg.Height
	if md.Orientation >= 5 { // 90° rotations swap the displayed dimensions
		md.Width, md.Height = md.Height, md.Width
	}
	return md, nil
}

func plausibleDate(t time.Time) bool {
	return t.Year() >= 1900 && t.Before(time.Now().Add(48*time.Hour))
}

// ffprobe output (subset).
type probeOutput struct {
	Streams []struct {
		CodecType    string            `json:"codec_type"`
		Width        int               `json:"width"`
		Height       int               `json:"height"`
		Tags         map[string]string `json:"tags"`
		SideDataList []struct {
			Rotation float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string            `json:"duration"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
}

func (p *Processor) probeVideo(ctx context.Context, path string) (Metadata, error) {
	cmd := exec.CommandContext(ctx, p.FFprobe, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", "--", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return Metadata{}, fmt.Errorf("ffprobe: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var po probeOutput
	if err := json.Unmarshal(out, &po); err != nil {
		return Metadata{}, fmt.Errorf("ffprobe output: %w", err)
	}
	md := Metadata{Orientation: 1}
	found := false
	for _, s := range po.Streams {
		if s.CodecType != "video" {
			continue
		}
		found = true
		md.Width, md.Height = s.Width, s.Height
		rot := 0.0
		if r, err := strconv.ParseFloat(s.Tags["rotate"], 64); err == nil {
			rot = r
		}
		for _, sd := range s.SideDataList {
			if sd.Rotation != 0 {
				rot = sd.Rotation
			}
		}
		if r := int(rot) % 180; r == 90 || r == -90 {
			md.Width, md.Height = md.Height, md.Width
		}
		break
	}
	if !found {
		return Metadata{}, errors.New("ffprobe: no video stream")
	}
	if d, err := strconv.ParseFloat(po.Format.Duration, 64); err == nil && d > 0 {
		ms := int64(d * 1000)
		md.DurationMs = &ms
	}
	for _, key := range []string{"com.apple.quicktime.creationdate", "creation_time"} {
		if v := po.Format.Tags[key]; v != "" {
			if t, err := time.Parse(time.RFC3339Nano, v); err == nil && t.Year() > 1970 && plausibleDate(t) {
				md.TakenAt = &t
				break
			}
			if t, err := time.Parse("2006-01-02T15:04:05-0700", v); err == nil && plausibleDate(t) {
				md.TakenAt = &t
				break
			}
		}
	}
	return md, nil
}

// Source decodes the image to render derivatives from, upright: EXIF
// orientation is applied for photos; for videos it is a frame at 1s.
func (p *Processor) Source(ctx context.Context, path, mimeType string, md Metadata) (image.Image, error) {
	if KindOf(mimeType) == KindVideo {
		at := 1.0
		if md.DurationMs != nil && *md.DurationMs < 1500 {
			at = 0
		}
		img, err := p.ffmpegFrame(ctx, path, at)
		if err != nil && at > 0 {
			img, err = p.ffmpegFrame(ctx, path, 0)
		}
		return img, err
	}
	img, err := imaging.Open(path)
	if err != nil {
		if img, ferr := p.ffmpegFrame(ctx, path, 0); ferr == nil {
			return img, nil
		}
		return nil, fmt.Errorf("decode image: %w", err)
	}
	return Orient(img, md.Orientation), nil
}

// ffmpegFrame decodes one frame (at the given second) as an image. ffmpeg
// applies rotation metadata itself.
func (p *Processor) ffmpegFrame(ctx context.Context, path string, atSeconds float64) (image.Image, error) {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if atSeconds > 0 {
		args = append(args, "-ss", strconv.FormatFloat(atSeconds, 'f', 3, 64))
	}
	args = append(args, "-i", path, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "png", "pipe:1")
	cmd := exec.CommandContext(ctx, p.FFmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if len(out) == 0 {
		return nil, errors.New("ffmpeg: no frame decoded")
	}
	img, _, err := image.Decode(bytes.NewReader(out))
	return img, err
}

// Orient applies an EXIF orientation (1-8) so the image displays upright.
func Orient(img image.Image, orientation int) image.Image {
	switch orientation {
	case 2:
		return imaging.FlipH(img)
	case 3:
		return imaging.Rotate180(img)
	case 4:
		return imaging.FlipV(img)
	case 5:
		return imaging.Transpose(img)
	case 6:
		return imaging.Rotate270(img) // 90° clockwise
	case 7:
		return imaging.Transverse(img)
	case 8:
		return imaging.Rotate90(img) // 90° counter-clockwise
	default:
		return img
	}
}

// Render produces the derivative of the given kind as JPEG bytes.
func Render(src image.Image, kind string) (data []byte, width, height int, err error) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst image.Image
	switch kind {
	case Thumb400:
		// Short side 400px (grid cells crop to squares), long side capped.
		tw, th := scaleShortSide(w, h, 400, 1200)
		dst = resize(src, tw, th)
	case Preview1600:
		if w > 1600 || h > 1600 {
			dst = imaging.Fit(src, 1600, 1600, imaging.Lanczos)
		} else {
			dst = src
		}
	default:
		return nil, 0, 0, fmt.Errorf("unknown derivative kind %q", kind)
	}
	// JPEG has no alpha: flatten transparent images onto the UI background.
	bg := imaging.New(dst.Bounds().Dx(), dst.Bounds().Dy(), color.NRGBA{R: 23, G: 23, B: 23, A: 255})
	flat := imaging.Overlay(bg, dst, image.Pt(0, 0), 1)

	var buf bytes.Buffer
	if err := imaging.Encode(&buf, flat, imaging.JPEG, imaging.JPEGQuality(82)); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), flat.Bounds().Dx(), flat.Bounds().Dy(), nil
}

func resize(src image.Image, w, h int) image.Image {
	if w == src.Bounds().Dx() && h == src.Bounds().Dy() {
		return src
	}
	return imaging.Resize(src, w, h, imaging.Lanczos)
}

// scaleShortSide scales (w, h) so the shorter side is `short`, without
// upscaling and with the longer side capped at maxLong.
func scaleShortSide(w, h, short, maxLong int) (int, int) {
	if w <= 0 || h <= 0 {
		return w, h
	}
	s := float64(short) / float64(min(w, h))
	if l := float64(max(w, h)) * s; l > float64(maxLong) {
		s = float64(maxLong) / float64(max(w, h))
	}
	if s >= 1 {
		return w, h
	}
	return max(1, int(float64(w)*s+0.5)), max(1, int(float64(h)*s+0.5))
}
