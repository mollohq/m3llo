package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"testing"
)

func pngBase64(t *testing.T, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestValidateGameIconUpload_Accepts(t *testing.T) {
	raw, errStr := validateGameIconUpload("custom-night-stones", pngBase64(t, 64, 64))
	if errStr != "" {
		t.Fatalf("unexpected error: %s", errStr)
	}
	if len(raw) == 0 {
		t.Fatalf("expected decoded bytes")
	}
}

func TestValidateGameIconUpload_RejectsBadIDs(t *testing.T) {
	good := pngBase64(t, 8, 8)
	for _, id := range []string{"", "UPPER", "has space", "a/b", "..", string(make([]byte, 80))} {
		if _, errStr := validateGameIconUpload(id, good); errStr == "" {
			t.Fatalf("id %q should be rejected", id)
		}
	}
}

func TestValidateGameIconUpload_RejectsNonPNGAndBadBase64(t *testing.T) {
	if _, errStr := validateGameIconUpload("ok-id", "not-base64!!"); errStr == "" {
		t.Fatalf("bad base64 should be rejected")
	}
	notPng := base64.StdEncoding.EncodeToString([]byte("GIF89a not a png"))
	if _, errStr := validateGameIconUpload("ok-id", notPng); errStr == "" {
		t.Fatalf("non-PNG should be rejected")
	}
}

func TestValidateGameIconUpload_RejectsOversize(t *testing.T) {
	// A large noisy PNG comfortably above the cap. Noise is used because it
	// barely compresses; a flat image of the same dimensions would not.
	img := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 31)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if buf.Len() <= gameIconMaxBytes {
		t.Skipf("test PNG only %d bytes; cap is %d", buf.Len(), gameIconMaxBytes)
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	if _, errStr := validateGameIconUpload("ok-id", data); errStr != "icon too large" {
		t.Fatalf("expected size rejection, got %q", errStr)
	}
}

// pngHeaderBase64 is the start of a PNG that claims the size w x h. It holds
// no pixels, so only a check of the size can name the size as the fault.
func pngHeaderBase64(t *testing.T, w, h uint32) string {
	t.Helper()
	chunk := append([]byte("IHDR"), make([]byte, 13)...)
	binary.BigEndian.PutUint32(chunk[4:], w)
	binary.BigEndian.PutUint32(chunk[8:], h)
	chunk[12], chunk[13] = 8, 6 // 8 bits for each channel, RGBA
	out := append([]byte("\x89PNG\r\n\x1a\n"), 0, 0, 0, 13)
	out = append(out, chunk...)
	out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(chunk))
	return base64.StdEncoding.EncodeToString(out)
}

// The size of the image is read before its pixels are.
func TestValidateGameIconUpload_ChecksTheDimensions(t *testing.T) {
	for _, tc := range []struct {
		name, data, want string
	}{
		{"what the client sends", pngBase64(t, 256, 256), ""},
		{"the largest", pngBase64(t, gameIconMaxSide, gameIconMaxSide), ""},
		{"too wide", pngHeaderBase64(t, gameIconMaxSide+1, 1), "icon dimensions too large"},
		{"too high", pngHeaderBase64(t, 1, gameIconMaxSide+1), "icon dimensions too large"},
		{"a size that fits with no pixels", pngHeaderBase64(t, 16, 16), "icon is not a valid PNG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := validateGameIconUpload("ok-id", tc.data); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
