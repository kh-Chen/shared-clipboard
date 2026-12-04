// Package media 识别图片、防解压炸弹并生成缩略图。
package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	stddraw "image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	ThumbMaxEdge = 320
	maxSide      = 16384
)

type Result struct {
	Kind         string // image | file
	Mime         string
	Width        int
	Height       int
	ThumbTmpPath string
}

var sem = make(chan struct{}, 2)

var safeImageMimes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// Inspect 判断 path 指向的文件是图片还是通用文件；图片会在 tmpDir 下生成缩略图。
// 无法解码或超出像素上限的图片降级为 file。
func Inspect(path, filename, tmpDir string, maxPixels int64) Result {
	f, err := os.Open(path)
	if err != nil {
		return Result{Kind: "file", Mime: "application/octet-stream"}
	}
	defer f.Close()

	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	sniffed := stripParams(http.DetectContentType(head))

	res := Result{Kind: "file", Mime: fileMime(filename, sniffed)}
	if !safeImageMimes[sniffed] {
		return res
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSide || cfg.Height > maxSide ||
		int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return res
	}

	sem <- struct{}{}
	defer func() { <-sem }()

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res
	}
	var src io.Reader = f
	orient := 1
	if sniffed == "image/jpeg" {
		all, err := io.ReadAll(f)
		if err != nil {
			return res
		}
		orient = jpegOrientation(all)
		src = bytes.NewReader(all)
	}
	img, _, err := image.Decode(src)
	if err != nil {
		return res
	}
	thumb := orientImage(makeThumb(img), orient)
	out, err := os.CreateTemp(tmpDir, "thumb-*.jpg")
	if err != nil {
		return res
	}
	if err := jpeg.Encode(out, thumb, &jpeg.Options{Quality: 80}); err != nil {
		out.Close()
		os.Remove(out.Name())
		return res
	}
	out.Close()

	w, h := cfg.Width, cfg.Height
	if orient >= 5 {
		w, h = h, w
	}
	return Result{Kind: "image", Mime: sniffed, Width: w, Height: h, ThumbTmpPath: out.Name()}
}

func stripParams(m string) string {
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = m[:i]
	}
	return strings.TrimSpace(m)
}

func fileMime(filename, sniffed string) string {
	if ext := filepath.Ext(filename); ext != "" {
		if m := mime.TypeByExtension(strings.ToLower(ext)); m != "" {
			return stripParams(m)
		}
	}
	if sniffed != "" {
		return sniffed
	}
	return "application/octet-stream"
}

func makeThumb(src image.Image) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	tw, th := w, h
	if w > ThumbMaxEdge || h > ThumbMaxEdge {
		if w >= h {
			tw, th = ThumbMaxEdge, max(1, h*ThumbMaxEdge/w)
		} else {
			tw, th = max(1, w*ThumbMaxEdge/h), ThumbMaxEdge
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	stddraw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, stddraw.Src)
	xdraw.BiLinear.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	return dst
}

// jpegOrientation 读取 EXIF Orientation（1-8），失败返回 1。
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			return 1
		}
		marker := data[i+1]
		if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			i += 2
			continue
		}
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(data) {
			return 1
		}
		if marker == 0xE1 {
			seg := data[i+4 : i+2+segLen]
			if len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
				return tiffOrientation(seg[6:])
			}
		}
		i += 2 + segLen
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:8]))
	if off < 8 || off+2 > len(t) {
		return 1
	}
	n := int(bo.Uint16(t[off : off+2]))
	for k := 0; k < n; k++ {
		e := off + 2 + k*12
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:e+2]) == 0x0112 {
			v := int(bo.Uint16(t[e+8 : e+10]))
			if v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// orientImage 按 EXIF 方向把像素转正。
func orientImage(src image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			dst.Set(x, y, src.At(b.Min.X+sx, b.Min.Y+sy))
		}
	}
	return dst
}
