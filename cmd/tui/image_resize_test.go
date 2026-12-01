package main

import (
	"encoding/binary"
	"hash/crc32"
	"image"
	"strings"
	"testing"
)

func TestPreviewBoundsBothImageDimensions(t *testing.T) {
	for _, dims := range []image.Point{image.Pt(2, 2048), image.Pt(2048, 2)} {
		src := image.NewRGBA(image.Rectangle{Max: dims})
		got := resizeIfLarger(src, maxImageDimensionPx).Bounds()
		if max(got.Dx(), got.Dy()) != maxImageDimensionPx || min(got.Dx(), got.Dy()) != 1 {
			t.Errorf("resize %v returned %v", dims, got)
		}
	}
}

func TestPreviewRejectsLargeRasterBeforeDecoding(t *testing.T) {
	data := tinyPNGFixture(t)
	// Replace the dimensions in the PNG's IHDR chunk. Its payload remains
	// a tiny image, so only a header check can reject it for the pixel count.
	binary.BigEndian.PutUint32(data[16:20], 8192)
	binary.BigEndian.PutUint32(data[20:24], 8192)
	binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
	if _, err := ensurePNG(data, "image/png"); err == nil || !strings.Contains(err.Error(), "too large to decode") {
		t.Fatalf("oversized raster returned %v", err)
	}
}
