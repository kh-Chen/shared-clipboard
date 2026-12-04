package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kh-chen/shared-clipboard/internal/config"
	"github.com/kh-chen/shared-clipboard/internal/store"
)

type env struct {
	t    *testing.T
	ts   *httptest.Server
	dir  string
	logs *bytes.Buffer
	srv  *Server
}

func newEnv(t *testing.T, mut func(*config.Config)) *env {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Keys = []string{"k1", "中文 key", "<b>"}
	cfg.RateLimit.RequestsPerMin = 100000
	cfg.RateLimit.UploadsPerMin = 100000
	if mut != nil {
		mut(&cfg)
	}
	if err := cfg.Finalize(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DataDir, store.Limits{MaxItems: cfg.Limits.MaxItems, MaxSpaceBytes: cfg.Limits.MaxSpaceBytes})
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	static := fstest.MapFS{
		"index.html":           {Data: []byte("<html>ok</html>")},
		"assets/a.js":          {Data: []byte("console.log(1)")},
		"manifest.webmanifest": {Data: []byte("{}")},
	}
	srv := New(&cfg, st, static, log.New(logs, "", 0))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); st.Close() })
	return &env{t: t, ts: ts, dir: cfg.DataDir, logs: logs, srv: srv}
}

func b64(k string) string { return base64.RawURLEncoding.EncodeToString([]byte(k)) }

func (e *env) do(method, path, key string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, body)
	if key != "" {
		req.Header.Set("X-Clipboard-Key", b64(key))
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

const v1 = "/clip/api/v1"

func (e *env) postText(key, text string) (*http.Response, []byte) {
	b, _ := json.Marshal(map[string]string{"text": text})
	return e.do("POST", v1+"/items/text", key, bytes.NewReader(b), map[string]string{"Content-Type": "application/json"})
}

func (e *env) postFile(key, name string, data []byte, hdr map[string]string) (*http.Response, []byte) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+strings.ReplaceAll(name, `"`, `\"`)+`"`)
	h.Set("Content-Type", "application/octet-stream")
	p, _ := mw.CreatePart(h)
	p.Write(data)
	mw.Close()
	m := map[string]string{"Content-Type": mw.FormDataContentType()}
	for k, v := range hdr {
		m[k] = v
	}
	return e.do("POST", v1+"/items/file", key, &buf, m)
}

type listResp struct {
	Items []struct {
		ID          int64  `json:"id"`
		Kind        string `json:"kind"`
		TextContent string `json:"text_content"`
		Filename    string `json:"filename"`
		HasThumb    bool   `json:"has_thumb"`
		DeviceLabel string `json:"device_label"`
		SizeBytes   int64  `json:"size_bytes"`
	} `json:"items"`
	HasMore   bool  `json:"has_more"`
	Revision  int64 `json:"revision"`
	ItemCount int   `json:"item_count"`
}

func (e *env) list(key, qs string) listResp {
	resp, b := e.do("GET", v1+"/items"+qs, key, nil, nil)
	if resp.StatusCode != 200 {
		e.t.Fatalf("list %d %s", resp.StatusCode, b)
	}
	var l listResp
	json.Unmarshal(b, &l)
	return l
}

func errCode(b []byte) string {
	var e errBody
	json.Unmarshal(b, &e)
	return e.Error.Code
}

