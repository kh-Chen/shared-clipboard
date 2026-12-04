package media

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, dir, name string, b []byte) string {
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInspectImages(t *testing.T) {
	dir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 800, 400))
	for x := 0; x < 800; x++ {
		for y := 0; y < 400; y++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 100, 255})
		}
	}
	var pb, jb, gb bytes.Buffer
	png.Encode(&pb, img)
	jpeg.Encode(&jb, img, nil)
	gif.Encode(&gb, img, nil)
	for name, data := range map[string][]byte{"a.png": pb.Bytes(), "a.jpg": jb.Bytes(), "a.gif": gb.Bytes()} {
		r := Inspect(write(t, dir, name, data), name, dir, 50_000_000)
		if r.Kind != "image" || r.Width != 800 || r.Height != 400 || r.ThumbTmpPath == "" {
			t.Errorf("%s: %+v", name, r)
			continue
		}
		f, _ := os.Open(r.ThumbTmpPath)
		cfg, _, err := image.DecodeConfig(f)
		f.Close()
		if err != nil || cfg.Width != 320 || cfg.Height != 160 {
			t.Errorf("%s 缩略图尺寸 %+v err=%v", name, cfg, err)
		}
	}
}

func TestInspectFallbacks(t *testing.T) {
	dir := t.TempDir()
	r := Inspect(write(t, dir, "x.html", []byte("<script>alert(1)</script>")), "x.html", dir, 50_000_000)
	if r.Kind != "file" || r.Mime != "text/html" {
		t.Errorf("html: %+v", r)
	}
	r = Inspect(write(t, dir, "x.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)), "x.svg", dir, 50_000_000)
	if r.Kind != "file" {
		t.Errorf("svg 不应被当作 image: %+v", r)
	}
	fake := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 50)...)
	r = Inspect(write(t, dir, "broken.png", fake), "broken.png", dir, 50_000_000)
	if r.Kind != "file" || r.ThumbTmpPath != "" {
		t.Errorf("损坏图片应降级为 file: %+v", r)
	}
	img := image.NewGray(image.Rect(0, 0, 100, 100))
	var pb bytes.Buffer
	png.Encode(&pb, img)
	r = Inspect(write(t, dir, "big.png", pb.Bytes()), "big.png", dir, 5000)
	if r.Kind != "file" {
		t.Errorf("超像素上限应降级为 file: %+v", r)
	}
	r = Inspect(write(t, dir, "noext", []byte{0, 1, 2, 3}), "noext", dir, 50_000_000)
	if r.Kind != "file" || r.Mime == "" {
		t.Errorf("noext: %+v", r)
	}
}

func TestOrientation(t *testing.T) {
	// 构造带 EXIF Orientation=6 的最小 JPEG 头
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	seg := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, byte((len(exif) + 2) >> 8), byte(len(exif) + 2)}, exif...)
	if got := jpegOrientation(seg); got != 6 {
		t.Errorf("orientation=%d", got)
	}
	if jpegOrientation([]byte("junk")) != 1 {
		t.Error("非 JPEG 应返回 1")
	}
	src := image.NewRGBA(image.Rect(0, 0, 4, 2))
	src.Set(0, 0, color.RGBA{255, 0, 0, 255})
	out := orientImage(src, 6)
	if out.Bounds().Dx() != 2 || out.Bounds().Dy() != 4 {
		t.Errorf("旋转后尺寸 %v", out.Bounds())
	}
	if c := out.At(1, 0); c != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("顺时针 90° 后左上像素应移至右上: %v", c)
	}
}
