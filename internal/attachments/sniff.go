package attachments

import (
	"net/http"
	"slices"
	"strings"
)

// mimeAliases maps the other names a sound type travels under to the one name
// hk stores and allowlists. net/http sniffs a WAV as audio/wave, clients
// declare audio/wav or audio/x-wav, and the console plays the stored name.
var mimeAliases = map[string]string{
	"audio/wave":     "audio/wav",
	"audio/x-wav":    "audio/wav",
	"audio/vnd.wave": "audio/wav",
	"audio/mp3":      "audio/mpeg",
	"audio/x-mp3":    "audio/mpeg",
	"audio/x-mpeg":   "audio/mpeg",
}

// canonicalMIME lower-cases a declared type, drops its parameters and resolves
// a sound alias. An allowlist entry, a declaration and a sniff all pass here,
// so the three compare by one name.
func canonicalMIME(declared string) string {
	m := strings.ToLower(strings.TrimSpace(strings.Split(declared, ";")[0]))
	if name, ok := mimeAliases[m]; ok {
		return name
	}
	return m
}

// sniffMIME is the type the bytes say, by hk's names. net/http calls anything
// that starts with the letters ID3 an MP3, which a text file can do, and a
// sound skips the secret scan; so the tag header must be a real one. It does
// not know an untagged MP3, which is recognised by its frames.
func sniffMIME(head []byte) string {
	m := canonicalMIME(http.DetectContentType(head))
	if m == "audio/mpeg" && !startsWithID3Header(head) {
		return "application/octet-stream"
	}
	if m == "application/octet-stream" && startsWithMP3Frames(head) {
		return "audio/mpeg"
	}
	return m
}

// startsWithID3Header reports whether head begins with an ID3v2 tag header:
// version 2 to 4, revision 0, and a size of four 7-bit bytes. The revision is
// a zero byte, so no text passes.
func startsWithID3Header(head []byte) bool {
	return len(head) >= 10 && string(head[:3]) == "ID3" && head[3] >= 2 && head[3] <= 4 && head[4] == 0 &&
		head[6]|head[7]|head[8]|head[9] < 0x80
}

// startsWithMP3Frames reports whether head begins with two consecutive MPEG
// Layer III frames of one version and sample rate. One header is 11 sync bits
// and could be chance; a second one exactly where the first says it ends is not.
func startsWithMP3Frames(head []byte) bool {
	size, kind, ok := mp3Frame(head)
	if !ok || size >= len(head) {
		return false
	}
	_, next, ok := mp3Frame(head[size:])
	return ok && next == kind
}

var (
	mp3BitratesV1  = [15]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}
	mp3BitratesV2  = [15]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}
	mp3SampleRates = [3]int{44100, 48000, 32000}
)

// mp3Frame reads a Layer III frame header: the frame's size in bytes and a
// value naming its version and sample rate. Free-format and reserved values
// are not accepted.
func mp3Frame(b []byte) (size int, kind byte, ok bool) {
	if len(b) < 4 || b[0] != 0xff || b[1]&0xe0 != 0xe0 {
		return 0, 0, false
	}
	version, layer := b[1]>>3&3, b[1]>>1&3
	bitrate, rate, padding := int(b[2]>>4), int(b[2]>>2&3), int(b[2]>>1&1)
	if version == 1 || layer != 1 || bitrate == 0 || bitrate == 15 || rate == 3 {
		return 0, 0, false
	}
	hz := mp3SampleRates[rate]
	kind = version<<2 | byte(rate)
	switch version {
	case 3: // MPEG 1
		return 144000*mp3BitratesV1[bitrate]/hz + padding, kind, true
	case 2: // MPEG 2
		hz /= 2
	default: // MPEG 2.5
		hz /= 4
	}
	return 72000*mp3BitratesV2[bitrate]/hz + padding, kind, true
}

// AllowedMIMETypes lists the types this server accepts, sorted.
func (c Config) AllowedMIMETypes() []string {
	types := make([]string, 0, len(c.Allow))
	for m, on := range c.Allow {
		if on {
			types = append(types, m)
		}
	}
	slices.Sort(types)
	return types
}
