package fakes

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
)

// PNG is a picture of this size.
func PNG(t *testing.T, w, h int) string {
	t.Helper()
	var b bytes.Buffer
	Must(t, png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))))
	return b.String()
}

// JPEG is one too.
func JPEG(t *testing.T, w, h int) string {
	t.Helper()
	var b bytes.Buffer
	Must(t, jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)), nil))
	return b.String()
}
