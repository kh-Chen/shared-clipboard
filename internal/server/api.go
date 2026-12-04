package server

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kh-chen/shared-clipboard/internal/device"
	"github.com/kh-chen/shared-clipboard/internal/media"
	"github.com/kh-chen/shared-clipboard/internal/store"
)

type spaceInfo struct {
	Limits any `json:"limits"`
	store.SpaceStat
}

func (s *Server) limitsJSON() map[string]any {
	l := s.cfg.Limits
	return map[string]any{
		"text_max_bytes":  l.TextMaxBytes,
		"file_max_bytes":  l.FileMaxBytes,
		"max_items":       l.MaxItems,
		"max_space_bytes": l.MaxSpaceBytes,
	}
}

func (s *Server) internalErr(w http.ResponseWriter, err error) {
	s.logger.Printf("internal error: %v", err)
	writeErr(w, 500, "INTERNAL", "服务器内部错误")
}

func (s *Server) getSpace(w http.ResponseWriter, r *http.Request, space, ip string) {
	st, err := s.store.EnsureSpace(space)
	if err != nil {
		s.internalErr(w, err)
		return
	}
	writeJSON(w, 200, spaceInfo{Limits: s.limitsJSON(), SpaceStat: st})
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request, space, ip string) {
	qv := r.URL.Query()
	lq := store.ListQuery{Query: strings.TrimSpace(qv.Get("q"))}
	if utf8.RuneCountInString(lq.Query) > 200 {
		writeErr(w, 400, "VALIDATION_ERROR", "搜索关键词过长")
		return
	}
	var err error
	for _, f := range []struct {
		name string
		dst  *int64
	}{{"before_id", &lq.BeforeID}, {"since_id", &lq.SinceID}} {
		if v := qv.Get(f.name); v != "" {
			if *f.dst, err = strconv.ParseInt(v, 10, 64); err != nil || *f.dst < 0 {
				writeErr(w, 400, "VALIDATION_ERROR", f.name+" 参数无效")
				return
			}
		}
	}
	if v := qv.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeErr(w, 400, "VALIDATION_ERROR", "limit 参数无效")
			return
		}
		lq.Limit = n
	}
	items, more, st, err := s.store.List(space, lq)
	if err != nil {
		s.internalErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"items":      items,
		"has_more":   more,
		"revision":   st.Revision,
		"item_count": st.ItemCount,
		"used_bytes": st.UsedBytes,
	})
}

func (s *Server) postText(w http.ResponseWriter, r *http.Request, space, ip string) {
	if !s.lim.AllowUpload(ip) {
		tooMany(w, 0, "发布过于频繁，请稍后再试")
		return
	}
	max := s.cfg.Limits.TextMaxBytes
	r.Body = http.MaxBytesReader(w, r.Body, int64(max)+6*1024)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if isMaxBytes(err) {
			writeErr(w, 413, "TEXT_TOO_LARGE", "文本超过 "+strconv.Itoa(max/1024)+" KB 上限")
			return
		}
		writeErr(w, 400, "VALIDATION_ERROR", "读取请求体失败")
		return
	}
	if jsonTooDeep(body, 8) {
		writeErr(w, 400, "VALIDATION_ERROR", "JSON 嵌套过深")
		return
	}
	var in struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		writeErr(w, 400, "VALIDATION_ERROR", "请求体不是有效的 JSON")
		return
	}
	if in.Text == nil || strings.TrimSpace(*in.Text) == "" {
		writeErr(w, 400, "VALIDATION_ERROR", "文本不能为空")
		return
	}
	if !utf8.ValidString(*in.Text) {
		writeErr(w, 400, "VALIDATION_ERROR", "文本必须是有效的 UTF-8")
		return
	}
	if len(*in.Text) > max {
		writeErr(w, 413, "TEXT_TOO_LARGE", "文本超过 "+strconv.Itoa(max/1024)+" KB 上限")
		return
	}
	it, st, err := s.store.AddText(space, *in.Text, device.Label(r.UserAgent()))
	if err != nil {
		s.storeErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"item": it, "space": st})
}

func (s *Server) storeErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrStorageFull) {
		writeErr(w, 507, "STORAGE_FULL", "服务器存储已满")
		return
	}
	s.internalErr(w, err)
}

