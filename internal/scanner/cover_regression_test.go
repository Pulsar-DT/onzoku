package scanner

import (
	"bytes"
	"image"
	"image/color"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/bmp"
)

func TestMaterializeCoverRejectsCorruptDecodeAndReencodesBMP(t *testing.T) {
	dataDir := t.TempDir()
	eng := &Engine{
		dataDir: dataDir,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// 1. Truncated PNG that passes DecodeConfig (valid IHDR) but fails image.Decode must return an error.
	badPNG := filepath.Join(dataDir, "bad.png")
	truncated := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc`\x00\x00\x00\x02\x00\x01H\xaf\xa4q\x00\x00\x00\x00IEND\xaeB`\x82")
	if err := os.WriteFile(badPNG, truncated, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := eng.materializeCover("al-corrupt", badPNG); err == nil {
		t.Fatal("expected materializeCover to fail on corrupt PNG body, got nil")
	}

	// 2. Valid BMP should materialize resized tiers encoded as JPEG (not raw uncompressed BMP).
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}
	var bmpBuf bytes.Buffer
	if err := bmp.Encode(&bmpBuf, img); err != nil {
		t.Fatal(err)
	}
	bmpPath := filepath.Join(dataDir, "cover.bmp")
	if err := os.WriteFile(bmpPath, bmpBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	canon, small, medium, large, err := eng.materializeCover("al-bmp", bmpPath)
	if err != nil {
		t.Fatalf("materializeCover bmp: %v", err)
	}
	if !strings.HasSuffix(canon, ".bmp") {
		t.Errorf("canonical = %q, want .bmp", canon)
	}
	for name, p := range map[string]string{"small": small, "medium": medium, "large": large} {
		if !strings.HasSuffix(p, ".jpg") {
			t.Errorf("%s tier = %q, want .jpg", name, p)
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil || len(raw) == 0 {
			t.Fatalf("read %s tier %q: err=%v len=%d", name, p, rerr, len(raw))
		}
		_, fmtName, derr := image.Decode(bytes.NewReader(raw))
		if derr != nil || fmtName != "jpeg" {
			t.Errorf("%s tier decode: fmt=%q err=%v, want jpeg", name, fmtName, derr)
		}
	}
}
