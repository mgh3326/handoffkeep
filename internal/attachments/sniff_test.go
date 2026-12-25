package attachments

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

var wavBytes = append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 64)...)

// mp3Frames is n silent MPEG 2 Layer III frames, 64 kbit/s at 22.05 kHz: 208
// bytes each, the shape of an encoder's output without an ID3 tag.
func mp3Frames(n int) []byte {
	frame := append([]byte{0xff, 0xf3, 0x80, 0xc4}, make([]byte, 204)...)
	return bytes.Repeat(frame, n)
}

func soundManager() *Manager {
	allow := map[string]bool{}
	for _, m := range strings.Split(DefaultMIMEAllow, ",") {
		allow[m] = true
	}
	return &Manager{Store: &fakeDB{rows: map[string]store.Attachment{}}, Objects: &fakeObjects{objects: map[string][]byte{}}, Enabled: true, Config: Config{MaxBytes: 10000, StorageCap: 100000, PutCap: 100, GetCap: 100, Allow: allow}}
}

func TestSoundTypesAreDecidedByTheirBytes(t *testing.T) {
	tagged := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x00"), mp3Frames(2)...)
	oneFrame := append(mp3Frames(1), make([]byte, 300)...)
	mixed := append(mp3Frames(1), 0xff, 0xf3, 0x84, 0xc4, 0, 0)
	const wav, mpeg, refused = "audio/wav", "audio/mpeg", ""
	for _, x := range []struct {
		name, declared string
		body           []byte
		want           string
	}{
		{"wav", "audio/wav", wavBytes, wav},
		{"wav as wave", "audio/wave", wavBytes, wav},
		{"wav as x-wav", "Audio/X-WAV; codecs=1", wavBytes, wav},
		{"wav as vnd.wave", "audio/vnd.wave", wavBytes, wav},
		{"wav undeclared", "", wavBytes, wav},
		{"mp3 with a tag", "audio/mpeg", tagged, mpeg},
		{"mp3 without a tag", "audio/mpeg", mp3Frames(3), mpeg},
		{"mp3 as mp3", "audio/mp3", mp3Frames(3), mpeg},
		{"mp3 undeclared", "", mp3Frames(3), mpeg},
		{"wav declared mp3", "audio/mpeg", wavBytes, refused},
		{"mp3 declared wav", "audio/wav", mp3Frames(3), refused},
		{"text declared wav", "audio/wav", []byte("not a sound"), refused},
		{"zip declared mp3", "audio/mpeg", []byte("PK\x03\x04\x14\x00"), refused},
		{"wav declared text", "text/plain", wavBytes, refused},
		{"one frame then noise", "audio/mpeg", oneFrame, refused},
		{"frames of two sample rates", "audio/mpeg", mixed, refused},
		{"one frame that ends the file", "audio/mpeg", mp3Frames(1), refused},
		{"text starting with ID3", "", []byte("ID3,name,token\n1,a,b\n"), refused},
		{"text starting with ID3 declared mp3", "audio/mpeg", []byte("ID3,name,token\n1,a,b\n"), refused},
		{"ID3 with a bad size", "audio/mpeg", []byte("ID3\x04\x00\x00\x00\x00\x80\x00"), refused},
		{"ID3 cut short", "audio/mpeg", []byte("ID3\x04\x00\x00"), refused},
		{"bare sync bits", "audio/mpeg", []byte{0xff, 0xfb}, refused},
		{"ogg stays refused", "audio/ogg", []byte("OggS\x00\x02"), refused},
		{"ogg as application/ogg", "application/ogg", []byte("OggS\x00\x02"), refused},
		{"flac stays refused", "audio/flac", []byte("fLaC\x00\x00\x00\x22"), refused},
	} {
		t.Run(x.name, func(t *testing.T) {
			m := soundManager()
			row, _, err := m.Put(t.Context(), "node", "sound.bin", x.declared, "", x.body)
			// A streamed direct upload is checked by the same rules.
			streamed, streamErr := validateStreamed(m.Config, "sound.bin", x.declared, x.body)
			if x.want == refused {
				if !errors.Is(err, ErrMIME) || !errors.Is(streamErr, ErrMIME) {
					t.Fatalf("put=%v streamed=%v, want both refused", err, streamErr)
				}
				return
			}
			if err != nil || streamErr != nil || row.MIME != x.want || streamed != x.want {
				t.Fatalf("put=%q %v streamed=%q %v, want %q", row.MIME, err, streamed, streamErr, x.want)
			}
		})
	}
	if _, _, err := soundManager().Put(t.Context(), "node", "sounds.zip", "audio/wav", "", wavBytes); !errors.Is(err, ErrExtension) {
		t.Fatalf("archive name=%v", err)
	}
}

func TestMP3FrameSizes(t *testing.T) {
	for _, x := range []struct {
		name   string
		header []byte
		want   int
	}{
		{"MPEG 1, 128 kbit/s, 44.1 kHz", []byte{0xff, 0xfb, 0x90, 0}, 417},
		{"MPEG 1, padded", []byte{0xff, 0xfb, 0x92, 0}, 418},
		{"MPEG 1, 320 kbit/s, 32 kHz", []byte{0xff, 0xfb, 0xe8, 0}, 1440},
		{"MPEG 2, 64 kbit/s, 22.05 kHz", []byte{0xff, 0xf3, 0x80, 0}, 208},
		{"MPEG 2.5, 8 kbit/s, 8 kHz", []byte{0xff, 0xe3, 0x18, 0}, 72},
	} {
		if size, _, ok := mp3Frame(x.header); !ok || size != x.want {
			t.Errorf("%s: %d %v, want %d", x.name, size, ok, x.want)
		}
	}
	for name, header := range map[string][]byte{"free format": {0xff, 0xfb, 0x00, 0}, "bad bitrate": {0xff, 0xfb, 0xf0, 0}, "reserved rate": {0xff, 0xfb, 0x9c, 0}, "reserved version": {0xff, 0xeb, 0x90, 0}, "Layer II": {0xff, 0xfd, 0x90, 0}} {
		if _, _, ok := mp3Frame(header); ok {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestAllowlistSettingUsesOneNamePerSoundType(t *testing.T) {
	for k, v := range map[string]string{"HK_S3_ENDPOINT": "https://objects.example", "HK_S3_BUCKET": "b", "HK_S3_ACCESS_KEY_ID": "a", "HK_S3_SECRET_ACCESS_KEY": "s", "HK_ATTACH_MIME_ALLOW": "video/mp4, audio/x-wav ,audio/mp3"} {
		t.Setenv(k, v)
	}
	c, _, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := c.AllowedMIMETypes(), []string{"audio/mpeg", "audio/wav", "video/mp4"}; !slices.Equal(got, want) {
		t.Fatalf("types=%v, want %v", got, want)
	}
}