func (s *Server) postFile(w http.ResponseWriter, r *http.Request, space, ip string) {
	if !s.lim.AllowUpload(ip) {
		tooMany(w, 0, "上传过于频繁，请稍后再试")
		return
	}
	max := s.cfg.Limits.FileMaxBytes
	tooLarge := func() {
		writeErr(w, 413, "FILE_TOO_LARGE", "文件超过 "+strconv.FormatInt(max>>20, 10)+" MB 上限")
	}
	if !s.reserveUpload(w, r, max) {
		return
	}
	defer s.releaseUpload(max)
	if r.ContentLength > max+512*1024 {
		tooLarge()
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, max+512*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, 400, "VALIDATION_ERROR", "需要 multipart/form-data 上传")
		return
	}
	var (
		part  *multipart.Part
		tmp   string
		size  int64
		parts int
	)
	for {
		p, err := mr.NextPart()
		if err != nil {
			if isMaxBytes(err) {
				tooLarge()
				return
			}
			break
		}
		parts++
		if parts > 16 {
			p.Close()
			writeErr(w, 400, "VALIDATION_ERROR", "上传字段过多")
			return
		}
		if p.FormName() != "file" {
			_, _ = io.Copy(io.Discard, io.LimitReader(p, 64*1024))
			p.Close()
			continue
		}
		part = p
		break
	}
	if part == nil {
		writeErr(w, 400, "VALIDATION_ERROR", "缺少 file 字段")
		return
	}
	defer part.Close()
	tmp = s.store.NewTmpPath("")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		s.internalErr(w, err)
		return
	}
	// 只关闭一次。关过之后的 fd 号可能被复用，defer 里再 Close 会误关别的文件。
	closed := false
	cleanup := []string{tmp}
	defer func() {
		if !closed {
			out.Close()
		}
		for _, p := range cleanup {
			os.Remove(p)
		}
	}()
	size, err = io.Copy(out, io.LimitReader(part, max+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	closed = true
	if err != nil {
		if isMaxBytes(err) {
			tooLarge()
			return
		}
		writeErr(w, 400, "VALIDATION_ERROR", "读取上传内容失败")
		return
	}
	if size > max {
		tooLarge()
		return
	}
	if size == 0 {
		writeErr(w, 400, "VALIDATION_ERROR", "文件为空")
		return
	}
	name := sanitizeFilename(part.FileName())
	res := media.Inspect(tmp, name, s.store.TmpDir(), s.cfg.Limits.MaxImagePixels)
	if res.ThumbTmpPath != "" {
		cleanup = append(cleanup, res.ThumbTmpPath)
	}
	it, st, err := s.store.AddFile(space, store.NewFile{
		TmpPath: tmp, ThumbTmpPath: res.ThumbTmpPath, Kind: res.Kind, Filename: name,
		MimeType: res.Mime, Size: size, Width: res.Width, Height: res.Height,
		Device: device.Label(r.UserAgent()),
	})
	if err != nil {
		s.storeErr(w, err)
		return
	}
	cleanup = nil
	writeJSON(w, 201, map[string]any{"item": it, "space": st})
}

// sanitizeFilename 去掉路径成分与控制字符，限制长度。
func sanitizeFilename(n string) string {
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	n = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u202e' || r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069' || r == '\u200e' || r == '\u200f' {
			return -1
		}
		return r
	}, n)
	n = strings.TrimSpace(strings.ToValidUTF8(n, ""))
	if rs := []rune(n); len(rs) > 200 {
		n = string(rs[:200])
	}
	if n == "" || n == "." || n == ".." {
		return "file"
	}
	return n
}

// jsonTooDeep 拒绝深层嵌套，避免小请求体把解码栈打爆。字符串内的括号不计。
func jsonTooDeep(b []byte, max int) bool {
	depth, inStr, esc := 0, false, false
	for _, c := range b {
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
			if depth > max {
				return true
			}
		case '}', ']':
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}

func itemID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 404, "NOT_FOUND", "条目不存在")
		return 0, false
	}
	return id, true
}

func (s *Server) lookup(w http.ResponseWriter, r *http.Request, space string) (store.Item, bool) {
	id, ok := itemID(w, r)
	if !ok {
		return store.Item{}, false
	}
	it, err := s.store.Get(space, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, 404, "NOT_FOUND", "条目不存在")
		return it, false
	}
	if err != nil {
		s.internalErr(w, err)
		return it, false
	}
	return it, true
}

func (s *Server) sendFile(w http.ResponseWriter, r *http.Request, rel string) bool {
	f, err := os.Open(s.store.BlobPath(rel))
	if err != nil {
		writeErr(w, 404, "NOT_FOUND", "文件不存在")
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeErr(w, 404, "NOT_FOUND", "文件不存在")
		return false
	}
	http.ServeContent(w, r, "", fi.ModTime(), f)
	return true
}

func (s *Server) getThumb(w http.ResponseWriter, r *http.Request, space, ip string) {
	it, ok := s.lookup(w, r, space)
	if !ok {
		return
	}
	if !it.HasThumb {
		writeErr(w, 404, "NOT_FOUND", "该条目没有缩略图")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	s.sendFile(w, r, it.ThumbRelPath)
}

func (s *Server) getBlob(w http.ResponseWriter, r *http.Request, space, ip string) {
	it, ok := s.lookup(w, r, space)
	if !ok {
		return
	}
	if it.BlobRelPath == "" {
		writeErr(w, 404, "NOT_FOUND", "该条目没有文件")
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	inline := it.Kind == "image" && r.URL.Query().Get("download") != "1"
	if inline {
		h.Set("Content-Type", it.MimeType)
		h.Set("Content-Disposition", "inline")
	} else {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": it.Filename}))
	}
	s.sendFile(w, r, it.BlobRelPath)
}

func (s *Server) deleteItem(w http.ResponseWriter, r *http.Request, space, ip string) {
	id, ok := itemID(w, r)
	if !ok {
		return
	}
	st, err := s.store.Delete(space, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, 404, "NOT_FOUND", "条目不存在")
		return
	}
	if err != nil {
		s.internalErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"space": st})
}

func (s *Server) clearItems(w http.ResponseWriter, r *http.Request, space, ip string) {
	if r.URL.Query().Get("confirm") != "true" && r.Header.Get("X-Clipboard-Confirm") != "true" {
		writeErr(w, 400, "VALIDATION_ERROR", "清空需要确认（confirm=true）")
		return
	}
	st, err := s.store.Clear(space)
	if err != nil {
		s.internalErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"space": st})
}