func countBlobFiles(dir string) int {
	n := 0
	filepath.WalkDir(filepath.Join(dir, "blobs"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestPrefixAndStatic(t *testing.T) {
	e := newEnv(t, nil)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, _ := noRedirect.Get(e.ts.URL + "/clip")
	if resp.StatusCode != 301 || resp.Header.Get("Location") != "/clip/" {
		t.Fatalf("/clip 应 301 到 /clip/: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, b := e.do("GET", "/clip/", "", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "ok") {
		t.Fatalf("index: %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("缺少安全响应头")
	}
	resp, _ = e.do("GET", "/clip/assets/a.js", "", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Error("assets 应带 immutable 缓存")
	}
	for _, p := range []string{"/", "/api/healthz", "/clipboard", "/clip/nope", "/clip/../etc/passwd"} {
		if p == "/api/healthz" {
			continue
		}
		resp, _ = e.do("GET", p, "", nil, nil)
		if resp.StatusCode != 404 {
			t.Errorf("%s 应 404, got %d", p, resp.StatusCode)
		}
	}
	resp, b = e.do("GET", "/clip/api/healthz", "", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"ok"`) {
		t.Error("healthz")
	}
	resp, b = e.do("GET", "/clip/api/v1/unknown", "k1", nil, nil)
	if resp.StatusCode != 404 || errCode(b) != "NOT_FOUND" {
		t.Errorf("未知 API 应返回 JSON 404: %d %s", resp.StatusCode, b)
	}
}

func TestWhitelistAndIsolation(t *testing.T) {
	e := newEnv(t, nil)
	for i, k := range []string{"", "bad", "K1"} {
		resp, b := e.do("GET", v1+"/items", k, nil, map[string]string{"X-Real-IP": "10.0.0." + itoa(int64(i+1))})
		if resp.StatusCode != 401 || errCode(b) != "INVALID_KEY" {
			t.Errorf("key %q: %d %s", k, resp.StatusCode, b)
		}
	}
	resp, _ := e.do("GET", v1+"/items", "", nil, map[string]string{"X-Clipboard-Key": "***", "X-Real-IP": "10.0.1.1"})
	if resp.StatusCode != 401 {
		t.Error("非法 base64 应 401")
	}
	if _, b := e.do("POST", v1+"/items/text", "bad", strings.NewReader(`{"text":"x"}`), map[string]string{"X-Real-IP": "10.0.2.1"}); errCode(b) != "INVALID_KEY" {
		t.Error("非白名单不得发布")
	}
	if n := countBlobFiles(e.dir); n != 0 {
		t.Error("非白名单不得产生文件")
	}
	entries, _ := os.ReadDir(filepath.Join(e.dir, "blobs"))
	if len(entries) != 0 {
		t.Error("非白名单不得创建空间目录")
	}

	for _, k := range []string{"k1", "中文 key", "<b>"} {
		if resp, b := e.postText(k, "text of "+k); resp.StatusCode != 201 {
			t.Fatalf("%q: %d %s", k, resp.StatusCode, b)
		}
	}
	for _, k := range []string{"k1", "中文 key", "<b>"} {
		l := e.list(k, "")
		if len(l.Items) != 1 || l.Items[0].TextContent != "text of "+k {
			t.Errorf("空间隔离失败 %q: %+v", k, l)
		}
	}
	_, b := e.do("GET", v1+"/space", "k1", nil, nil)
	var sp map[string]any
	json.Unmarshal(b, &sp)
	lim := sp["limits"].(map[string]any)
	if lim["text_max_bytes"].(float64) != 10240 || lim["file_max_bytes"].(float64) != 5242880 || lim["max_items"].(float64) != 100 {
		t.Errorf("limits: %v", lim)
	}
}

func TestTextLimitsAndDevice(t *testing.T) {
	e := newEnv(t, nil)
	if resp, b := e.postText("k1", strings.Repeat("a", 10240)); resp.StatusCode != 201 {
		t.Fatalf("10240 字节应允许: %d %s", resp.StatusCode, b)
	}
	resp, b := e.postText("k1", strings.Repeat("a", 10241))
	if resp.StatusCode != 413 || errCode(b) != "TEXT_TOO_LARGE" {
		t.Errorf("10241 字节应 413: %d %s", resp.StatusCode, b)
	}
	// 中文 3 字节/字：3414 字 = 10242 字节
	if resp, _ := e.postText("k1", strings.Repeat("中", 3414)); resp.StatusCode != 413 {
		t.Error("按 UTF-8 字节计，应 413")
	}
	if resp, _ := e.postText("k1", strings.Repeat("中", 3413)); resp.StatusCode != 201 {
		t.Error("3413 字（10239 字节）应允许")
	}
	resp, b = e.do("POST", v1+"/items/text", "k1", strings.NewReader(`{"text":"`+strings.Repeat("a", 100000)+`"}`), nil)
	if resp.StatusCode != 413 {
		t.Errorf("超大请求体应 413: %d", resp.StatusCode)
	}
	if resp, _ := e.postText("k1", ""); resp.StatusCode != 400 {
		t.Error("空文本应 400")
	}
	if resp, _ := e.postText("k1", "  \n "); resp.StatusCode != 400 {
		t.Error("纯空白应 400")
	}
	resp, _ = e.do("POST", v1+"/items/text", "k1", strings.NewReader("{bad"), nil)
	if resp.StatusCode != 400 {
		t.Error("坏 JSON 应 400")
	}
	e.do("POST", v1+"/items/text", "k1", strings.NewReader(`{"text":"ua"}`), map[string]string{
		"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1",
	})
	l := e.list("k1", "?limit=1")
	if l.Items[0].DeviceLabel != "Safari · iPhone" {
		t.Errorf("device=%q", l.Items[0].DeviceLabel)
	}
}

func TestFileUploadDownloadAndHeaders(t *testing.T) {
	e := newEnv(t, nil)
	payload := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte{0, 1, 2, 255}, 1000)...)
	resp, b := e.postFile("k1", "../../报告 \"a\".pdf", payload, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	var created struct {
		Item struct {
			ID       int64  `json:"id"`
			Kind     string `json:"kind"`
			Filename string `json:"filename"`
			Mime     string `json:"mime_type"`
		} `json:"item"`
	}
	json.Unmarshal(b, &created)
	if created.Item.Kind != "file" || created.Item.Filename != `报告 "a".pdf` || created.Item.Mime != "application/pdf" {
		t.Errorf("%+v", created.Item)
	}
	resp, got := e.do("GET", v1+"/items/"+itoa(created.Item.ID)+"/blob", "k1", nil, nil)
	if !bytes.Equal(got, payload) {
		t.Error("下载字节必须一致")
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("下载头不安全: %v", resp.Header)
	}
	if resp, _ := e.do("GET", v1+"/items/"+itoa(created.Item.ID)+"/thumb", "k1", nil, nil); resp.StatusCode != 404 {
		t.Error("非图片无缩略图")
	}
	if resp, _ := e.do("GET", v1+"/items/"+itoa(created.Item.ID)+"/blob", "中文 key", nil, nil); resp.StatusCode != 404 {
		t.Error("跨空间读取应 404")
	}
	if resp, _ := e.do("GET", v1+"/items/"+itoa(created.Item.ID)+"/blob", "", nil, nil); resp.StatusCode != 401 {
		t.Error("无 key 应 401")
	}

	html := []byte("<html><script>alert(1)</script></html>")
	_, b = e.postFile("k1", "x.html", html, nil)
	json.Unmarshal(b, &created)
	resp, got = e.do("GET", v1+"/items/"+itoa(created.Item.ID)+"/blob", "k1", nil, nil)
	if created.Item.Kind != "file" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("html 必须作为附件: %v", resp.Header)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestImageUpload(t *testing.T) {
	e := newEnv(t, nil)
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for x := 0; x < 640; x++ {
		img.Set(x, 10, color.RGBA{255, 0, 0, 255})
	}
	var pb bytes.Buffer
	png.Encode(&pb, img)
	resp, b := e.postFile("k1", "p.png", pb.Bytes(), nil)
	if resp.StatusCode != 201 {
		t.Fatal(string(b))
	}
	var c struct {
		Item struct {
			ID       int64 `json:"id"`
			Kind     string
			HasThumb bool `json:"has_thumb"`
		}
	}
	json.Unmarshal(b, &c)
	if c.Item.Kind != "image" || !c.Item.HasThumb {
		t.Fatalf("%s", b)
	}
	resp, th := e.do("GET", v1+"/items/"+itoa(c.Item.ID)+"/thumb", "k1", nil, nil)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(th))
	if err != nil || cfg.Width != 320 || resp.Header.Get("Content-Type") != "image/jpeg" || resp.Header.Get("Cache-Control") != "private, no-store" {
		t.Errorf("thumb: %v %+v", err, cfg)
	}
	resp, orig := e.do("GET", v1+"/items/"+itoa(c.Item.ID)+"/blob", "k1", nil, nil)
	if !bytes.Equal(orig, pb.Bytes()) || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("Content-Disposition") != "inline" {
		t.Error("原图应原样内联返回")
	}
	resp, _ = e.do("GET", v1+"/items/"+itoa(c.Item.ID)+"/blob?download=1", "k1", nil, nil)
	if !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Error("download=1 应为附件")
	}
}

func TestFileSizeBoundary(t *testing.T) {
	e := newEnv(t, nil)
	max := 5 * 1024 * 1024
	resp, b := e.postFile("k1", "ok.bin", bytes.Repeat([]byte{7}, max), nil)
	if resp.StatusCode != 201 {
		t.Fatalf("恰好 5MB 应允许: %d %s", resp.StatusCode, b)
	}
	resp, b = e.postFile("k1", "big.bin", bytes.Repeat([]byte{7}, max+1), nil)
	if resp.StatusCode != 413 || errCode(b) != "FILE_TOO_LARGE" {
		t.Errorf("5MB+1 应 413: %d %s", resp.StatusCode, b)
	}
	resp, _ = e.postFile("k1", "huge.bin", bytes.Repeat([]byte{7}, max+1024*1024), nil)
	if resp.StatusCode != 413 {
		t.Errorf("远超上限应 413: %d", resp.StatusCode)
	}
	if n := countBlobFiles(e.dir); n != 1 {
		t.Errorf("被拒绝的上传不得落盘, files=%d", n)
	}
	if ents, _ := os.ReadDir(filepath.Join(e.dir, "tmp")); len(ents) != 0 {
		t.Errorf("tmp 应为空: %d", len(ents))
	}
	if resp, _ := e.postFile("k1", "empty", nil, nil); resp.StatusCode != 400 {
		t.Error("空文件应 400")
	}
}

func TestDeleteClearAndFileCleanup(t *testing.T) {
	e := newEnv(t, nil)
	var ids []int64
	for i := 0; i < 3; i++ {
		_, b := e.postFile("k1", "f.bin", []byte{byte(i + 1)}, nil)
		var c struct{ Item struct{ ID int64 } }
		json.Unmarshal(b, &c)
		ids = append(ids, c.Item.ID)
	}
	if resp, b := e.do("DELETE", v1+"/items/"+itoa(ids[0]), "k1", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do("DELETE", v1+"/items/"+itoa(ids[0]), "k1", nil, nil); resp.StatusCode != 404 {
		t.Error("重复删除应 404")
	}
	if resp, _ := e.do("DELETE", v1+"/items/"+itoa(ids[1]), "中文 key", nil, nil); resp.StatusCode != 404 {
		t.Error("跨空间删除应 404")
	}
	if n := countBlobFiles(e.dir); n != 2 {
		t.Errorf("files=%d", n)
	}
	if resp, _ := e.do("DELETE", v1+"/items", "k1", nil, nil); resp.StatusCode != 400 {
		t.Error("未确认的清空应 400")
	}
	if l := e.list("k1", ""); len(l.Items) != 2 {
		t.Error("未确认不应清空")
	}
	if resp, _ := e.do("DELETE", v1+"/items?confirm=true", "k1", nil, nil); resp.StatusCode != 200 {
		t.Error("clear")
	}
	if n := countBlobFiles(e.dir); n != 0 {
		t.Errorf("清空后应无文件, files=%d", n)
	}
	if l := e.list("k1", ""); len(l.Items) != 0 || l.ItemCount != 0 {
		t.Error("清空后列表应为空")
	}
}

func TestEvictionViaAPI(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Limits.MaxItems = 3 })
	for i := 0; i < 5; i++ {
		e.postFile("k1", "f.bin", []byte{byte(i + 1)}, nil)
	}
	l := e.list("k1", "")
	if len(l.Items) != 3 || l.ItemCount != 3 {
		t.Fatalf("%+v", l)
	}
	if n := countBlobFiles(e.dir); n != 3 {
		t.Errorf("淘汰后文件数=%d", n)
	}
}

func TestPollingAndSearch(t *testing.T) {
	e := newEnv(t, nil)
	e.postText("k1", "alpha")
	l0 := e.list("k1", "")
	e.postText("k1", "beta")
	e.postFile("k1", "gamma.txt", []byte("x"), nil)
	l1 := e.list("k1", "?since_id="+itoa(l0.Items[0].ID))
	if len(l1.Items) != 2 || l1.Revision <= l0.Revision || l1.Items[0].ID < l1.Items[1].ID {
		t.Errorf("since_id: %+v", l1)
	}
	if l := e.list("k1", "?q=GAMMA"); len(l.Items) != 1 || l.Items[0].Filename != "gamma.txt" {
		t.Errorf("按文件名搜索: %+v", l)
	}
	if l := e.list("k1", "?q=alp"); len(l.Items) != 1 {
		t.Errorf("按文本搜索: %+v", l)
	}
	if resp, _ := e.do("GET", v1+"/items?limit=abc", "k1", nil, nil); resp.StatusCode != 400 {
		t.Error("limit 非法应 400")
	}
}

func TestRateLimitCooldown(t *testing.T) {
	e := newEnv(t, nil)
	hdr := map[string]string{"X-Real-IP": "9.9.9.9"}
	for i := 0; i < 5; i++ {
		resp, _ := e.do("GET", v1+"/items", "wrong", nil, hdr)
		if resp.StatusCode != 401 {
			t.Fatalf("第 %d 次应 401: %d", i+1, resp.StatusCode)
		}
	}
	resp, b := e.do("GET", v1+"/items", "wrong", nil, hdr)
	if resp.StatusCode != 429 || errCode(b) != "RATE_LIMITED" || resp.Header.Get("Retry-After") == "" {
		t.Errorf("应 429: %d %s", resp.StatusCode, b)
	}
	if resp, _ := e.do("GET", v1+"/items", "k1", nil, hdr); resp.StatusCode != 429 {
		t.Error("冷却期内即使 key 正确也应 429")
	}
	if resp, _ := e.do("GET", v1+"/items", "k1", nil, map[string]string{"X-Real-IP": "8.8.8.8"}); resp.StatusCode != 200 {
		t.Error("其他 IP 不受影响")
	}
}

func TestUploadRateLimit(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.RateLimit.UploadsPerMin = 2 })
	for i := 0; i < 2; i++ {
		if resp, _ := e.postText("k1", "x"); resp.StatusCode != 201 {
			t.Fatal(resp.StatusCode)
		}
	}
	if resp, _ := e.postText("k1", "x"); resp.StatusCode != 429 {
		t.Errorf("上传限流应 429: %d", resp.StatusCode)
	}
}

func TestLogsDoNotLeakKeyOrContent(t *testing.T) {
	e := newEnv(t, nil)
	e.postText("k1", "SECRET-BODY-TEXT")
	e.do("GET", v1+"/items?q=SECRET-QUERY", "k1", nil, nil)
	e.do("GET", v1+"/items", "wrong-key-xyz", nil, nil)
	out := e.logs.String()
	for _, bad := range []string{"SECRET-BODY-TEXT", "SECRET-QUERY", b64("k1"), b64("wrong-key-xyz"), "wrong-key-xyz"} {
		if strings.Contains(out, bad) {
			t.Errorf("日志泄露 %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "space=") {
		t.Error("日志应含脱敏的 space 前缀")
	}
}

func TestSpoofedRealIPIgnoredFromNonLoopback(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.5:1234"
	r.Header.Set("X-Real-IP", "1.1.1.1")
	if got := clientIP(r, nil); got != "203.0.113.5" {
		t.Errorf("非回环来源不应信任 X-Real-IP: %s", got)
	}
	r.RemoteAddr = "127.0.0.1:1234"
	if got := clientIP(r, nil); got != "1.1.1.1" {
		t.Errorf("回环来源应信任 X-Real-IP: %s", got)
	}
}

func TestTrustedProxyCIDR(t *testing.T) {
	nets, err := config.ParseTrustedProxies([]string{"172.28.0.0/24", "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Real-IP", "198.51.100.9")
	for remote, want := range map[string]string{
		"172.28.0.1:5555": "198.51.100.9",
		"10.0.0.7:1":      "198.51.100.9",
		"172.29.0.1:5555": "172.29.0.1",
		"10.0.0.8:1":      "10.0.0.8",
	} {
		r.RemoteAddr = remote
		if got := clientIP(r, nets); got != want {
			t.Errorf("%s => %s, want %s", remote, got, want)
		}
	}
	if _, err := config.ParseTrustedProxies([]string{"nope"}); err == nil {
		t.Error("非法条目应报错")
	}
}

func TestHealthzQuietBusyAndDB(t *testing.T) {
	e := newEnv(t, nil)
	e.logs.Reset()
	resp, b := e.do("GET", "/clip/api/healthz", "", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"ok"`) {
		t.Fatalf("healthz: %d %s", resp.StatusCode, b)
	}
	if e.logs.Len() != 0 {
		t.Fatalf("healthz 不应写访问日志: %s", e.logs.String())
	}
	for i := 0; i < cap(e.srv.reqSem); i++ {
		e.srv.reqSem <- struct{}{}
	}
	resp, b = e.do("GET", v1+"/items", "k1", nil, nil)
	if resp.StatusCode != 503 || errCode(b) != "BUSY" || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("饱和应 503 BUSY: %d %s", resp.StatusCode, b)
	}
	if resp, _ = e.do("GET", "/clip/api/healthz", "", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("饱和时健康检查仍应 200: %d", resp.StatusCode)
	}
	<-e.srv.reqSem
	if resp, _ = e.do("GET", v1+"/items", "k1", nil, nil); resp.StatusCode != 200 {
		t.Fatal("释放名额后应恢复")
	}
	if err := e.srv.store.Close(); err != nil {
		t.Fatal(err)
	}
	resp, b = e.do("GET", "/clip/api/healthz", "", nil, nil)
	if resp.StatusCode != 503 || errCode(b) != "UNAVAILABLE" {
		t.Fatalf("数据库关闭后 healthz: %d %s", resp.StatusCode, b)
	}
}

func TestJSONDepthAndSearchCap(t *testing.T) {
	e := newEnv(t, nil)
	deep := strings.Repeat("[", 30) + strings.Repeat("]", 30)
	resp, b := e.do("POST", v1+"/items/text", "k1", strings.NewReader(deep), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 400 || errCode(b) != "VALIDATION_ERROR" {
		t.Fatalf("深层 JSON 应拒绝: %d %s", resp.StatusCode, b)
	}
	brackets := strings.Repeat("[", 40)
	if resp, b = e.postText("k1", brackets); resp.StatusCode != 201 {
		t.Fatalf("字符串里的括号应允许: %d %s", resp.StatusCode, b)
	}
	q := url.QueryEscape(strings.Repeat("测", 201))
	resp, _ = e.do("GET", v1+"/items?q="+q, "k1", nil, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("过长搜索应 400: %d", resp.StatusCode)
	}
	e.list("k1", "?q="+url.QueryEscape(strings.Repeat("测", 200)))
}

func TestUploadBudgetExhausted(t *testing.T) {
	e := newEnv(t, nil)
	e.srv.uploadWait = 30 * time.Millisecond
	e.srv.tmpMu.Lock()
	e.srv.tmpUsed = e.srv.tmpBudget
	e.srv.tmpMu.Unlock()
	start := time.Now()
	resp, b := e.postFile("k1", "a.bin", []byte{1, 2, 3}, nil)
	if resp.StatusCode != 429 || errCode(b) != "RATE_LIMITED" {
		t.Fatalf("预算用尽应 429: %d %s", resp.StatusCode, b)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("应在短等待后拒绝")
	}
	if n := countBlobFiles(e.dir); n != 0 {
		t.Fatalf("被拒绝的上传不应落盘: %d", n)
	}
}

func TestNormalizePrefix(t *testing.T) {
	for in, want := range map[string]string{
		"/clip": "/clip", "clip": "/clip", "/clip/": "/clip", " /a/b/ ": "/a/b", "/": "", "": "",
	} {
		if got := normalizePrefix(in); got != want {
			t.Errorf("normalizePrefix(%q)=%q, want %q", in, got, want)
		}
	}
}
