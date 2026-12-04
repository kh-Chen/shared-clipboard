// Package media 识别图片、防解压炸弹并生成缩略图。
package media

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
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
	// hardMaxPixels 是单张图片允许解码的像素硬上限（约 24MP）。
	// PNG/GIF 解码后约为宽×高×4 字节；24MP 约 96MB，且全局同时只解码一张。
	// 与 config 包的硬上限保持同一数值。
	hardMaxPixels = 24_000_000
)

// maxGIFBuffer 限制为抽出首帧而暂存的压缩字节。测试可临时调低。
var maxGIFBuffer = 32 << 20

var errGIF = errors.New("gif")

type Result struct {
	Kind         string // image | file
	Mime         string
	Width        int
	Height       int
	ThumbTmpPath string
}

// sem 保证全进程同时只有一张图在解码，避免两张大图把家庭机顶进 swap。
var sem = make(chan struct{}, 1)

var safeImageMimes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// clampPixels 把调用方传入的像素上限压到硬上限以内。0 或负数保持原样（表示不生成缩略图）。
func clampPixels(n int64) int64 {
	if n > hardMaxPixels {
		return hardMaxPixels
	}
	return n
}

// Inspect 判断 path 指向的文件是图片还是通用文件；图片会在 tmpDir 下生成缩略图。
// 无法解码或超出像素上限的图片降级为 file。
// JPEG 只顺序扫描 EXIF 段，不把整文件读进内存；GIF 只解码第一帧。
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
	maxPixels = clampPixels(maxPixels)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSide || cfg.Height > maxSide ||
		int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return res
	}

	sem <- struct{}{}
	defer func() { <-sem }()

	var src io.Reader
	orient := 1
	switch sniffed {
	case "image/jpeg":
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return res
		}
		orient = readJPEGOrientation(f)
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return res
		}
		src = f
	case "image/gif":
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return res
		}
		frame, err := gifFirstFrame(f)
		if err != nil {
			return res
		}
		src = bytes.NewReader(frame)
	default:
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return res
		}
		src = f
	}
	img, _, err := image.Decode(src)
	if err != nil {
		return res
	}
	thumb := orientImage(makeThumb(img), orient)
	img = nil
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

// readJPEGOrientation 顺序读取标记段，读到 EXIF Orientation 或扫描数据（SOS）即停。
// 不缓冲压缩图像数据。失败或没有方向信息时返回 1。
func readJPEGOrientation(r io.Reader) int {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil || hdr[0] != 0xFF || hdr[1] != 0xD8 {
		return 1
	}
	var one [1]byte
	var ln [2]byte
	for i := 0; i < 100000; i++ {
		if _, err := io.ReadFull(r, one[:]); err != nil || one[0] != 0xFF {
			return 1
		}
		marker := byte(0xFF)
		for marker == 0xFF {
			if _, err := io.ReadFull(r, one[:]); err != nil {
				return 1
			}
			marker = one[0]
		}
		if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		if _, err := io.ReadFull(r, ln[:]); err != nil {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(ln[:]))
		if segLen < 2 {
			return 1
		}
		payload := segLen - 2
		if marker == 0xE1 && payload >= 14 {
			buf := make([]byte, payload)
			if _, err := io.ReadFull(r, buf); err != nil {
				return 1
			}
			if string(buf[:6]) == "Exif\x00\x00" {
				return tiffOrientation(buf[6:])
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, r, int64(payload)); err != nil {
			return 1
		}
	}
	return 1
}

// gifFirstFrame 读出第一帧并补上结尾标记，避免 gif.Decode 把后续帧全部展开进内存。
func gifFirstFrame(r io.Reader) ([]byte, error) {
	br := bufio.NewReaderSize(r, 32*1024)
	var out bytes.Buffer
	read := func(n int) ([]byte, error) {
		if n < 0 || out.Len()+n > maxGIFBuffer {
			return nil, errGIF
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(br, b); err != nil {
			return nil, err
		}
		if _, err := out.Write(b); err != nil {
			return nil, err
		}
		return b, nil
	}
	skipBlocks := func() error {
		for {
			nbuf, err := read(1)
			if err != nil {
				return err
			}
			n := int(nbuf[0])
			if n == 0 {
				return nil
			}
			if _, err := read(n); err != nil {
				return err
			}
		}
	}
	magic, err := read(6)
	if err != nil {
		return nil, err
	}
	if string(magic) != "GIF87a" && string(magic) != "GIF89a" {
		return nil, errGIF
	}
	lsd, err := read(7)
	if err != nil {
		return nil, err
	}
	if lsd[4]&0x80 != 0 {
		if _, err := read(3 << (int(lsd[4]&7) + 1)); err != nil {
			return nil, err
		}
	}
	exts := 0
	for {
		b, err := read(1)
		if err != nil {
			return nil, err
		}
		switch b[0] {
		case 0x3B:
			return nil, errGIF
		case 0x21:
			exts++
			if exts > 64 {
				return nil, errGIF
			}
			if _, err := read(1); err != nil {
				return nil, err
			}
			if err := skipBlocks(); err != nil {
				return nil, err
			}
		case 0x2C:
			desc, err := read(9)
			if err != nil {
				return nil, err
			}
			if desc[8]&0x80 != 0 {
				if _, err := read(3 << (int(desc[8]&7) + 1)); err != nil {
					return nil, err
				}
			}
			if _, err := read(1); err != nil {
				return nil, err
			}
			if err := skipBlocks(); err != nil {
				return nil, err
			}
			if out.Len()+1 > maxGIFBuffer {
				return nil, errGIF
			}
			out.WriteByte(0x3B)
			return out.Bytes(), nil
		default:
			return nil, errGIF
		}
	}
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
