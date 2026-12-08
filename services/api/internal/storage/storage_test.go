package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
)

func encodeTestImage(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 255), G: uint8(y % 255), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpg":
		err = jpeg.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatalf("encode test image: %v", err)
	}
	return buf.Bytes()
}

func TestCompressAndValidateImage(t *testing.T) {
	if _, _, _, err := CompressAndValidateImage([]byte("not an image")); err == nil {
		t.Fatal("expected invalid image to fail")
	}

	out, ext, mime, err := CompressAndValidateImage(encodeTestImage(t, "png", 40, 20))
	if err != nil {
		t.Fatalf("png: %v", err)
	}
	if ext != "png" || mime != "image/png" || len(out) == 0 {
		t.Fatalf("unexpected png result ext=%q mime=%q", ext, mime)
	}

	out, ext, mime, err = CompressAndValidateImage(encodeTestImage(t, "jpg", 40, 20))
	if err != nil {
		t.Fatalf("jpg: %v", err)
	}
	if ext != "jpg" || mime != "image/jpeg" || len(out) == 0 {
		t.Fatalf("unexpected jpg result ext=%q mime=%q", ext, mime)
	}

	large := encodeTestImage(t, "png", maxLogoDim+500, 100)
	resized, _, _, err := CompressAndValidateImage(large)
	if err != nil {
		t.Fatalf("large png: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(resized))
	if err != nil {
		t.Fatalf("decode resized: %v", err)
	}
	if got := img.Bounds().Dx(); got != maxLogoDim {
		t.Fatalf("expected width %d, got %d", maxLogoDim, got)
	}
}

func TestSafeLocalPathRejectsTraversal(t *testing.T) {
	s := &Service{basePath: t.TempDir()}
	for _, key := range []string{"../etc/passwd", "party_logos/../../x", `party_logos\win.png`, "a\x00b"} {
		if _, err := s.safeLocalPath(key); err == nil {
			t.Fatalf("expected %q to be rejected", key)
		}
	}
	full, err := s.safeLocalPath("party_logos/logo.png")
	if err != nil {
		t.Fatalf("valid key rejected: %v", err)
	}
	if !strings.HasPrefix(full, s.basePath) {
		t.Fatalf("path escaped base: %s", full)
	}
}

func TestLocalStorageRoundTrip(t *testing.T) {
	base := t.TempDir()
	svc, err := New(context.Background(), config.Config{StorageBasePath: base, PartyLogosFolder: "party_logos", PaymentQRCodesFolder: "payment_qrcodes"})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}

	for _, dir := range []string{"party_logos", "payment_qrcodes"} {
		if _, err := os.Stat(filepath.Join(base, dir)); err != nil {
			t.Fatalf("expected %s dir: %v", dir, err)
		}
	}

	data := []byte("png-bytes")
	if err := svc.Upload(context.Background(), "party_logos/logo.png", data, "image/png"); err != nil {
		t.Fatalf("upload: %v", err)
	}
	got, mime, err := svc.Get(context.Background(), "party_logos/logo.png")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !bytes.Equal(got, data) || mime == "" {
		t.Fatalf("unexpected get result mime=%q", mime)
	}
	if err := svc.Delete(context.Background(), "party_logos/logo.png"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, _, err := svc.Get(context.Background(), "party_logos/logo.png"); err == nil {
		t.Fatal("expected deleted object to be missing")
	}
}

func pngWithDimensions(w, h uint32) []byte {
	var out bytes.Buffer
	out.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	const ihdrLen = 13
	ihdr := make([]byte, ihdrLen)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type (RGB)
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(ihdrLen))
	chunk.WriteString("IHDR")
	chunk.Write(ihdr)
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr)
	_ = binary.Write(&chunk, binary.BigEndian, crc.Sum32())
	out.Write(chunk.Bytes())
	return out.Bytes()
}

func TestCompressAndValidateImageRejectsDecompressionBomb(t *testing.T) {
	if _, _, _, err := CompressAndValidateImage(pngWithDimensions(50000, 50000)); err == nil {
		t.Fatal("expected oversized dimensions to be rejected before decoding")
	}
}

func TestCacheDeleteDoesNotLeakOrder(t *testing.T) {
	svc, err := New(context.Background(), config.Config{
		StorageBasePath:      t.TempDir(),
		PartyLogosFolder:     "party_logos",
		PaymentQRCodesFolder: "payment_qrcodes",
	})
	if err != nil {
		t.Fatalf("new storage: %v", err)
	}
	for i := 0; i < 100; i++ {
		k := "payment_qrcodes/qr_" + string(rune('a'+i%26)) + ".png"
		svc.cacheSet(k, []byte("abc"), "image/png")
		svc.cacheDelete(k)
	}
	if svc.cacheOrder.Len() != 0 || len(svc.cache) != 0 || svc.cacheBytes != 0 {
		t.Fatalf("expected empty cache and order list, got len(order)=%d len(cache)=%d bytes=%d",
			svc.cacheOrder.Len(), len(svc.cache), svc.cacheBytes)
	}
}
