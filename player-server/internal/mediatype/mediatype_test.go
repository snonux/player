package mediatype

import (
	"path/filepath"
	"strings"
	"testing"

	"git.buetow.org/player/player-server/internal/model"
)

func TestTypeForExt(t *testing.T) {
	cases := []struct {
		name string
		want model.MediaType
	}{
		// video
		{"a.mp4", model.MediaTypeVideo},
		{"a.mkv", model.MediaTypeVideo},
		{"a.avi", model.MediaTypeVideo},
		{"a.mov", model.MediaTypeVideo},
		{"a.wmv", model.MediaTypeVideo},
		{"a.asf", model.MediaTypeVideo},
		{"a.flv", model.MediaTypeVideo},
		{"a.webm", model.MediaTypeVideo},
		{"a.mpg", model.MediaTypeVideo},
		{"a.MPEG", model.MediaTypeVideo},
		// audio
		{"a.mp3", model.MediaTypeAudio},
		{"a.wav", model.MediaTypeAudio},
		{"a.flac", model.MediaTypeAudio},
		{"a.aac", model.MediaTypeAudio},
		{"a.ogg", model.MediaTypeAudio},
		{"a.m4a", model.MediaTypeAudio},
		{"a.wma", model.MediaTypeAudio},
		{"a.m4b", model.MediaTypeAudio},
		{"a.opus", model.MediaTypeAudio},
		// image
		{"a.jpg", model.MediaTypeImage},
		{"a.jpeg", model.MediaTypeImage},
		{"a.png", model.MediaTypeImage},
		{"a.gif", model.MediaTypeImage},
		{"a.webp", model.MediaTypeImage},
		{"a.bmp", model.MediaTypeImage},
		{"a.avif", model.MediaTypeImage},
		{"a.svg", model.MediaTypeImage},
		// unknown → video (consistent default)
		{"unknown.xyz", model.MediaTypeVideo},
		{"no_ext", model.MediaTypeVideo},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := TypeForExt(c.name); got != c.want {
				t.Errorf("TypeForExt(%q) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

func TestTypeForExt_CaseInsensitive(t *testing.T) {
	if got := TypeForExt("movie.MP4"); got != model.MediaTypeVideo {
		t.Errorf("TypeForExt(\"movie.MP4\") = %v, want video", got)
	}
	if got := TypeForExt("song.FLAC"); got != model.MediaTypeAudio {
		t.Errorf("TypeForExt(\"song.FLAC\") = %v, want audio", got)
	}
	if got := TypeForExt("photo.PNG"); got != model.MediaTypeImage {
		t.Errorf("TypeForExt(\"photo.PNG\") = %v, want image", got)
	}
}

func TestIsSupportedExt(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"movie.mp4", true},
		{"movie.mpg", true},
		{"movie.MPEG", true},
		{"movie.mpg.txt", false},
		{"movie.mpeg.bak", false},
		{"song.MP3", true},
		{"archive.zip", false},
		{"photo.jpg", true},
		{"", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := IsSupportedExt(c.name); got != c.want {
				t.Errorf("IsSupportedExt(%q) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

func TestIsImageExt(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"photo.jpg", true},
		{"photo.jpeg", true},
		{"image.png", true},
		{"anim.gif", true},
		{"img.webp", true},
		{"legacy.bmp", true},
		{"modern.avif", true},
		{"vector.svg", true},
		{"video.mp4", false},
		{"audio.mp3", false},
		{"archive.tar.gz", false},
		{"no_ext", false},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			if got := IsImageExt(c.path); got != c.want {
				t.Errorf("IsImageExt(%q) = %v, want %v", c.path, got, c.want)
			}
		})
	}
}

func TestIsCoverImageExt(t *testing.T) {
	if !IsCoverImageExt("cover.jpg") {
		t.Error("expected true for jpg")
	}
	if !IsCoverImageExt("cover.png") {
		t.Error("expected true for png")
	}
	if IsCoverImageExt("cover.webp") {
		t.Error("expected false for webp (not a cover-art ext)")
	}
}

// mimeCases pairs each file name with the hard-coded fallback MIME type
// that MIMETypeForExt returns when the system lookup has no entry. The
// runtime image (Alpine, no mailcap or shared-mime-info) answers first from
// Go's built-in table, which among these cases knows mp4, webm, mp3, flac,
// wav, m4a, ogg, opus, bmp, bin and the image types (Go 1.27, same values);
// mpg/mpeg, mkv, avi, mov, wmv, asf, flv, aac, m4b and wma are served from
// the fallback in production. Upper-case names cover the extension ToLower.
var mimeCases = []struct {
	name     string
	fallback string
}{
	{"movie.mp4", "video/mp4"},
	{"movie.mpg", "video/mpeg"},
	{"movie.MPEG", "video/mpeg"},
	{"song.mkv", "video/x-matroska"},
	{"song.MKV", "video/x-matroska"},
	{"song.avi", "video/x-msvideo"},
	{"clip.mov", "video/quicktime"},
	{"clip.wmv", "video/x-ms-wmv"},
	{"clip.asf", "video/x-ms-asf"},
	{"clip.flv", "video/x-flv"},
	{"clip.webm", "video/webm"},
	{"song.mp3", "audio/mpeg"},
	{"song.MP3", "audio/mpeg"},
	{"song.flac", "audio/flac"},
	{"song.wav", "audio/wav"},
	{"song.aac", "audio/mp4"},
	{"song.m4a", "audio/mp4"},
	{"song.ogg", "audio/ogg"},
	{"song.opus", "audio/ogg"},
	{"song.m4b", "audio/x-m4b"},
	{"song.wma", "audio/x-ms-wma"},
	{"photo.jpg", "image/jpeg"},
	{"photo.JPEG", "image/jpeg"},
	{"photo.png", "image/png"},
	{"photo.gif", "image/gif"},
	{"photo.webp", "image/webp"},
	{"photo.bmp", "image/bmp"},
	{"photo.avif", "image/avif"},
	{"photo.svg", "image/svg+xml"},
	{"unknown.bin", "application/octet-stream"},
}

// stubOSMIME replaces the system lookup for one test, so the result does not
// depend on the host's shared-mime-info release.
func stubOSMIME(t *testing.T, lookup func(string) string) {
	t.Helper()
	orig := osMIMEByExt
	osMIMEByExt = lookup
	t.Cleanup(func() { osMIMEByExt = orig })
}

// TestMIMETypeForExt_Fallback runs MIMETypeForExt with an empty system
// lookup, the path the runtime image takes for media extensions: every case
// must come from the hard-coded table.
func TestMIMETypeForExt_Fallback(t *testing.T) {
	stubOSMIME(t, func(string) string { return "" })
	for _, c := range mimeCases {
		if got := MIMETypeForExt(c.name); got != c.fallback {
			t.Errorf("MIMETypeForExt(%q) = %q, want fallback %q", c.name, got, c.fallback)
		}
	}
}

// TestMIMETypeForExt_SystemWins checks the lookup order: a system answer
// beats the fallback, and the lookup gets the lower-cased extension.
func TestMIMETypeForExt_SystemWins(t *testing.T) {
	var asked []string
	stubOSMIME(t, func(ext string) string {
		asked = append(asked, ext)
		return "test/sentinel"
	})
	for _, c := range mimeCases {
		if got := MIMETypeForExt(c.name); got != "test/sentinel" {
			t.Errorf("MIMETypeForExt(%q) = %q, want the system answer", c.name, got)
		}
	}
	for _, ext := range asked {
		if ext != strings.ToLower(ext) {
			t.Errorf("system lookup got %q, want a lower-case extension", ext)
		}
	}
}

// TestMIMEFallback pins the hard-coded table through the helpers alone,
// independent of the host.
func TestMIMEFallback(t *testing.T) {
	for _, c := range mimeCases {
		ext := strings.ToLower(filepath.Ext(c.name))
		got := fallbackVideoMIME(ext)
		if got == "" {
			got = fallbackAudioImageMIME(ext)
		}
		if got != c.fallback {
			t.Errorf("fallback(%q) = %q, want %q", ext, got, c.fallback)
		}
	}
}

// The fallback also works on minimal runtime images without an OS MIME table.
func TestFallbackVideoMIME_MPEG(t *testing.T) {
	for _, ext := range []string{".mpg", ".mpeg"} {
		if got := fallbackVideoMIME(ext); got != "video/mpeg" {
			t.Errorf("fallbackVideoMIME(%q) = %q", ext, got)
		}
	}
	if got := fallbackVideoMIME(".mpeg.bak"); got != "" {
		t.Errorf("unknown extension = %q, want empty", got)
	}
}
