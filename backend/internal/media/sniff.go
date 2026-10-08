package media

import (
	"bytes"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
)

// Kind is photo or video.
type Kind string

const (
	KindPhoto Kind = "photo"
	KindVideo Kind = "video"
)

// KindOf returns the media kind for a MIME type.
func KindOf(mimeType string) Kind {
	if strings.HasPrefix(mimeType, "video/") {
		return KindVideo
	}
	return KindPhoto
}

// isoBrands maps ISO-BMFF `ftyp` major brands that http.DetectContentType
// does not know about (HEIC, AVIF, QuickTime, 3GP).
var isoBrands = map[string]string{
	"heic": "image/heic", "heix": "image/heic", "hevc": "image/heic", "heim": "image/heic", "heis": "image/heic",
	"mif1": "image/heif", "msf1": "image/heif",
	"avif": "image/avif", "avis": "image/avif",
	"qt  ": "video/quicktime",
	"3gp4": "video/3gpp", "3gp5": "video/3gpp", "3gp6": "video/3gpp", "3g2a": "video/3gpp2",
	"M4V ": "video/x-m4v", "M4VH": "video/x-m4v",
}

// DetectMIME identifies a photo or video from its first bytes, falling back
// to the file extension. ok is false for anything that is not a photo or video.
func DetectMIME(head []byte, filename string) (mimeType string, ok bool) {
	mt := ""
	if len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp")) {
		mt = isoBrands[string(head[8:12])]
	}
	if mt == "" {
		mt = http.DetectContentType(head)
		if i := strings.IndexByte(mt, ';'); i >= 0 {
			mt = mt[:i]
		}
	}
	if mt == "application/octet-stream" || mt == "text/plain" {
		if byExt := mime.TypeByExtension(strings.ToLower(filepath.Ext(filename))); byExt != "" {
			mt = byExt
			if i := strings.IndexByte(mt, ';'); i >= 0 {
				mt = mt[:i]
			}
		}
	}
	// SVG is an image MIME type, but it is a document that can carry script.
	if mt == "image/svg+xml" {
		return mt, false
	}
	return mt, strings.HasPrefix(mt, "image/") || strings.HasPrefix(mt, "video/")
}

// Extension returns a safe lowercase file extension (with dot) for storing
// the original, preferring the uploaded name's extension.
func Extension(filename, mimeType string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	if len(ext) >= 2 && len(ext) <= 9 && isAlnum(ext[1:]) {
		return ext
	}
	if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

func isAlnum(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// SanitizeFilename keeps only the base name and strips control characters.
func SanitizeFilename(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if len(name) > 255 {
		name = name[len(name)-255:]
	}
	if name == "" {
		return "untitled"
	}
	return name
}
